package orchestrator

import (
	"context"
	"time"

	batchv1 "k8s.io/api/batch/v1"

	"github.com/redis/go-redis/v9"

	"github.com/turnip-sh/turnip/internal/config"
	"github.com/turnip-sh/turnip/internal/github"
	"github.com/turnip-sh/turnip/internal/jobs"
	"github.com/turnip-sh/turnip/internal/lock"
)

// jobCreator is the small testability seam execute.go/sweep.go depend on
// instead of the concrete *jobs.Client, mirroring internal/lock's
// LockManager interface convention — jobs.Client itself stays a concrete
// struct (Slice 5).
type jobCreator interface {
	Create(ctx context.Context, job *batchv1.Job) (*batchv1.Job, error)
	Status(ctx context.Context, jobName string) (*jobs.JobStatus, error)
}

// defaultStartTimeout is how long a Runner Job has to produce its first
// log line or final result before the sweep (sweep.go) treats it as a
// start-timeout failure (Requirement 8.1).
const defaultStartTimeout = 5 * time.Minute

// defaultSweepInterval bounds how far past its start deadline a stuck Job
// can go before being reported — see design.md's "Sweep interval: 30
// seconds" note.
const defaultSweepInterval = 30 * time.Second

// Orchestrator implements github.EventHandler (reacting to pull_request
// and issue_comment webhooks) and rpc.OperationHandler (reacting to a
// Runner's log lines and final result), wiring Slices 1-5 into the
// complete webhook-to-operation flow.
// installationClientFunc adapts *github.AppAuth.InstallationClient (which
// returns the concrete *github.Client) into a github.GitHubClient-typed
// seam — the point where a test can substitute a fake, since
// *github.Client's own fields are all unexported and unreachable from
// this package.
type installationClientFunc func(installationID int64) github.GitHubClient

type Orchestrator struct {
	installationClient installationClientFunc
	locks              lock.LockManager
	jobs               jobCreator
	// buildJob is jobs.BuildJob when nil, which is what New leaves it.
	// It exists so tests can fail the build step: BuildJob no longer has
	// a failure its inputs can reach, since the version check it repeated
	// moved to parse time, but executeOne still handles its error, and a
	// refusal nothing exercises could break unnoticed.
	buildJob func(config.Project, jobs.OperationParams) (*batchv1.Job, error)
	plugins  PluginRegistry
	// catalog is what config.Parse resolves each Project's uses: against:
	// the Plugins' Aliases and the operator's Access_List (images.go).
	catalog config.Catalog
	records *recordStore
	// triggers holds the triggers carried across replicas (trigger.go).
	triggers *triggerStore
	// dispatch starts one Target's Operation for a trigger's command; see
	// carry.go. It is executeOne when nil, which is what New leaves it, and
	// exists so carrying a trigger forward can be tested without Jobs.
	dispatch                     dispatchFunc
	redis                        *redis.Client
	minimizeOutdatedPlanComments bool
	// maxCommentsPerProject caps the parts one Project's output takes in a
	// results comment; zero (an unset test fixture) means the default.
	maxCommentsPerProject int
	runnerServerAddr      string
	runnerImage           string
	// runnerServiceAccount/allowedOverrides come from
	// Config.RunnerServiceAccount and Config.AllowedOverrides;
	// serviceaccount.go and overrides.go turn them plus a Project into the
	// Pod's ServiceAccountName and the answer to whether that Project may
	// pin its own tool version.
	runnerServiceAccount string
	allowedOverrides     map[string]bool
	// cloneSubmodules is the Server-wide Submodule_Mode from
	// Config.CloneSubmodules; submodules.go turns it plus a Target's
	// repository-scoped clone block into the mode the Job's clone uses.
	cloneSubmodules string
	// mutationRequirements is the Requirement_Set from
	// Config.MutationRequirements. Empty asks GitHub nothing and gates
	// nothing (mutationrequirements.go).
	mutationRequirements []string
	// requirementSleep waits between mergeability reads; nil waits for
	// real. It exists so a test does not spend the bounded wait.
	requirementSleep func(ctx context.Context, d time.Duration) error
	// runnerNamespace is the namespace Runner Jobs are created in, which
	// is also where a repository's Secret lives. New reads it from the
	// Jobs client, so it cannot disagree with where Jobs actually go. Only
	// the sweep's start-timeout hint reads it.
	runnerNamespace string

	// runnerIdleTimeout/runnerDeadline come from Config.RunnerIdleTimeout
	// and Config.RunnerDeadline, set by WithRunnerTimeouts. Zero (an unset
	// test fixture) leaves BuildJob to apply the defaults.
	runnerIdleTimeout time.Duration
	runnerDeadline    time.Duration

	startTimeout  time.Duration
	sweepInterval time.Duration
	// triggerRetryBackoff is the wait before the second attempt at a
	// trigger step that Redis failed, doubled before each one after
	// (retryTrigger). Zero, an unset test fixture, retries without waiting.
	triggerRetryBackoff time.Duration
}

// WithRunnerTimeouts sets the idle timeout every Runner is told and the
// deadline every Runner Job gets (Config.RunnerIdleTimeout and
// Config.RunnerDeadline), and returns o.
func (o *Orchestrator) WithRunnerTimeouts(idle, deadline time.Duration) *Orchestrator {
	o.runnerIdleTimeout = idle
	o.runnerDeadline = deadline
	return o
}

// New constructs an Orchestrator. runnerServerAddr is the address a
// Runner Pod dials to reach the Server's gRPC endpoint (Config.RunnerServerAddr).
// runnerImage is the Runner Job's container image (Config.RunnerImage) —
// empty lets internal/jobs.BuildJob fall back to its own default.
func New(
	appAuth *github.AppAuth,
	locks lock.LockManager,
	jobsClient *jobs.Client,
	plugins PluginRegistry,
	catalog config.Catalog,
	redisClient *redis.Client,
	minimizeOutdatedPlanComments bool,
	maxCommentsPerProject int,
	runnerServerAddr string,
	runnerImage string,
	runnerServiceAccount string,
	allowedOverrides map[string]bool,
	cloneSubmodules string,
	mutationRequirements []string,
) *Orchestrator {
	o := &Orchestrator{
		installationClient:           func(id int64) github.GitHubClient { return appAuth.InstallationClient(id) },
		locks:                        locks,
		jobs:                         jobsClient,
		plugins:                      plugins,
		catalog:                      catalog,
		records:                      newRecordStore(redisClient),
		triggers:                     newTriggerStore(redisClient),
		redis:                        redisClient,
		minimizeOutdatedPlanComments: minimizeOutdatedPlanComments,
		maxCommentsPerProject:        maxCommentsPerProject,
		runnerServerAddr:             runnerServerAddr,
		runnerImage:                  runnerImage,

		runnerServiceAccount: runnerServiceAccount,
		allowedOverrides:     allowedOverrides,
		cloneSubmodules:      cloneSubmodules,
		mutationRequirements: mutationRequirements,

		startTimeout:        defaultStartTimeout,
		sweepInterval:       defaultSweepInterval,
		triggerRetryBackoff: defaultTriggerRetryBackoff,
	}
	if jobsClient != nil {
		o.runnerNamespace = jobsClient.Namespace()
	}
	return o
}

// maxParts returns the per-Project comment cap to hand to
// github.BuildConsolidatedComment.
func (o *Orchestrator) maxParts() int {
	if o.maxCommentsPerProject < 1 {
		return defaultMaxCommentsPerProject
	}
	return o.maxCommentsPerProject
}
