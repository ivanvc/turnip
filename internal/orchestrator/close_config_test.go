package orchestrator

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/turnip-sh/turnip/internal/github"
	"github.com/turnip-sh/turnip/internal/lock"
)

// Feature: fix-lock-release-on-close, task 1.2. Closing a pull request
// finds its Locks among the repository's and never reads turnip.yaml, so
// what the head commit's configuration says cannot keep a Lock held.

const closeConfigPR = 42

// closeConfigCouldNotRead is the comment a failed listing gets.
const closeConfigCouldNotRead = "turnip could not read this pull request's locks, so none were released. Reopen and close the pull request to try again."

// closeConfigReleases records the keys passed to ReleaseOnClose.
type closeConfigReleases struct {
	mu   sync.Mutex
	keys []string
}

func (r *closeConfigReleases) add(key string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.keys = append(r.keys, key)
}

func (r *closeConfigReleases) snapshot() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.keys...)
}

// closeConfigOrchestrator builds an Orchestrator whose lock manager lists
// the given holders (name to pull request) and releases every Lock the
// closing pull request holds, recording the keys released.
func closeConfigOrchestrator(t *testing.T, held map[string]int) (*Orchestrator, *closeConfigReleases) {
	t.Helper()
	rec := &closeConfigReleases{}
	locks := &fakeLockManager{
		listLocksFunc: listHeld(held),
		applyFunc: func(_ context.Context, key string, pr int, ev lock.Event, _ *lock.PlanRecord) (lock.Transition, error) {
			if ev != lock.EventPullRequestClosed {
				return lock.Transition{}, nil
			}
			rec.add(key)
			return lock.Transition{Released: true}, nil
		},
	}
	client := newTestRedisClient(t)
	o := &Orchestrator{locks: locks, plugins: testRegistry(), catalog: testCatalog(), records: newRecordStore(client), triggers: newTriggerStore(client), redis: client}
	require.NoError(t, o.records.SetPlanCommentRecord(context.Background(), "owner", "repo", closeConfigPR, []string{"node-1"}))
	return o, rec
}

func closeConfigEvent() *github.WebhookEvent {
	return &github.WebhookEvent{
		Action:       "closed",
		Repository:   github.Repository{Owner: "owner", Name: "repo"},
		PullRequest:  &github.PullRequest{Number: closeConfigPR, HeadSHA: "abc", HeadRepo: github.Repository{Owner: "owner", Name: "repo"}},
		Installation: github.Installation{ID: 1},
	}
}

// closeConfigClose closes the pull request and returns its comments after
// checking that no configuration was requested and the plan-comment record
// is gone.
func closeConfigClose(t *testing.T, o *Orchestrator, client *fakePRClient) []string {
	t.Helper()
	require.NoError(t, o.handlePRClosed(context.Background(), client, closeConfigEvent()))

	client.mu.Lock()
	calls := append([]string(nil), client.getFileCalls...)
	client.mu.Unlock()
	assert.Empty(t, calls, "close reads no configuration")

	rec, err := o.records.GetPlanCommentRecord(context.Background(), "owner", "repo", closeConfigPR)
	require.NoError(t, err)
	assert.Nil(t, rec, "the plan-comment record is deleted")

	client.mu.Lock()
	defer client.mu.Unlock()
	return append([]string(nil), client.posted...)
}

func TestClose_InvalidConfigReleasesAndLists(t *testing.T) {
	o, rec := closeConfigOrchestrator(t, map[string]int{"web": closeConfigPR})
	client := &fakePRClient{files: map[string][]byte{"turnip.yaml": []byte(invalidTurnipYAML)}}

	posted := closeConfigClose(t, o, client)

	assert.Equal(t, []string{"owner/repo/web"}, rec.snapshot())
	assert.Equal(t, []string{"Unlocked the following projects since this PR closed:\n- web\n"}, posted)
}

func TestClose_ProjectRemovedFromConfigStillReleased(t *testing.T) {
	o, rec := closeConfigOrchestrator(t, map[string]int{"web": closeConfigPR})
	// The head commit's configuration no longer names web.
	client := &fakePRClient{files: map[string][]byte{"turnip.yaml": []byte(validTurnipYAML)}}

	posted := closeConfigClose(t, o, client)

	assert.Equal(t, []string{"owner/repo/web"}, rec.snapshot())
	assert.Equal(t, []string{"Unlocked the following projects since this PR closed:\n- web\n"}, posted)
}

func TestClose_MovedDirectoryInConfigListedUnderLockName(t *testing.T) {
	o, rec := closeConfigOrchestrator(t, map[string]int{"web": closeConfigPR})
	// web's directory moved, so the head commit names the Project frontend.
	const moved = `
schemaVersion: v1alpha3
projects:
  - directory: frontend
    uses: helmfile@v1.7.4
`
	client := &fakePRClient{files: map[string][]byte{"turnip.yaml": []byte(moved)}}

	posted := closeConfigClose(t, o, client)

	assert.Equal(t, []string{"owner/repo/web"}, rec.snapshot())
	assert.Equal(t, []string{"Unlocked the following projects since this PR closed:\n- web\n"}, posted)
}

func TestClose_UnreadableLocksReleasesNothing(t *testing.T) {
	o, rec := closeConfigOrchestrator(t, map[string]int{"web": closeConfigPR})
	o.locks.(*fakeLockManager).listLocksFunc = func(context.Context, string) ([]lock.ListedLock, error) {
		return nil, errors.New("redis down")
	}
	client := &fakePRClient{files: map[string][]byte{"turnip.yaml": []byte(validTurnipYAML)}}

	posted := closeConfigClose(t, o, client)

	assert.Empty(t, rec.snapshot(), "no ReleaseOnClose call")
	assert.Equal(t, []string{closeConfigCouldNotRead}, posted)
}

func TestClose_NoConfigurationServedStillReleasesEveryLock(t *testing.T) {
	o, rec := closeConfigOrchestrator(t, map[string]int{"web": closeConfigPR, "api": closeConfigPR})
	// No turnip.yaml at all: every GetFile would answer not found.
	client := &fakePRClient{}

	posted := closeConfigClose(t, o, client)

	assert.ElementsMatch(t, []string{"owner/repo/web", "owner/repo/api"}, rec.snapshot())
	assert.Equal(t, []string{"Unlocked the following projects since this PR closed:\n- api\n- web\n"}, posted)
}

func TestClose_ListsProjectsInNameOrder(t *testing.T) {
	o, rec := closeConfigOrchestrator(t, map[string]int{"web": closeConfigPR, "api": closeConfigPR, "ops": 7})
	client := &fakePRClient{files: map[string][]byte{"turnip.yaml": []byte(validTurnipYAML)}}

	posted := closeConfigClose(t, o, client)

	assert.Equal(t, []string{"owner/repo/api", "owner/repo/web"}, rec.snapshot(), "another pull request's Lock is left alone")
	assert.Equal(t, []string{"Unlocked the following projects since this PR closed:\n- api\n- web\n"}, posted)
}
