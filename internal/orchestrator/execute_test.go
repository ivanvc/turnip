package orchestrator

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"

	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/turnip-sh/turnip/internal/config"
	"github.com/turnip-sh/turnip/internal/github"
	"github.com/turnip-sh/turnip/internal/jobs"
	"github.com/turnip-sh/turnip/internal/lock"
	"github.com/turnip-sh/turnip/internal/plugin"
	"github.com/turnip-sh/turnip/internal/provisioning"
	"github.com/turnip-sh/turnip/internal/rpc"
)

// fakeLockManager is a scriptable lock.LockManager. Every method defaults
// to a harmless zero behavior unless its corresponding func field is set.
//
// The func fields predate the running Operation and the snapshot, and keep
// scripting what they always did: acquireForPlanFunc and acquireLockFunc
// decide a plan's admission, isLockedByPRFunc whether this pull request
// holds a Lock, getLockStatusFunc and getPlanFunc what a mutating
// command's snapshot reads, applyFunc every Lock event (an unlock and a
// close included), storePlanFunc and releaseLockFunc witness a plan
// recorded and a Lock released.
type fakeLockManager struct {
	acquireLockFunc   func(ctx context.Context, projectKey string, prNumber int, lockedBy string) (bool, error)
	storePlanFunc     func(ctx context.Context, projectKey string, prNumber int, plan lock.PlanRecord) error
	getPlanFunc       func(ctx context.Context, projectKey string, prNumber int) (lock.PlanRecord, error)
	releaseLockFunc   func(ctx context.Context, projectKey string, prNumber int) error
	getLockStatusFunc func(ctx context.Context, projectKey string) (*lock.LockStatus, error)
	isLockedByPRFunc  func(ctx context.Context, projectKey string, prNumber int) (bool, error)
	listLocksFunc     func(ctx context.Context, keyPrefix string) ([]lock.ListedLock, error)

	acquireForPlanFunc func(ctx context.Context, projectKey string, prNumber int, lockedBy string) (bool, lock.Transition, error)
	applyFunc          func(ctx context.Context, projectKey string, prNumber int, ev lock.Event, plan *lock.PlanRecord) (lock.Transition, error)

	// holder is the pull request a snapshot reports as holding a Lock no
	// plan was admitted for here. Zero means testPR.
	holder int

	// planCommit is the commit a snapshot's plan ran at when the scripted
	// plan names none, with testBaseSHA merged in; testPR's head when
	// empty. The real lock manager reads a plan without a commit as no
	// plan, so scripted plans written before commits were recorded are
	// given one here rather than each test restating it.
	planCommit string

	// rdb is where admission writes the Operation Record, as the real
	// lock manager does in its admission script, and where a running
	// Operation's liveness is read. bindFakeRunner sets it to the
	// orchestrator's Redis.
	rdb *redis.Client

	// states models just enough of a real Lock for the transition table to
	// be exercised rather than restated. An unseen key is StatePlanning:
	// that is what a Lock looks like immediately after a plan was
	// dispatched, which is the situation every test reaching HandleResult
	// is actually in.
	mu      sync.Mutex
	states  map[string]lock.LockState
	holders map[string]int
	running map[string]lock.RunningOperation
	applied []lock.Event
}

// bindRecords gives the fake the Redis its admissions write records to.
func (f *fakeLockManager) bindRecords(rdb *redis.Client) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.rdb = rdb
}

// writeRecordScript writes an admitted Operation's record through EVAL, as
// the real admission script does, so a test failing plain SETs of records
// fails the record's later update rather than its admission.
const writeRecordScript = `redis.call('SET', KEYS[1], ARGV[1], 'PX', ARGV[2]) return 1`

// admit records a as running on projectKey and writes its record. Callers
// hold f.mu.
func (f *fakeLockManager) admit(ctx context.Context, projectKey string, prNumber int, a lock.Admission) error {
	if f.rdb != nil {
		if err := f.rdb.Eval(ctx, writeRecordScript, []string{OperationKey(a.Running.ID)}, a.Record, OperationTTL.Milliseconds()).Err(); err != nil {
			return err
		}
	}
	if f.running == nil {
		f.running = make(map[string]lock.RunningOperation)
	}
	f.running[projectKey] = a.Running
	if f.holders == nil {
		f.holders = make(map[string]int)
	}
	f.holders[projectKey] = prNumber
	return nil
}

// live reports the Operation running on projectKey while its record
// exists. Callers hold f.mu.
func (f *fakeLockManager) live(ctx context.Context, projectKey string) *lock.RunningOperation {
	r, ok := f.running[projectKey]
	if !ok || f.rdb == nil {
		return nil
	}
	if n, err := f.rdb.Exists(ctx, OperationKey(r.ID)).Result(); err != nil || n == 0 {
		return nil
	}
	return &r
}

// end clears operationID as projectKey's running Operation, when it is.
// Lenient where the real one is not: a test seeding a record by hand
// reaches HandleResult for an Operation this fake never admitted.
func (f *fakeLockManager) end(projectKey, operationID string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r, ok := f.running[projectKey]; ok && r.ID == operationID {
		delete(f.running, projectKey)
	}
}

