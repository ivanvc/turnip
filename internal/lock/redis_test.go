package lock

import (
	"context"
	"encoding/json"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/turnip-sh/turnip/internal/plugin"
)

// testRecordTTL is the Operation Record TTL the tests construct with.
const testRecordTTL = 25 * time.Hour

func testRecords() Records {
	return Records{Key: recordKey, TTL: testRecordTTL}
}

func recordKey(operationID string) string {
	return "operation:" + operationID
}

func newTestManager(t *testing.T) (*RedisLockManager, *miniredis.Miniredis) {
	t.Helper()
	mr := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: mr.Addr(), MaxRetries: -1})
	t.Cleanup(func() { _ = client.Close() })
	return NewRedisLockManager(client, testRecords()), mr
}

var opSeq atomic.Int64

// admission builds a fresh Operation's admission, with a record naming it.
func admission(operation string) Admission {
	id := fmt.Sprintf("op-%d", opSeq.Add(1))
	return Admission{
		Running: RunningOperation{ID: id, Operation: operation},
		Record:  []byte(`{"id":"` + id + `"}`),
	}
}

// testCommit is the commit storePlan records when a test gives none, so
// that the plan reads back as a plan.
const testCommit = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

// acquireLock, storePlan and releaseLock are test-side spellings of the
// entry points, so these tests read as the sequences they describe rather
// than as event names. They go through the real doors. The URL argument
// is ignored; it stays so the transition table's tests read unchanged.
func acquireLock(ctx context.Context, m *RedisLockManager, key string, pr int, _ string, by string) (bool, error) {
	res, err := m.AcquireForPlan(ctx, key, pr, by, admission("plan"))
	return res.Admitted, err
}

// storePlan reports a successful plan from the Lock's running Operation.
func storePlan(ctx context.Context, m *RedisLockManager, key string, pr int, rec PlanRecord) error {
	if rec.Commit == "" {
		rec.Commit = testCommit
	}
	_, err := m.Apply(ctx, key, pr, runningID(ctx, m, key), EventPlanApplicable, &rec)
	return err
}

func releaseLock(ctx context.Context, m *RedisLockManager, key string, pr int) error {
	_, _, err := m.Unlock(ctx, key, pr)
	return err
}

// runningID is the id of the Operation running under key's Lock, or ""
// when none is.
func runningID(ctx context.Context, m *RedisLockManager, key string) string {
	s, err := m.Snapshot(ctx, key)
	if err != nil || s == nil || s.Running == nil {
		return ""
	}
	return s.Running.ID
}

// getPlan is the plan a mutating admission would see, or nil.
func getPlan(t *testing.T, m *RedisLockManager, key string) *PlanRecord {
	t.Helper()
	s, err := m.Snapshot(context.Background(), key)
	require.NoError(t, err)
	if s == nil {
		return nil
	}
	return s.Plan
}

func TestFullLifecycleSequence(t *testing.T) {
	ctx := context.Background()
	m, _ := newTestManager(t)
	const projectKey = "owner/repo/project"

	ok, err := acquireLock(ctx, m, projectKey, 1, "https://example.com/pr/1", "alice")
	require.NoError(t, err)
	require.True(t, ok)

	summary := plugin.ChangeSummary{Add: 1, Change: 2, Destroy: 3}
	require.NoError(t, storePlan(ctx, m, projectKey, 1, PlanRecord{Data: []byte("plan-bytes"), Summary: summary}))

	plan := getPlan(t, m, projectKey)
	require.NotNil(t, plan)
	assert.Equal(t, "plan-bytes", string(plan.Data))
	assert.Equal(t, summary, plan.Summary)

	status, err := m.GetLockStatus(ctx, projectKey)
	require.NoError(t, err)
	assert.True(t, status.Locked)
	assert.Equal(t, 1, status.PRNumber)
	assert.Equal(t, StatePlanReady, status.State)
	assert.Equal(t, summary, status.PlanSummary)
	assert.Nil(t, status.Running, "the plan's result ended it")

	require.NoError(t, releaseLock(ctx, m, projectKey, 1))

	status, err = m.GetLockStatus(ctx, projectKey)
	require.NoError(t, err)
	assert.False(t, status.Locked)
}

