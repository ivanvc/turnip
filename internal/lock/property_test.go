package lock

import (
	"context"
	"encoding/json"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"

	"pgregory.net/rapid"

	"github.com/turnip-sh/turnip/internal/plugin"
)

// identifierPattern approximates a Go-style identifier: a letter followed
// by up to 15 letters or digits.
const identifierPattern = "[a-zA-Z][a-zA-Z0-9]{0,15}"

func newPropertyManager(t *rapid.T) *RedisLockManager {
	return NewRedisLockManager(newPropertyClient(t), testRecords())
}

func newPropertyClient(t *rapid.T) *redis.Client {
	mr := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	return client
}

func genChangeSummary(t *rapid.T) plugin.ChangeSummary {
	return plugin.ChangeSummary{
		Add:     rapid.IntRange(0, 100).Draw(t, "add"),
		Change:  rapid.IntRange(0, 100).Draw(t, "change"),
		Destroy: rapid.IntRange(0, 100).Draw(t, "destroy"),
	}
}

// Feature: multi-iac-automation-platform, Property 9: Lock Acquisition Prevents Concurrent Operations
func TestProperty_LockAcquisitionPreventsConcurrentOperations(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		projectKey := rapid.StringMatching(identifierPattern).Draw(t, "projectKey")
		prA := rapid.IntRange(1, 100000).Draw(t, "prA")
		prB := rapid.IntRange(100001, 200000).Draw(t, "prB")

		ctx := context.Background()
		m := newPropertyManager(t)

		okA, err := acquireLock(ctx, m, projectKey, prA, "https://example.com/pr/a", "alice")
		require.NoError(t, err)
		require.True(t, okA)

		okB, err := acquireLock(ctx, m, projectKey, prB, "https://example.com/pr/b", "bob")
		require.NoError(t, err)
		require.False(t, okB, "PR A already holds the lock")
	})
}

// Feature: multi-iac-automation-platform, Property 10: Lock Release After Operation Completion
func TestProperty_LockReleaseAfterOperationCompletion(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		projectKey := rapid.StringMatching(identifierPattern).Draw(t, "projectKey")
		pr := rapid.IntRange(1, 100000).Draw(t, "pr")
		planData := rapid.SliceOf(rapid.Byte()).Draw(t, "planData")

		ctx := context.Background()
		m := newPropertyManager(t)

		ok, err := acquireLock(ctx, m, projectKey, pr, "https://example.com/pr", "alice")
		require.NoError(t, err)
		require.True(t, ok)
		require.NoError(t, storePlan(ctx, m, projectKey, pr, PlanRecord{Data: planData, Summary: plugin.ChangeSummary{Add: 1}}))
		require.NoError(t, releaseLock(ctx, m, projectKey, pr))

		status, err := m.GetLockStatus(ctx, projectKey)
		require.NoError(t, err)
		require.False(t, status.Locked)
	})
}

// Feature: multi-iac-automation-platform, Property 11: Plan-Apply Lock Consistency
func TestProperty_PlanApplyLockConsistency(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		projectKey := rapid.StringMatching(identifierPattern).Draw(t, "projectKey")
		pr := rapid.IntRange(1, 100000).Draw(t, "pr")
		planData := rapid.SliceOfN(rapid.Byte(), 16, 16).Draw(t, "planData")
		summary := genChangeSummary(t)

		ctx := context.Background()
		m := newPropertyManager(t)

		ok, err := acquireLock(ctx, m, projectKey, pr, "https://example.com/pr", "alice")
		require.NoError(t, err)
		require.True(t, ok)
		require.NoError(t, storePlan(ctx, m, projectKey, pr, PlanRecord{Data: planData, Summary: summary}))

		s, err := m.Snapshot(ctx, projectKey)
		require.NoError(t, err)
		require.NotNil(t, s)
		require.NotNil(t, s.Plan)
		require.Equal(t, pr, s.Status.PRNumber)
		require.Equal(t, planData, s.Plan.Data)
		require.Equal(t, summary, s.Plan.Summary)
	})
}

// Feature: multi-iac-automation-platform, Property 36: Lock Acquisition Across Instances
func TestProperty_LockAcquisitionAcrossInstances(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		projectKey := rapid.StringMatching(identifierPattern).Draw(t, "projectKey")
		base := rapid.IntRange(1, 100000).Draw(t, "base")

		client := newPropertyClient(t)
		const numGoroutines = 10

		var successes atomic.Int64
		var wg sync.WaitGroup
		wg.Add(numGoroutines)
		for i := range numGoroutines {
			pr := base + i
			go func(pr int) {
				defer wg.Done()
				// Each goroutine uses its own LockManager value sharing
				// one *redis.Client, per design.md, so the race is
				// exercised at the Redis level, not masked by
				// in-process serialization on a shared LockManager.
				m := NewRedisLockManager(client, testRecords())
				ok, err := acquireLock(context.Background(), m, projectKey, pr, "https://example.com/pr", "someone")
				if err == nil && ok {
					successes.Add(1)
				}
			}(pr)
		}
		wg.Wait()

		require.EqualValues(t, 1, successes.Load())
	})
}

// oneOpOp is an Operation the property admitted, as the model tracks it.
type oneOpOp struct {
	id    string
	pr    int
	ended bool // its own result, EndOperation, or the Lock's deletion
}