func (f *fakeLockManager) AcquireForPlan(ctx context.Context, projectKey string, prNumber int, lockedBy string, a lock.Admission) (lock.AdmitResult, error) {
	if f.acquireForPlanFunc != nil {
		ok, tr, err := f.acquireForPlanFunc(ctx, projectKey, prNumber, lockedBy)
		if err != nil {
			return lock.AdmitResult{}, err
		}
		if !ok {
			return lock.AdmitResult{HeldBy: f.heldBy(ctx, projectKey)}, nil
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		if err := f.admit(ctx, projectKey, prNumber, a); err != nil {
			return lock.AdmitResult{}, err
		}
		return lock.AdmitResult{Admitted: true, Transition: tr}, nil
	}
	// Honor a test that only scripted the older acquire, so existing
	// contention tests keep meaning what they meant.
	if f.acquireLockFunc != nil {
		ok, err := f.acquireLockFunc(ctx, projectKey, prNumber, lockedBy)
		if err != nil {
			return lock.AdmitResult{}, err
		}
		if !ok {
			return lock.AdmitResult{HeldBy: f.heldBy(ctx, projectKey)}, nil
		}
	}

	f.mu.Lock()
	defer f.mu.Unlock()
	if r := f.live(ctx, projectKey); r != nil {
		return lock.AdmitResult{Running: r}, nil
	}
	from, seen := f.state(projectKey)
	tr := lock.Transition{To: lock.StatePlanning}
	if seen {
		tr, _ = lock.ApplyEvent(from, lock.EventPlanDispatched)
	}
	if err := f.admit(ctx, projectKey, prNumber, a); err != nil {
		return lock.AdmitResult{}, err
	}
	f.setState(projectKey, tr.To)
	return lock.AdmitResult{Admitted: true, Transition: tr}, nil
}

// heldBy is the holder a refused plan names, read as the orchestrator
// used to read it: from the Lock's status, 0 when it cannot be read.
func (f *fakeLockManager) heldBy(ctx context.Context, projectKey string) int {
	status, err := f.GetLockStatus(ctx, projectKey)
	if err != nil || status == nil || !status.Locked {
		return 0
	}
	return status.PRNumber
}

// Snapshot reads what the older scripting says: whether the holder holds
// the Lock, its status, and its plan. A snapshot names the holder (the
// pull request a plan was admitted for, holder, or testPR) rather than
// the status's PR number, which the default status fixes at 99 for the
// unlock tests.
func (f *fakeLockManager) Snapshot(ctx context.Context, projectKey string) (*lock.Snapshot, error) {
	f.mu.Lock()
	pr, ok := f.holders[projectKey]
	if !ok {
		pr = f.holder
	}
	if pr == 0 {
		pr = testPR.Number
	}
	running := f.live(ctx, projectKey)
	f.mu.Unlock()

	if f.isLockedByPRFunc != nil {
		held, err := f.isLockedByPRFunc(ctx, projectKey, pr)
		if err != nil {
			return nil, err
		}
		if !held {
			return nil, nil
		}
	}
	status, err := f.GetLockStatus(ctx, projectKey)
	if err != nil {
		return nil, err
	}
	if status == nil || !status.Locked {
		return nil, nil
	}
	snap := &lock.Snapshot{Status: *status, Running: running}
	snap.Status.PRNumber = pr
	snap.Status.Running = running
	if status.State == lock.StatePlanReady {
		plan := lock.PlanRecord{Data: []byte("plan-data"), ImageDigest: testImageDigest}
		if f.getPlanFunc != nil {
			plan, err = f.getPlanFunc(ctx, projectKey, pr)
			if errors.Is(err, errNoPlan) {
				return snap, nil
			}
			if err != nil {
				return nil, err
			}
		}
		if plan.Commit == "" {
			plan.Commit, plan.BaseCommit = f.planCommit, testBaseSHA
			if plan.Commit == "" {
				plan.Commit = testPR.HeadSHA
			}
		}
		snap.Plan = &plan
	}
	return snap, nil
}

func (f *fakeLockManager) AdmitMutating(ctx context.Context, projectKey string, prNumber int, s *lock.Snapshot, a lock.Admission) (lock.AdmitResult, error) {
	switch {
	case s == nil:
		return lock.AdmitResult{}, nil
	case s.Status.PRNumber != prNumber:
		return lock.AdmitResult{HeldBy: s.Status.PRNumber}, nil
	case s.Running != nil:
		return lock.AdmitResult{Running: s.Running}, nil
	case s.Status.State != lock.StatePlanReady || s.Plan == nil:
		return lock.AdmitResult{}, nil
	}

	f.mu.Lock()
	defer f.mu.Unlock()
	// Another admission since the snapshot is the one move this fake can
	// see.
	if f.live(ctx, projectKey) != nil {
		return lock.AdmitResult{}, lock.ErrLockMoved
	}
	if err := f.admit(ctx, projectKey, prNumber, a); err != nil {
		return lock.AdmitResult{}, err
	}
	return lock.AdmitResult{Admitted: true}, nil
}

func (f *fakeLockManager) Apply(ctx context.Context, projectKey string, prNumber int, operationID string, ev lock.Event, plan *lock.PlanRecord) (lock.Transition, error) {
	f.end(projectKey, operationID)
	return f.event(ctx, projectKey, prNumber, ev, plan)
}

// event takes ev through the transition table, as Apply did before events
// named their Operation.
func (f *fakeLockManager) event(ctx context.Context, projectKey string, prNumber int, ev lock.Event, plan *lock.PlanRecord) (lock.Transition, error) {
	if f.applyFunc != nil {
		return f.applyFunc(ctx, projectKey, prNumber, ev, plan)
	}

	// A test that scripted which Projects this pull request holds keeps
	// deciding that: a Lock this PR does not hold has no transition to
	// take, which is what the close path reads as "skip".
	if f.isLockedByPRFunc != nil {
		held, err := f.isLockedByPRFunc(ctx, projectKey, prNumber)
		if err != nil || !held {
			return lock.Transition{}, err
		}
	}

	f.mu.Lock()
	defer f.mu.Unlock()
	f.applied = append(f.applied, ev)
	from, _ := f.state(projectKey)
	tr, ok := lock.ApplyEvent(from, ev)
	if !ok {
		return tr, nil
	}

	// The older injection points still witness the effects, so tests
	// written against them keep asserting what they meant — a Lock was
	// released, a plan was recorded — rather than which entry point did
	// it, which is this slice's business and not theirs.
	if tr.Released {
		if f.releaseLockFunc != nil {
			if err := f.releaseLockFunc(ctx, projectKey, prNumber); err != nil {
				return lock.Transition{}, err
			}
		}
		delete(f.states, projectKey)
		delete(f.holders, projectKey)
		return tr, nil
	}

	if plan != nil && f.storePlanFunc != nil {
		if err := f.storePlanFunc(ctx, projectKey, prNumber, *plan); err != nil {
			return lock.Transition{}, err
		}
	}
	f.setState(projectKey, tr.To)
	return tr, nil
}

func (f *fakeLockManager) EndOperation(ctx context.Context, projectKey string, prNumber int, operationID string) (lock.Transition, error) {
	f.end(projectKey, operationID)
	return lock.Transition{}, nil
}

func (f *fakeLockManager) Unlock(ctx context.Context, projectKey string, prNumber int) (lock.Transition, *lock.RunningOperation, error) {
	return f.release(ctx, projectKey, prNumber, lock.EventUnlocked)
}

func (f *fakeLockManager) ReleaseOnClose(ctx context.Context, projectKey string, prNumber int) (lock.Transition, *lock.RunningOperation, error) {
	return f.release(ctx, projectKey, prNumber, lock.EventPullRequestClosed)
}

// release leaves a Lock with a live running Operation held and names the
// Operation; otherwise it takes ev as any other event.
func (f *fakeLockManager) release(ctx context.Context, projectKey string, prNumber int, ev lock.Event) (lock.Transition, *lock.RunningOperation, error) {
	f.mu.Lock()
	running := f.live(ctx, projectKey)
	f.mu.Unlock()
	if running != nil {
		return lock.Transition{}, running, nil
	}
	tr, err := f.event(ctx, projectKey, prNumber, ev, nil)
	return tr, nil, err
}

// state reports the modeled state and whether the key was known. Callers
// hold f.mu.
func (f *fakeLockManager) state(projectKey string) (lock.LockState, bool) {
	s, ok := f.states[projectKey]
	if !ok {
		return lock.StatePlanning, false
	}
	return s, true
}

// appliedEvents returns the edges this fake was asked to take, so a test
// can witness which one the orchestrator classified rather than inferring
// it from the state that resulted.
func (f *fakeLockManager) appliedEvents() []lock.Event {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]lock.Event(nil), f.applied...)
}