func TestAcquireLock_DifferentPRFails(t *testing.T) {
	ctx := context.Background()
	m, _ := newTestManager(t)
	const projectKey = "owner/repo/project"

	ok, err := acquireLock(ctx, m, projectKey, 1, "https://example.com/pr/1", "alice")
	require.NoError(t, err)
	require.True(t, ok)
	require.NoError(t, storePlan(ctx, m, projectKey, 1, PlanRecord{Data: []byte("plan-bytes"), Summary: plugin.ChangeSummary{Add: 1}}))

	res, err := m.AcquireForPlan(ctx, projectKey, 2, "bob", admission("plan"))
	require.NoError(t, err)
	assert.False(t, res.Admitted, "PR 1 already holds the lock")
	assert.Equal(t, 1, res.HeldBy)

	// PR 1's lock and plan must be untouched.
	plan := getPlan(t, m, projectKey)
	require.NotNil(t, plan)
	assert.Equal(t, "plan-bytes", string(plan.Data), "unaffected by failed PR 2 acquire")
}

func TestStorePlan_WrongPRFails(t *testing.T) {
	ctx := context.Background()
	m, _ := newTestManager(t)
	const projectKey = "owner/repo/project"

	_, err := acquireLock(ctx, m, projectKey, 1, "https://example.com/pr/1", "alice")
	require.NoError(t, err)

	err = storePlan(ctx, m, projectKey, 2, PlanRecord{Data: []byte("plan-bytes")})
	require.ErrorIs(t, err, ErrLockedByOtherPR)

	assert.Nil(t, getPlan(t, m, projectKey), "lock must be untouched")
}

func TestSnapshot_NoPlanYet(t *testing.T) {
	ctx := context.Background()
	m, _ := newTestManager(t)
	const projectKey = "owner/repo/project"

	_, err := acquireLock(ctx, m, projectKey, 1, "https://example.com/pr/1", "alice")
	require.NoError(t, err)

	s, err := m.Snapshot(ctx, projectKey)
	require.NoError(t, err)
	require.NotNil(t, s)
	assert.Nil(t, s.Plan)
	assert.Equal(t, StatePlanning, s.Status.State)
	assert.Equal(t, 1, s.Status.PRNumber)
}

func TestSnapshot_NoLockIsNil(t *testing.T) {
	m, _ := newTestManager(t)
	s, err := m.Snapshot(context.Background(), "owner/repo/project")
	require.NoError(t, err)
	assert.Nil(t, s)
}

// TestStorePlan_RecordsAPlanWithNoArtifact is the Helmfile shape: a plan
// that succeeds and produces no bytes. Before the Lock recorded a state
// this stored nothing retrievable, so every apply that followed was
// refused as though no plan had run.
func TestStorePlan_RecordsAPlanWithNoArtifact(t *testing.T) {
	ctx := context.Background()
	m, _ := newTestManager(t)
	const projectKey = "owner/repo/project"

	_, err := acquireLock(ctx, m, projectKey, 1, "https://example.com/pr/1", "alice")
	require.NoError(t, err)

	summary := plugin.ChangeSummary{Change: 4}
	require.NoError(t, storePlan(ctx, m, projectKey, 1, PlanRecord{Args: []string{"-l", "name=web"}, Summary: summary}))

	plan := getPlan(t, m, projectKey)
	require.NotNil(t, plan, "a plan with no artifact is still a plan")
	assert.Empty(t, plan.Data)
	assert.Equal(t, []string{"-l", "name=web"}, plan.Args)
	assert.Equal(t, summary, plan.Summary)

	status, err := m.GetLockStatus(ctx, projectKey)
	require.NoError(t, err)
	assert.Equal(t, StatePlanReady, status.State, "the comment must be able to offer an apply")
}

// TestStorePlan_RecordsUnreported checks that whether a plan's counts were
// reported round-trips with the plan, and that a later reported plan clears
// it rather than keeping a stale flag.
func TestStorePlan_RecordsUnreported(t *testing.T) {
	ctx := context.Background()
	m, _ := newTestManager(t)
	const projectKey = "owner/repo/project"

	_, err := acquireLock(ctx, m, projectKey, 1, "https://example.com/pr/1", "alice")
	require.NoError(t, err)

	require.NoError(t, storePlan(ctx, m, projectKey, 1, PlanRecord{Args: []string{"-q"}, Unreported: true}))
	plan := getPlan(t, m, projectKey)
	require.NotNil(t, plan)
	assert.True(t, plan.Unreported)

	_, err = acquireLock(ctx, m, projectKey, 1, "https://example.com/pr/1", "alice")
	require.NoError(t, err)
	require.NoError(t, storePlan(ctx, m, projectKey, 1, PlanRecord{Summary: plugin.ChangeSummary{Change: 1}}))
	plan = getPlan(t, m, projectKey)
	require.NotNil(t, plan)
	assert.False(t, plan.Unreported, "a reported plan replaces the flag")
}