// Feature: fix-concurrent-operations, Property 1: one Operation per Project
func TestProperty_OneOperationPerProject(t *testing.T) {
	events := []Event{
		EventPlanApplicable, EventPlanApplicable, EventPlanNothingToApply,
		EventPlanFailed, EventPlanTimedOut, EventMutatingSucceeded,
		EventMutatingFailed, EventMutatingTimedOut,
	}
	const key = "owner/repo/web"

	rapid.Check(t, func(t *rapid.T) {
		ctx := context.Background()
		mr := miniredis.RunT(t)
		client := redis.NewClient(&redis.Options{Addr: mr.Addr(), MaxRetries: -1})
		t.Cleanup(func() { _ = client.Close() })
		m := NewRedisLockManager(client, testRecords())

		var ops []*oneOpOp
		byID := map[string]*oneOpOp{}
		recordGone := map[string]bool{}

		live := func() []*oneOpOp {
			var l []*oneOpOp
			for _, o := range ops {
				if !o.ended && !recordGone[o.id] {
					l = append(l, o)
				}
			}
			return l
		}
		admit := func(a Admission, pr int) {
			o := &oneOpOp{id: a.Running.ID, pr: pr}
			ops = append(ops, o)
			byID[o.id] = o
		}
		pr := func(label string) int { return rapid.IntRange(1, 2).Draw(t, label) }
		pick := func(label string) *oneOpOp {
			return ops[rapid.IntRange(0, len(ops)-1).Draw(t, label)]
		}
		raw := func() string {
			s, err := mr.Get(lockKey(key))
			if err != nil {
				return ""
			}
			return s
		}
		// named reports whether the stored Lock's running Operation is id,
		// and whether a reader would delete it for a pending release whose
		// Operation no longer has a record.
		inspect := func(r, id string) (named, reapable bool, holder int) {
			if r == "" {
				return false, false, 0
			}
			var d LockData
			require.NoError(t, json.Unmarshal([]byte(r), &d))
			named = d.Running != nil && d.Running.ID == id
			reapable = d.ReleasePending && (d.Running == nil || !mr.Exists(recordKey(d.Running.ID)))
			return named, reapable, d.PRNumber
		}

		check := func() {
			l := live()
			require.LessOrEqual(t, len(l), 1, "two live admitted Operations")

			st, err := m.GetLockStatus(ctx, key)
			require.NoError(t, err)
			if len(l) == 1 {
				require.True(t, st.Locked, "a live Operation without a Lock")
				require.NotNil(t, st.Running)
				require.Equal(t, l[0].id, st.Running.ID)
			} else if st.Running != nil {
				require.Fail(t, "the Lock names a live Operation the model does not believe live", st.Running.ID)
			}
		}

		// notNamed checks Apply or EndOperation for an Operation the Lock
		// does not name: nothing changes, and the error says why.
		notNamed := func(before string, id string, err error, hold int) {
			after := raw()
			_, reapable, _ := inspect(before, id)
			if before == "" {
				require.NoError(t, err)
				require.Empty(t, after)
				return
			}
			if reapable {
				return // a reader deleted the pending release, as designed
			}
			require.Equal(t, before, after, "the Lock moved for an Operation it does not name")
			if hold != byID[id].pr {
				require.ErrorIs(t, err, ErrLockedByOtherPR)
			} else {
				require.ErrorIs(t, err, ErrNotRunningOperation)
			}
		}

		t.Repeat(map[string]func(*rapid.T){
			"plan": func(t *rapid.T) {
				p := pr("planPR")
				a := admission("plan")
				before := len(live())
				res, err := m.AcquireForPlan(ctx, key, p, "alice", a)
				require.NoError(t, err)
				if res.Admitted {
					require.Zero(t, before, "admitted over a live Operation")
					admit(a, p)
				}
				check()
			},
			"mutating": func(t *rapid.T) {
				p := pr("mutPR")
				s, err := m.Snapshot(ctx, key)
				require.NoError(t, err)
				if s != nil {
					a := admission("apply")
					before := len(live())
					res, err := m.AdmitMutating(ctx, key, p, s, a)
					require.NoError(t, err)
					if res.Admitted {
						require.Zero(t, before, "admitted over a live Operation")
						admit(a, p)
					}
				}
				check()
			},
			"result": func(t *rapid.T) {
				if len(ops) == 0 {
					t.Skip("no Operation yet")
				}
				o := pick("resultOp")
				ev := rapid.SampledFrom(events).Draw(t, "event")
				var plan *PlanRecord
				if rapid.Bool().Draw(t, "withPlan") {
					plan = &PlanRecord{Data: []byte("plan"), Commit: testCommit, ImageDigest: "sha256:x"}
				}
				before := raw()
				named, _, hold := inspect(before, o.id)
				_, err := m.Apply(ctx, key, o.pr, o.id, ev, plan)
				if named && hold == o.pr {
					require.NoError(t, err)
					o.ended = true
				} else {
					notNamed(before, o.id, err, hold)
				}
				check()
			},
			"end": func(t *rapid.T) {
				if len(ops) == 0 {
					t.Skip("no Operation yet")
				}
				o := pick("endOp")
				before := raw()
				named, _, hold := inspect(before, o.id)
				_, err := m.EndOperation(ctx, key, o.pr, o.id)
				if named && hold == o.pr {
					require.NoError(t, err)
					o.ended = true
				} else {
					notNamed(before, o.id, err, hold)
				}
				check()
			},
			"unlock": func(t *rapid.T) {
				_, _, err := m.Unlock(ctx, key, pr("unlockPR"))
				if err != nil {
					require.ErrorIs(t, err, ErrLockedByOtherPR)
				}
				check()
			},
			"close": func(t *rapid.T) {
				_, _, err := m.ReleaseOnClose(ctx, key, pr("closePR"))
				if err != nil {
					require.ErrorIs(t, err, ErrLockedByOtherPR)
				}
				check()
			},
			"expire": func(t *rapid.T) {
				if len(ops) == 0 {
					t.Skip("no Operation yet")
				}
				o := pick("expireOp")
				mr.Del(recordKey(o.id))
				recordGone[o.id] = true
				check()
			},
		})
	})
}