func (f *fakeLockManager) setState(projectKey string, s lock.LockState) {
	if f.states == nil {
		f.states = make(map[string]lock.LockState)
	}
	f.states[projectKey] = s
}

func (f *fakeLockManager) GetLockStatus(ctx context.Context, projectKey string) (*lock.LockStatus, error) {
	if f.getLockStatusFunc != nil {
		return f.getLockStatusFunc(ctx, projectKey)
	}

	f.mu.Lock()
	defer f.mu.Unlock()
	// A key this fake has modeled reports the state it modeled. One it
	// has not reports StatePlanReady, which is what a Lock carrying a
	// usable plan looks like — the situation every test that reaches a
	// mutating Operation without first running a plan is describing.
	state, seen := f.state(projectKey)
	if !seen {
		state = lock.StatePlanReady
	}
	return &lock.LockStatus{Locked: true, PRNumber: 99, State: state, Running: f.live(ctx, projectKey)}, nil
}

// ListLocks returns the Locks the fake models whose key begins with
// keyPrefix, unless listLocksFunc scripts it.
func (f *fakeLockManager) ListLocks(ctx context.Context, keyPrefix string) ([]lock.ListedLock, error) {
	if f.listLocksFunc != nil {
		return f.listLocksFunc(ctx, keyPrefix)
	}

	f.mu.Lock()
	defer f.mu.Unlock()
	var out []lock.ListedLock
	for key, state := range f.states {
		if strings.HasPrefix(key, keyPrefix) {
			out = append(out, lock.ListedLock{ProjectKey: key, Status: lock.LockStatus{Locked: true, PRNumber: 99, State: state}})
		}
	}
	return out, nil
}

var _ lock.LockManager = (*fakeLockManager)(nil)

// errNoPlan is what a getPlanFunc returns for a Lock with no plan record,
// which the snapshot reads as a Lock without a plan.
var errNoPlan = errors.New("fake: no plan recorded")

// fakeExecuteClient is a minimal github.GitHubClient for execute.go's
// needs: CreateCheckRun, UpdateCheckRun, GenerateInstallationToken.
type fakeExecuteClient struct {
	github.GitHubClient
	createCheckRunErr error
	updateCheckRunErr error
	generateTokenErr  error
	// baseHead is the base branch's tip GetBranchHead answers, testBaseSHA
	// when empty; baseHeadErr fails the read instead.
	baseHead    string
	baseHeadErr error
	// gitmodules is served by GetFile for .gitmodules; absent means the
	// repository declares no submodules. Read-only after construction.
	gitmodules           []byte
	updateCheckRunCalled int
	// createdCheckRun/updatedCheckRun capture the last options each call
	// received, so tests can assert what the checks tab would show —
	// notably Title/Summary, which is where an Operation's outcome is
	// carried (the Name stays stable for required status checks).
	//
	// A command dispatches one goroutine per Target against a single
	// client, and the fake Runners finalize from goroutines of their own,
	// so these writes need the mutex. Tests read the fields directly
	// without locking, which is safe: runCommand waits for the dispatch
	// and for every fake Runner before returning, ordering every write
	// before any read a test performs afterwards.
	mu              sync.Mutex
	createdCheckRun github.CheckRunOptions
	// createdCheckRuns is every creation in order, for a test whose
	// Operation is finalized: the aggregate check may be created after
	// the Project's own.
	createdCheckRuns []github.CheckRunOptions
	updatedCheckRun  github.CheckRunOptions
	// tokenScope records what the last mint was asked to cover, so a test
	// can assert the Operation narrowed the credential rather than merely
	// obtaining one. Written from the same per-Target goroutines as the
	// two above, and guarded for the same reason.
	tokenScope github.TokenScope
	// prClosed makes GetPullRequest report the pull request closed, and
	// getPRErr makes the read fail. getPRCalls counts the reads, under mu.
	prClosed   bool
	getPRErr   error
	getPRCalls int
}

func (f *fakeExecuteClient) GetPullRequest(ctx context.Context, owner, repo string, prNumber int) (*github.PullRequest, error) {
	f.mu.Lock()
	f.getPRCalls++
	closed, err := f.prClosed, f.getPRErr
	f.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return &github.PullRequest{Number: prNumber, Open: !closed}, nil
}

func (f *fakeExecuteClient) CreateCheckRun(ctx context.Context, owner, repo string, opts github.CheckRunOptions) (int64, error) {
	f.mu.Lock()
	f.createdCheckRun = opts
	f.createdCheckRuns = append(f.createdCheckRuns, opts)
	f.mu.Unlock()
	if f.createCheckRunErr != nil {
		return 0, f.createCheckRunErr
	}
	return 555, nil
}
func (f *fakeExecuteClient) UpdateCheckRun(ctx context.Context, owner, repo string, checkRunID int64, opts github.CheckRunOptions) error {
	f.mu.Lock()
	f.updateCheckRunCalled++
	f.updatedCheckRun = opts
	f.mu.Unlock()
	return f.updateCheckRunErr
}

// GetFile serves .gitmodules for the token-scope lookup. The embedded
// GitHubClient is nil, so without this every execute test would panic the
// moment scoping started reading the repository.
func (f *fakeExecuteClient) GetFile(_ context.Context, _, _, path, _ string) ([]byte, error) {
	if path == ".gitmodules" && f.gitmodules != nil {
		return f.gitmodules, nil
	}
	return nil, github.ErrFileNotFound
}

// GetBranchHead answers the base branch's tip a plan merges.
func (f *fakeExecuteClient) GetBranchHead(_ context.Context, _, _, _ string) (string, error) {
	if f.baseHeadErr != nil {
		return "", f.baseHeadErr
	}
	if f.baseHead != "" {
		return f.baseHead, nil
	}
	return testBaseSHA, nil
}

func (f *fakeExecuteClient) GenerateInstallationToken(ctx context.Context, scope github.TokenScope) (github.InstallationToken, error) {
	f.mu.Lock()
	f.tokenScope = scope
	f.mu.Unlock()
	if f.generateTokenErr != nil {
		return github.InstallationToken{}, f.generateTokenErr
	}
	return github.InstallationToken{Token: "token"}, nil
}