// TestStorePlan_RecordsImageDigestAndCommits checks that the digest of
// the image a plan ran in and the commits it ran at round-trip through the
// store beside the rest of the plan, and that a later plan without a
// digest clears it rather than keeping a stale one.
func TestStorePlan_RecordsImageDigestAndCommits(t *testing.T) {
	ctx := context.Background()
	m, mr := newTestManager(t)
	const projectKey = "owner/repo/project"
	const digest = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

	_, err := acquireLock(ctx, m, projectKey, 1, "https://example.com/pr/1", "alice")
	require.NoError(t, err)

	rec := PlanRecord{
		Data:        []byte("plan-bytes"),
		Args:        []string{"-l", "name=web"},
		Summary:     plugin.ChangeSummary{Add: 1},
		ImageDigest: digest,
		Commit:      "a1",
		BaseCommit:  "m1",
	}
	require.NoError(t, storePlan(ctx, m, projectKey, 1, rec))

	plan := getPlan(t, m, projectKey)
	require.NotNil(t, plan)
	assert.Equal(t, rec, *plan)

	raw, err := mr.Get(lockKey(projectKey))
	require.NoError(t, err)
	assert.Contains(t, raw, `"plan_commit":"a1"`)
	assert.Contains(t, raw, `"plan_base_commit":"m1"`)
	assert.NotContains(t, raw, "pull_request_url")

	_, err = acquireLock(ctx, m, projectKey, 1, "https://example.com/pr/1", "alice")
	require.NoError(t, err)
	require.NoError(t, storePlan(ctx, m, projectKey, 1, PlanRecord{Summary: plugin.ChangeSummary{Add: 1}}))

	plan = getPlan(t, m, projectKey)
	require.NotNil(t, plan)
	assert.Empty(t, plan.ImageDigest, "a re-plan whose digest could not be read must not inherit the previous one")
	assert.Empty(t, plan.BaseCommit, "nor the previous plan's base commit")
}

// TestStorePlan_RecordsAbsentArguments pins Requirement 1.3: a plan that
// ran with no arguments is distinguishable from no plan at all.
func TestStorePlan_RecordsAbsentArguments(t *testing.T) {
	ctx := context.Background()
	m, _ := newTestManager(t)
	const projectKey = "owner/repo/project"

	_, err := acquireLock(ctx, m, projectKey, 1, "https://example.com/pr/1", "alice")
	require.NoError(t, err)
	require.NoError(t, storePlan(ctx, m, projectKey, 1, PlanRecord{}))

	plan := getPlan(t, m, projectKey)
	require.NotNil(t, plan)
	assert.Empty(t, plan.Args)
}

// A plan recorded without a commit reads as no plan: a Lock written
// before commits were recorded asks for a re-plan rather than guessing
// where to apply.
func TestSnapshot_PlanWithoutCommitIsNoPlan(t *testing.T) {
	ctx := context.Background()
	m, _ := newTestManager(t)
	const projectKey = "owner/repo/project"

	a := admission("plan")
	_, err := m.AcquireForPlan(ctx, projectKey, 1, "alice", a)
	require.NoError(t, err)
	_, err = m.Apply(ctx, projectKey, 1, a.Running.ID, EventPlanApplicable, &PlanRecord{Args: []string{"-l", "name=web"}})
	require.NoError(t, err)

	s, err := m.Snapshot(ctx, projectKey)
	require.NoError(t, err)
	require.NotNil(t, s)
	assert.Equal(t, StatePlanReady, s.Status.State)
	assert.Nil(t, s.Plan)
}

// TestSnapshot_LegacyLockHasNoPlan covers the migration: a Lock written
// before states existed decodes stale, so its pull request is asked to
// re-plan rather than replaying an unrecorded scope.
func TestSnapshot_LegacyLockHasNoPlan(t *testing.T) {
	m, mr := newTestManager(t)
	const projectKey = "owner/repo/project"

	legacy := `{"pr_number":1,"pull_request_url":"https://example.com/pr/1","locked_by":"alice","plan_data":"cGxhbg=="}`
	require.NoError(t, mr.Set(lockKey(projectKey), legacy))

	assert.Nil(t, getPlan(t, m, projectKey), "a pre-upgrade lock must ask for a re-plan")
}

func TestReleaseLock_NoLockIsNoop(t *testing.T) {
	ctx := context.Background()
	m, _ := newTestManager(t)

	assert.NoError(t, releaseLock(ctx, m, "owner/repo/project", 1))
}