// fakeJobCreator is the Kubernetes API and the Runner in one: once Create
// has returned a Job, a fake Runner reports the scripted result to orch
// through HandleResult, as a real Runner does over gRPC, extracting the
// operation ID from the Job's labels (jobs.BuildJob always sets
// jobs.OperationIDLabel). With no orch, no Runner ever reports.
//
// The fake Runner waits for the Job's name to be recorded first. A real
// Runner's Pod takes far longer than that to start; the fake has near-zero
// latency and would otherwise report while its dispatcher is still
// writing the record.
type fakeJobCreator struct {
	// t is assert.TestingT, not *testing.T, so this fake can also be
	// driven from a rapid.Check property test — *rapid.T satisfies
	// testify's TestingT (this repo's established convention).
	t         assert.TestingT
	orch      *Orchestrator
	createErr error
	// result is what the fake Runner reports: its Success, Output and
	// Changes. The rest of a ProjectResult is HandleResult's to fill in.
	result   github.ProjectResult
	statusFn func(ctx context.Context, jobName string) (*jobs.JobStatus, error)

	// reports tracks the fake Runners still reporting, so a test can wait
	// for them before reading what they wrote.
	reports sync.WaitGroup

	mu          sync.Mutex
	created     int
	capturedJob *batchv1.Job
}

// reportTo and waitForReports are methods so a fake embedding this one
// (recordingJobCreator) is bound and waited for the same way.
func (f *fakeJobCreator) reportTo(o *Orchestrator) { f.orch = o }

func (f *fakeJobCreator) waitForReports() { f.reports.Wait() }

func (f *fakeJobCreator) createCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.created
}

func (f *fakeJobCreator) lastCreatedJob() *batchv1.Job {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.capturedJob
}

func (f *fakeJobCreator) Create(ctx context.Context, job *batchv1.Job) (*batchv1.Job, error) {
	f.mu.Lock()
	f.created++
	f.capturedJob = job
	f.mu.Unlock()
	if f.createErr != nil {
		return nil, f.createErr
	}
	operationID := job.Labels[jobs.OperationIDLabel]
	job.Name = "turnip-runner-" + operationID
	if f.orch == nil {
		return job, nil
	}
	f.reports.Add(1)
	go func() {
		defer f.reports.Done()
		ctx := context.Background()
		// A test may return while this fake Runner still waits or reports,
		// and a test's helpers fail once it has returned; ended is closed
		// then (testing.T's Context is cancelled before its cleanups run),
		// so the fake stops rather than fail a test that already finished.
		var ended <-chan struct{}
		if c, ok := f.t.(interface{ Context() context.Context }); ok {
			ended = c.Context().Done()
		}
		// assert, not require: this runs on a non-test goroutine, and
		// require's FailNow/runtime.Goexit doesn't correctly fail the
		// test from here (this repo's testifylint go-require convention).
		deadline := time.After(5 * time.Second)
		for {
			rec, err := f.orch.records.get(ctx, operationID)
			if err == nil && rec != nil && rec.JobName != "" {
				break
			}
			select {
			case <-ended:
				return
			case <-deadline:
				assert.Fail(f.t, "the operation record never got its Job's name", "operation %s", operationID)
				return
			case <-time.After(time.Millisecond):
			}
		}
		err := f.orch.HandleResult(ctx, operationID, rpc.OperationResult{
			Success: f.result.Success,
			Output:  f.result.Output,
			Changes: rpc.ChangeSummary{
				Add:     int32(f.result.Changes.Add),
				Change:  int32(f.result.Changes.Change),
				Destroy: int32(f.result.Changes.Destroy),
			},
		})
		select {
		case <-ended:
		default:
			assert.NoError(f.t, err)
		}
	}()
	return job, nil
}

func (f *fakeJobCreator) Status(ctx context.Context, jobName string) (*jobs.JobStatus, error) {
	if f.statusFn != nil {
		return f.statusFn(ctx, jobName)
	}
	return &jobs.JobStatus{JobFound: false}, nil
}

func testOrchestrator(t *testing.T, locks lock.LockManager, jobsClient jobCreator) (*Orchestrator, *redis.Client) {
	t.Helper()
	client := newTestRedisClient(t)
	o := &Orchestrator{
		locks:    locks,
		jobs:     jobsClient,
		plugins:  testRegistry(),
		catalog:  testCatalog(),
		records:  newRecordStore(client),
		triggers: newTriggerStore(client),
		redis:    client,
		// Matches what a real Server has. Left nil, every override would
		// be refused — including a Project that merely pins a tool
		// version — and the failure would look like a lock or job problem
		// rather than an overrides one.
		allowedOverrides: defaultAllowedOverrides(),
		startTimeout:     5 * time.Minute,
		sweepInterval:    30 * time.Second,
	}
	bindFakeRunner(o)
	return o, client
}

// testImageDigest is the digest a fixture plan recorded, which every
// Mutating_Operation after it runs.
const testImageDigest = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func testHelmfileTarget() Target {
	return Target{
		Project: config.Project{
			Name: "helm-a", Directory: "a", Uses: "helmfile@v1.7.4",
			Tool: "helmfile", Image: "ghcr.io/helmfile/helmfile", ToolVersion: "v1.7.4",
		},
		Operation:   "diff",
		TriggeredBy: "auto",
	}
}

var testRepo = github.Repository{Owner: "owner", Name: "repo", URL: "https://github.com/owner/repo"}
var testPR = github.PullRequest{Number: 42, HeadSHA: "abc123", BaseRef: "main"}

// testBaseSHA is the tip of testPR's base branch the fakes report.
const testBaseSHA = "base000"

// jobEnvValue reads one environment value off a built Job, searching both
// the init and main containers — the Job's own environment is the only
// place a replayed scope is observable end to end.
func jobEnvValue(t *testing.T, job *batchv1.Job, name string) string {
	t.Helper()
	spec := job.Spec.Template.Spec
	for _, c := range spec.InitContainers {
		for _, env := range c.Env {
			if env.Name == name {
				return env.Value
			}
		}
	}
	for _, c := range spec.Containers {
		for _, env := range c.Env {
			if env.Name == name {
				return env.Value
			}
		}
	}
	t.Fatalf("no %s on the built Job", name)
	return ""
}

// The case that was impossible before this slice. A Helmfile plan records
// no artifact, so the apply that follows must still run. Asserted as
// behavior rather than as a mock expectation, because mock expectations
// handing back bytes the real plugin never produces are exactly what hid
// this bug for the life of the project.
func TestExecuteOne_ApplyAfterAPlanWithNoArtifactRuns(t *testing.T) {
	locks := &fakeLockManager{
		getPlanFunc: func(ctx context.Context, projectKey string, prNumber int) (lock.PlanRecord, error) {
			return lock.PlanRecord{ImageDigest: testImageDigest, Args: []string{"-l", "name=web"}}, nil
		},
	}
	jobsClient := &fakeJobCreator{t: t, result: github.ProjectResult{Success: true}}
	o, _ := testOrchestrator(t, locks, jobsClient)

	target := testHelmfileTarget()
	target.Operation = "apply"
	result := o.runOne(t, context.Background(), &fakeExecuteClient{}, testRepo, testPR, 1, target)

	assert.True(t, result.Success, "an apply must not be refused merely because its plan produced no bytes")
	assert.Equal(t, 1, jobsClient.createCount())
}

// Every mutating Operation replays the scope the plan recorded, not just
// the apply: a sync running unscoped after a scoped diff would change more
// than anyone reviewed.
func TestExecuteOne_MutatingOperationReplaysTheRecordedScope(t *testing.T) {
	locks := &fakeLockManager{
		getPlanFunc: func(ctx context.Context, projectKey string, prNumber int) (lock.PlanRecord, error) {
			return lock.PlanRecord{ImageDigest: testImageDigest, Args: []string{"-l", "name=web"}}, nil
		},
	}
	jobsClient := &fakeJobCreator{t: t, result: github.ProjectResult{Success: true}}
	o, _ := testOrchestrator(t, locks, jobsClient)

	target := testHelmfileTarget()
	target.Operation = "sync"
	o.runOne(t, context.Background(), &fakeExecuteClient{}, testRepo, testPR, 1, target)

	job := jobsClient.lastCreatedJob()
	require.NotNil(t, job, "a sync with a recorded plan must reach a Job")
	assert.Contains(t, jobEnvValue(t, job, "TURNIP_EXTRA_ARGS"), "name=web")
}

// Only the plan chooses a scope. Table-driven so an Operation a future
// Plugin adds is not silently exempt, and asserted by absence of side
// effects — asserting the message alone would pass with the guard placed
// after the Lock, the check run or the Job.
func TestExecuteOne_MutatingOperationsRefuseArguments(t *testing.T) {
	for _, operation := range []string{"apply", "sync"} {
		t.Run(operation, func(t *testing.T) {
			jobsClient := &fakeJobCreator{t: t}
			o, _ := testOrchestrator(t, &fakeLockManager{}, jobsClient)
			client := &fakeExecuteClient{}

			target := testHelmfileTarget()
			target.Operation = operation
			target.ExtraArgs = []string{"-l", "name=web"}
			result := o.runOne(t, context.Background(), client, testRepo, testPR, 1, target)

			assert.False(t, result.Success)
			assert.Contains(t, result.Output, "does not accept arguments")
			assert.Contains(t, result.Output, "-l name=web", "the refusal names what it refused")
			assert.Zero(t, jobsClient.createCount(), "no Job for an Operation that never ran")
			assert.Zero(t, client.updateCheckRunCalled, "and no check run either")
		})
	}
}

// The other half of the same rule, guarding against an over-broad refusal:
// a plan still accepts arguments, because it is the Operation whose output
// a human reviews.
// The Project_Check is named Operation first, so every diff lists together
// in the checks tab (aggregate-check-run Requirement 2.1).
func TestExecuteOne_ProjectCheckIsNamedOperationFirst(t *testing.T) {
	jobsClient := &fakeJobCreator{t: t, result: github.ProjectResult{Success: true}}
	o, _ := testOrchestrator(t, &fakeLockManager{}, jobsClient)
	client := &fakeExecuteClient{}

	o.runOne(t, context.Background(), client, testRepo, testPR, 1, testHelmfileTarget())

	assert.Equal(t, "turnip/diff/helm-a", client.createdCheckRun.Name)
}

func TestExecuteOne_PlanStillAcceptsArguments(t *testing.T) {
	jobsClient := &fakeJobCreator{t: t, result: github.ProjectResult{Success: true}}
	o, _ := testOrchestrator(t, &fakeLockManager{}, jobsClient)

	target := testHelmfileTarget()
	target.ExtraArgs = []string{"-l", "name=web"}
	result := o.runOne(t, context.Background(), &fakeExecuteClient{}, testRepo, testPR, 1, target)

	assert.True(t, result.Success)
	require.Equal(t, 1, jobsClient.createCount())
	assert.Contains(t, jobEnvValue(t, jobsClient.lastCreatedJob(), "TURNIP_EXTRA_ARGS"), "name=web")
}

func TestExecuteOne_PlanLockConflictIsRejected(t *testing.T) {
	locks := &fakeLockManager{
		acquireLockFunc: func(ctx context.Context, projectKey string, prNumber int, lockedBy string) (bool, error) {
			return false, nil
		},
		getLockStatusFunc: func(ctx context.Context, projectKey string) (*lock.LockStatus, error) {
			return &lock.LockStatus{Locked: true, PRNumber: 7}, nil
		},
	}
	o, _ := testOrchestrator(t, locks, &fakeJobCreator{t: t})
	client := &fakeExecuteClient{}

	dispatchedBefore := scrapeMetric(t, "turnip_operations_dispatched_total", map[string]string{"tool": "helmfile", "operation": "diff", "outcome": "rejected"})
	lockBefore := scrapeMetric(t, "turnip_lock_attempts_total", map[string]string{"outcome": "rejected"})

	result := o.runOne(t, context.Background(), client, testRepo, testPR, 1, testHelmfileTarget())
	assert.False(t, result.Success)
	assert.Contains(t, result.Output, "#7")

	assert.InDelta(t, dispatchedBefore+1, scrapeMetric(t, "turnip_operations_dispatched_total", map[string]string{"tool": "helmfile", "operation": "diff", "outcome": "rejected"}), 0.0001)
	assert.InDelta(t, lockBefore+1, scrapeMetric(t, "turnip_lock_attempts_total", map[string]string{"outcome": "rejected"}), 0.0001)
}

// Requirement 7.2: the refusal names the blocking pull request, which the
// comment renders as #N for GitHub to link.
func TestExecuteOne_PlanLockConflictCarriesTheBlockingPullRequest(t *testing.T) {
	locks := &fakeLockManager{
		acquireLockFunc: func(ctx context.Context, projectKey string, prNumber int, lockedBy string) (bool, error) {
			return false, nil
		},
		getLockStatusFunc: func(ctx context.Context, projectKey string) (*lock.LockStatus, error) {
			return &lock.LockStatus{Locked: true, PRNumber: 7}, nil
		},
	}
	o, _ := testOrchestrator(t, locks, &fakeJobCreator{t: t})

	result := o.runOne(t, context.Background(), &fakeExecuteClient{}, testRepo, testPR, 1, testHelmfileTarget())

	require.NotNil(t, result.BlockedBy, "a contended lock must identify its holder")
	assert.Equal(t, 7, result.BlockedBy.Number)
}