func TestReleaseLock_WrongPRFails(t *testing.T) {
	ctx := context.Background()
	m, _ := newTestManager(t)
	const projectKey = "owner/repo/project"

	_, err := acquireLock(ctx, m, projectKey, 1, "https://example.com/pr/1", "alice")
	require.NoError(t, err)

	err = releaseLock(ctx, m, projectKey, 2)
	require.ErrorIs(t, err, ErrLockedByOtherPR)

	status, err := m.GetLockStatus(ctx, projectKey)
	require.NoError(t, err)
	assert.True(t, status.Locked, "failed release by PR 2 must not release the lock")
	assert.Equal(t, 1, status.PRNumber)
}

func TestGetLockStatus_Unlocked(t *testing.T) {
	ctx := context.Background()
	m, _ := newTestManager(t)

	status, err := m.GetLockStatus(ctx, "owner/repo/project")
	require.NoError(t, err)
	assert.False(t, status.Locked)
}

func TestGetLockStatus_LockedWithPlan(t *testing.T) {
	ctx := context.Background()
	m, _ := newTestManager(t)
	const projectKey = "owner/repo/project"

	_, err := acquireLock(ctx, m, projectKey, 1, "https://example.com/pr/1", "alice")
	require.NoError(t, err)
	summary := plugin.ChangeSummary{Add: 4, Change: 5, Destroy: 6}
	require.NoError(t, storePlan(ctx, m, projectKey, 1, PlanRecord{Data: []byte("plan-bytes"), Summary: summary}))

	status, err := m.GetLockStatus(ctx, projectKey)
	require.NoError(t, err)
	assert.True(t, status.Locked)
	assert.Equal(t, 1, status.PRNumber)
	assert.Equal(t, "alice", status.LockedBy)
	assert.Equal(t, StatePlanReady, status.State)
	assert.Equal(t, summary, status.PlanSummary)
}

func TestGetLockStatus_ReportsTheLiveRunningOperation(t *testing.T) {
	ctx := context.Background()
	m, mr := newTestManager(t)
	const projectKey = "owner/repo/project"

	a := admission("plan")
	_, err := m.AcquireForPlan(ctx, projectKey, 1, "alice", a)
	require.NoError(t, err)

	status, err := m.GetLockStatus(ctx, projectKey)
	require.NoError(t, err)
	require.NotNil(t, status.Running)
	assert.Equal(t, a.Running, *status.Running)

	mr.Del(recordKey(a.Running.ID))
	status, err = m.GetLockStatus(ctx, projectKey)
	require.NoError(t, err)
	assert.Nil(t, status.Running, "an Operation whose record is gone is not running")
}

func TestGetLockData_DecodeErrorPropagates(t *testing.T) {
	ctx := context.Background()
	m, mr := newTestManager(t)
	const projectKey = "owner/repo/project"

	require.NoError(t, mr.Set(lockKey(projectKey), "not-json"))

	_, err := m.GetLockStatus(ctx, projectKey)
	assert.Error(t, err, "want a decode error for a corrupted lock value")
}

func TestConnectionFailurePropagates(t *testing.T) {
	ctx := context.Background()
	m, mr := newTestManager(t)
	const projectKey = "owner/repo/project"

	_, err := acquireLock(ctx, m, projectKey, 1, "https://example.com/pr/1", "alice")
	require.NoError(t, err)
	require.NoError(t, storePlan(ctx, m, projectKey, 1, PlanRecord{Data: []byte("plan-bytes")}))
	s, err := m.Snapshot(ctx, projectKey)
	require.NoError(t, err)

	mr.Close()

	_, err = acquireLock(ctx, m, projectKey, 2, "https://example.com/pr/2", "bob")
	require.Error(t, err)

	_, err = m.Apply(ctx, projectKey, 1, "op", EventPlanApplicable, &PlanRecord{})
	require.Error(t, err)

	_, err = m.Snapshot(ctx, projectKey)
	require.Error(t, err)

	_, err = m.AdmitMutating(ctx, projectKey, 1, s, admission("apply"))
	require.Error(t, err)
	require.NotErrorIs(t, err, ErrLockMoved)

	_, err = m.EndOperation(ctx, projectKey, 1, "op")
	require.Error(t, err)

	err = releaseLock(ctx, m, projectKey, 1)
	require.Error(t, err)

	_, _, err = m.ReleaseOnClose(ctx, projectKey, 1)
	require.Error(t, err)

	_, err = m.GetLockStatus(ctx, projectKey)
	require.Error(t, err)
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	require.NoError(t, err)
	return string(b)
}