// Requirement 5.3: a holder that cannot be determined is reported without
// inventing a reference, so the comment says the Project is locked and
// stops there.
func TestExecuteOne_PlanLockConflictWithUnknownHolderInventsNothing(t *testing.T) {
	locks := &fakeLockManager{
		acquireLockFunc: func(ctx context.Context, projectKey string, prNumber int, lockedBy string) (bool, error) {
			return false, nil
		},
		getLockStatusFunc: func(ctx context.Context, projectKey string) (*lock.LockStatus, error) {
			return &lock.LockStatus{Locked: false}, nil
		},
	}
	o, _ := testOrchestrator(t, locks, &fakeJobCreator{t: t})

	result := o.runOne(t, context.Background(), &fakeExecuteClient{}, testRepo, testPR, 1, testHelmfileTarget())

	assert.False(t, result.Success)
	assert.Nil(t, result.BlockedBy, "an unidentifiable holder must not be fabricated")
	assert.Contains(t, result.Output, "locked by another PR")
}

func TestExecuteOne_ApplyWithoutLockIsRejected(t *testing.T) {
	locks := &fakeLockManager{
		isLockedByPRFunc: func(ctx context.Context, projectKey string, prNumber int) (bool, error) {
			return false, nil
		},
	}
	o, _ := testOrchestrator(t, locks, &fakeJobCreator{t: t})
	client := &fakeExecuteClient{}

	target := testHelmfileTarget()
	target.Operation = "apply"
	result := o.runOne(t, context.Background(), client, testRepo, testPR, 1, target)
	assert.False(t, result.Success)
	assert.Contains(t, result.Output, "new plan is required")
}

func TestExecuteOne_ApplyWithoutPlanDataIsRejected(t *testing.T) {
	locks := &fakeLockManager{
		getPlanFunc: func(ctx context.Context, projectKey string, prNumber int) (lock.PlanRecord, error) {
			return lock.PlanRecord{}, errNoPlan
		},
	}
	o, _ := testOrchestrator(t, locks, &fakeJobCreator{t: t})
	client := &fakeExecuteClient{}

	target := testHelmfileTarget()
	target.Operation = "apply"
	result := o.runOne(t, context.Background(), client, testRepo, testPR, 1, target)
	assert.False(t, result.Success)
	assert.Contains(t, result.Output, "new plan is required")
}

func TestExecuteOne_JobCreationErrorIsRejectedAndRecordCleanedUp(t *testing.T) {
	locks := &fakeLockManager{}
	jobsClient := &fakeJobCreator{t: t, createErr: errors.New("boom")}
	o, redisClient := testOrchestrator(t, locks, jobsClient)
	client := &fakeExecuteClient{}

	result := o.runOne(t, context.Background(), client, testRepo, testPR, 1, testHelmfileTarget())
	assert.False(t, result.Success)
	assert.Equal(t, 1, client.updateCheckRunCalled)
	assert.Equal(t, "Runner Job could not be created", client.updatedCheckRun.Title,
		"turnip's own failure is named, not reported like the tool rejecting the change")

	keys, err := o.records.ScanOperationKeys(context.Background())
	require.NoError(t, err)
	assert.Empty(t, keys, "operation record should be deleted after a job creation failure")
	_ = redisClient
}

func TestExecuteOne_SuccessfulPlanPublishesResult(t *testing.T) {
	locks := &fakeLockManager{}
	want := github.ProjectResult{ProjectName: "helm-a", Tool: "helmfile", Operation: "diff", Success: true, Output: "no changes"}
	jobsClient := &fakeJobCreator{t: t, result: want}
	o, _ := testOrchestrator(t, locks, jobsClient)
	client := &fakeExecuteClient{}

	dispatchedBefore := scrapeMetric(t, "turnip_operations_dispatched_total", map[string]string{"tool": "helmfile", "operation": "diff", "outcome": "success"})
	lockBefore := scrapeMetric(t, "turnip_lock_attempts_total", map[string]string{"outcome": "acquired"})
	durationCountBefore := scrapeMetric(t, "turnip_operation_duration_seconds", map[string]string{"tool": "helmfile", "operation": "diff"})

	result := o.runOne(t, context.Background(), client, testRepo, testPR, 1, testHelmfileTarget())
	// What the Runner reported, as finalization hands it to the trigger.
	assert.Equal(t, want.ProjectName, result.ProjectName)
	assert.Equal(t, want.Tool, result.Tool)
	assert.Equal(t, want.Operation, result.Operation)
	assert.True(t, result.Success)
	assert.Equal(t, want.Output, result.Output)

	assert.InDelta(t, dispatchedBefore+1, scrapeMetric(t, "turnip_operations_dispatched_total", map[string]string{"tool": "helmfile", "operation": "diff", "outcome": "success"}), 0.0001)
	assert.InDelta(t, lockBefore+1, scrapeMetric(t, "turnip_lock_attempts_total", map[string]string{"outcome": "acquired"}), 0.0001)
	assert.InDelta(t, durationCountBefore+1, scrapeMetric(t, "turnip_operation_duration_seconds", map[string]string{"tool": "helmfile", "operation": "diff"}), 0.0001)
}

func TestExecuteOne_PlanJobCarriesTheHeadAndTheBaseBranchTip(t *testing.T) {
	locks := &fakeLockManager{}
	jobsClient := &fakeJobCreator{t: t, result: github.ProjectResult{Success: true}}
	o, _ := testOrchestrator(t, locks, jobsClient)
	client := &fakeExecuteClient{}

	o.runOne(t, context.Background(), client, testRepo, testPR, 1, testHelmfileTarget())

	job := jobsClient.lastCreatedJob()
	require.NotNil(t, job)
	require.Len(t, job.Spec.Template.Spec.Containers, 1)
	env := make(map[string]string, len(job.Spec.Template.Spec.Containers[0].Env))
	for _, e := range job.Spec.Template.Spec.Containers[0].Env {
		env[e.Name] = e.Value
	}
	assert.Equal(t, testPR.HeadSHA, env["TURNIP_COMMIT_SHA"])
	assert.Equal(t, testBaseSHA, env["TURNIP_BASE_SHA"], "a plan merges the base branch's tip, read at dispatch")
}

// provisionedPlugin overrides a fake's Provisioning, so a test can tell
// the Spec the Target's Plugin declared from any other.
type provisionedPlugin struct {
	*fakePlugin
	spec provisioning.Spec
}

func (p provisionedPlugin) Provisioning() provisioning.Spec { return p.spec }

// The Job is provisioned as the Target's Plugin declares, for a Project
// running its Alias's image, with the tool image tagged by the version
// exactly as uses: wrote it. internal/jobs
// keeps no table of its own to fall back on, so this is the only route the
// Spec has.
func TestExecuteOne_JobIsProvisionedAsThePluginDeclares(t *testing.T) {
	jobsClient := &fakeJobCreator{t: t, result: github.ProjectResult{Success: true}}
	o, _ := testOrchestrator(t, &fakeLockManager{}, jobsClient)
	o.plugins["helmfile"] = provisionedPlugin{
		fakePlugin: o.plugins["helmfile"].(*fakePlugin),
		spec:       provisioning.Spec{Strategy: provisioning.CopyOut, Image: "registry.example.com/tools/helmfile", BinaryPath: "/usr/local/bin/helmfile"},
	}
	target := testHelmfileTarget()
	target.Project.Image = "registry.example.com/tools/helmfile"
	target.Project.ToolVersion = "v1.7.4"

	o.runOne(t, context.Background(), &fakeExecuteClient{}, testRepo, testPR, 1, target)

	job := jobsClient.lastCreatedJob()
	require.NotNil(t, job)
	var provision *corev1.Container
	for i, c := range job.Spec.Template.Spec.InitContainers {
		if c.Name == "provision-helmfile" {
			provision = &job.Spec.Template.Spec.InitContainers[i]
		}
	}
	require.NotNil(t, provision, "CopyOut adds an init container copying the binary out")
	assert.Equal(t, "registry.example.com/tools/helmfile:v1.7.4", provision.Image)
	assert.Contains(t, strings.Join(provision.Command, " "), "/usr/local/bin/helmfile")
}

// The Job internal/jobs/pin_test.go pins, reached through the wiring a real
// Server runs: the shipped registry supplies the Helmfile Plugin's Spec,
// and executeOne hands it to the real BuildJob. The pin alone passes the
// Spec in by hand, so it could not catch the orchestrator forgetting to
// fill it, or the Plugin declaring something other than what the pin
// expects (Slice 45, Requirement 6.1). The expected values are the pin's,
// written out literally for the same reason it writes them out.
func TestExecuteOne_ShippedHelmfileJobMatchesThePin(t *testing.T) {
	jobsClient := &fakeJobCreator{t: t, result: github.ProjectResult{Success: true}}
	o, _ := testOrchestrator(t, &fakeLockManager{}, jobsClient)
	o.plugins = NewPluginRegistry()
	o.runnerImage = "ghcr.io/turnip-sh/turnip/runner:v0.0.0-test"
	target := Target{
		Project: config.Project{
			Name:        "web",
			Directory:   "infra/web",
			Uses:        "helmfile@v1.7.4",
			Tool:        "helmfile",
			Image:       "ghcr.io/helmfile/helmfile",
			ToolVersion: "v1.7.4",
		},
		Operation:   "diff",
		TriggeredBy: "auto",
	}

	result := o.runOne(t, context.Background(), &fakeExecuteClient{}, testRepo, testPR, 1, target)
	require.True(t, result.Success, "the Job must be built and dispatched: %s", result.Output)

	job := jobsClient.lastCreatedJob()
	require.NotNil(t, job)
	spec := job.Spec.Template.Spec

	type shape struct {
		Name, Image string
		Command     []string
		Args        []string
	}
	shapes := func(cs []corev1.Container) []shape {
		out := make([]shape, 0, len(cs))
		for _, c := range cs {
			out = append(out, shape{Name: c.Name, Image: c.Image, Command: c.Command, Args: c.Args})
		}
		return out
	}
	assert.Equal(t, []shape{
		{Name: "copy-runner", Image: "ghcr.io/turnip-sh/turnip/runner:v0.0.0-test", Command: []string{"sh", "-c", "cp /runner /turnip/bin/runner"}},
		{Name: "clone", Image: "ghcr.io/turnip-sh/turnip/runner:v0.0.0-test", Args: []string{"clone"}},
	}, shapes(spec.InitContainers))
	assert.Equal(t, []shape{
		{Name: "runner", Image: "ghcr.io/helmfile/helmfile:v1.7.4", Command: []string{"/turnip/bin/runner"}},
	}, shapes(spec.Containers))
	assert.Equal(t, "v1.7.4", jobEnvValue(t, job, "TURNIP_TOOL_VERSION"))
}

// A check run that can't be created is invisible on the PR otherwise:
// the comment arrives, no check run appears, and the reason lives only in
// the Server log. The operation must still run — only the note is new.
func TestExecuteOne_CheckRunCreationFailureIsNotedInResult(t *testing.T) {
	locks := &fakeLockManager{}
	jobsClient := &fakeJobCreator{t: t, result: github.ProjectResult{Success: true, Output: "diff output"}}
	o, _ := testOrchestrator(t, locks, jobsClient)
	client := &fakeExecuteClient{createCheckRunErr: errors.New(`422 "summary", "title" weren't supplied`)}

	result := o.runOne(t, context.Background(), client, testRepo, testPR, 1, testHelmfileTarget())

	assert.True(t, result.Success, "a failed check run must not fail the operation")
	assert.Contains(t, result.Output, "diff output", "the Runner's own output is kept")
	assert.Contains(t, result.Output, `422 "summary", "title" weren't supplied`, "the underlying GitHub error is included")
	assert.True(t, strings.HasSuffix(result.Output, "\n\nNote: this project's GitHub check run could not be created ("+
		`422 "summary", "title" weren't supplied`+"). The operation itself is unaffected; "+
		"only its entry in the PR's checks tab is missing."), "the create note, exactly: %q", result.Output)
	assert.Equal(t, 1, jobsClient.createCount(), "the Runner Job still runs")
}

func TestExecuteOne_SucceedingCheckRunAddsNoNote(t *testing.T) {
	locks := &fakeLockManager{}
	jobsClient := &fakeJobCreator{t: t, result: github.ProjectResult{Success: true, Output: "diff output"}}
	o, _ := testOrchestrator(t, locks, jobsClient)
	client := &fakeExecuteClient{}

	result := o.runOne(t, context.Background(), client, testRepo, testPR, 1, testHelmfileTarget())

	assert.Equal(t, "diff output", result.Output)
}

func TestExecuteOne_JobCarriesServerDefaultServiceAccount(t *testing.T) {
	locks := &fakeLockManager{}
	jobsClient := &fakeJobCreator{t: t, result: github.ProjectResult{Success: true}}
	o, _ := testOrchestrator(t, locks, jobsClient)
	o.runnerServiceAccount = "turnip-runner"
	client := &fakeExecuteClient{}

	o.runOne(t, context.Background(), client, testRepo, testPR, 1, testHelmfileTarget())

	job := jobsClient.lastCreatedJob()
	require.NotNil(t, job)
	assert.Equal(t, "turnip-runner", job.Spec.Template.Spec.ServiceAccountName)
}

func TestExecuteOne_ProjectServiceAccountRefusedWhenNotAllowed(t *testing.T) {
	locks := &fakeLockManager{}
	jobsClient := &fakeJobCreator{t: t, result: github.ProjectResult{Success: true}}
	o, _ := testOrchestrator(t, locks, jobsClient)
	o.runnerServiceAccount = "turnip-runner"
	o.allowedOverrides = map[string]bool{}
	client := &fakeExecuteClient{}

	target := testHelmfileTarget()
	target.Project.Runner.ServiceAccount = "atlantis"

	result := o.runOne(t, context.Background(), client, testRepo, testPR, 1, target)

	assert.False(t, result.Success)
	assert.Contains(t, result.Output, "atlantis")
	assert.Equal(t, 0, jobsClient.createCount(), "a refused ServiceAccount must not create a Job")
}

func TestExecuteOne_ProjectServiceAccountUsedWhenAllowed(t *testing.T) {
	locks := &fakeLockManager{}
	jobsClient := &fakeJobCreator{t: t, result: github.ProjectResult{Success: true}}
	o, _ := testOrchestrator(t, locks, jobsClient)
	o.runnerServiceAccount = "turnip-runner"
	o.allowedOverrides = map[string]bool{overrideServiceAccount: true}
	client := &fakeExecuteClient{}

	target := testHelmfileTarget()
	target.Project.Runner.ServiceAccount = "turnip-runner-project"

	o.runOne(t, context.Background(), client, testRepo, testPR, 1, target)

	job := jobsClient.lastCreatedJob()
	require.NotNil(t, job)
	assert.Equal(t, "turnip-runner-project", job.Spec.Template.Spec.ServiceAccountName)
}

func TestBeginCommand_DispatchesEveryTargetAndEachCompletes(t *testing.T) {
	locks := &fakeLockManager{}
	jobsClient := &fakeJobCreator{t: t, result: github.ProjectResult{Success: true}}
	o, _ := testOrchestrator(t, locks, jobsClient)
	client := &fakeExecuteClient{}

	targets := []Target{testHelmfileTarget(), testHelmfileTarget()}
	targets[1].Project.Name = "helm-b"

	results := o.runCommand(t, context.Background(), client, testRepo, testPR, 1, targets)
	assert.Len(t, results, 2)
}

// An apply's running title says what it is about to change, from the plan
// the Lock recorded (check-run-titles Requirement 3.2).
func TestExecuteOne_ApplyCheckRunSaysWhatItWillChange(t *testing.T) {
	locks := &fakeLockManager{
		getPlanFunc: func(ctx context.Context, projectKey string, prNumber int) (lock.PlanRecord, error) {
			return lock.PlanRecord{ImageDigest: testImageDigest, Args: []string{"-l", "name=web"}, Summary: plugin.ChangeSummary{Add: 1, Change: 4, Destroy: 2}}, nil
		},
	}
	jobsClient := &fakeJobCreator{t: t, result: github.ProjectResult{Success: true}}
	o, _ := testOrchestrator(t, locks, jobsClient)
	client := &fakeExecuteClient{}

	target := testHelmfileTarget()
	target.Operation = "apply"
	o.runOne(t, context.Background(), client, testRepo, testPR, 1, target)

	require.NotEmpty(t, client.createdCheckRuns)
	assert.Equal(t, "running the recorded plan, +1 ~4 -2, -l name=web", client.createdCheckRuns[0].Title)
}

// A plan whose counts were not reported (a quiet Helmfile diff) is
// replayed under "succeeded", never under its zero counts as "no changes".
func TestExecuteOne_ApplyOfUnreportedPlanIsNotTitledNoChanges(t *testing.T) {
	locks := &fakeLockManager{
		getPlanFunc: func(ctx context.Context, projectKey string, prNumber int) (lock.PlanRecord, error) {
			return lock.PlanRecord{ImageDigest: testImageDigest, Args: []string{"-q"}, Unreported: true}, nil
		},
	}
	jobsClient := &fakeJobCreator{t: t, result: github.ProjectResult{Success: true}}
	o, _ := testOrchestrator(t, locks, jobsClient)
	client := &fakeExecuteClient{}

	target := testHelmfileTarget()
	target.Operation = "apply"
	o.runOne(t, context.Background(), client, testRepo, testPR, 1, target)

	require.NotEmpty(t, client.createdCheckRuns)
	assert.Equal(t, "running the recorded plan, succeeded, -q", client.createdCheckRuns[0].Title)
}

func TestExecuteOne_CheckRunCreatedWithRunningTitle(t *testing.T) {
	locks := &fakeLockManager{}
	jobsClient := &fakeJobCreator{t: t, result: github.ProjectResult{Success: true}}
	o, _ := testOrchestrator(t, locks, jobsClient)
	client := &fakeExecuteClient{}

	target := testHelmfileTarget()
	target.ExtraArgs = []string{"-l", "name=api"}
	o.runOne(t, context.Background(), client, testRepo, testPR, 1, target)

	assert.Equal(t, "running, -l name=api", client.createdCheckRun.Title)
	assert.NotEmpty(t, client.createdCheckRun.Summary, "GitHub rejects check-run output without a summary")
	assert.Equal(t, testPR.HeadSHA, client.createdCheckRun.HeadSHA)
}

func TestAppendCheckRunNote_CompleteNoteText(t *testing.T) {
	got := appendCheckRunNote(github.ProjectResult{Output: "out"}, checkComplete, errors.New("boom"))

	assert.Equal(t, "out\n\nNote: this project's GitHub check run could not be completed (boom). "+
		"The operation itself is unaffected, but its check stays in progress in the PR's checks tab until the operation runs again.", got.Output)
}

func TestAppendCheckRunNote_CreateNoteText(t *testing.T) {
	got := appendCheckRunNote(github.ProjectResult{Output: "out"}, checkCreate, errors.New("boom"))

	assert.Equal(t, "out\n\nNote: this project's GitHub check run could not be created (boom). "+
		"The operation itself is unaffected; only its entry in the PR's checks tab is missing.", got.Output)
}

func TestAppendCheckRunNote_NoErrorLeavesOutputAlone(t *testing.T) {
	got := appendCheckRunNote(github.ProjectResult{Output: "out"}, checkComplete, nil)

	assert.Equal(t, "out", got.Output)
}
