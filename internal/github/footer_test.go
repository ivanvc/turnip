package github

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

const replay = "Applying replays the scope each plan recorded, which may be narrower than the whole project."
const cmds = "`/turnip apply` or `/turnip unlock`"

func TestBuildFooter(t *testing.T) {
	rel := func(n string) ProjectResult { return ProjectResult{ProjectName: n, LockReleased: true} }
	held := func(n string) HeldLock { return HeldLock{Project: n} }
	open := func(h ...HeldLock) PullRequestLocks { return PullRequestLocks{Known: true, Held: h} }
	closed := func(h ...HeldLock) PullRequestLocks { return PullRequestLocks{Known: true, Closed: true, Held: h} }

	tests := []struct {
		name    string
		results []ProjectResult
		pr      PullRequestLocks
		want    string
	}{
		{"nothing", nil, open(), ""},
		{"released last", []ProjectResult{rel("web")}, open(),
			"This pull request released its lock on `web` and holds no other locks."},
		{"released several", []ProjectResult{rel("web"), rel("api")}, open(),
			"This pull request released its locks on `api`, `web` and holds no other locks."},
		{"held one", nil, open(held("api")),
			"This pull request holds a lock on `api` until applied or released.\n" + cmds},
		{"held several sorted", nil, open(held("web"), held("api")),
			"This pull request holds locks on `api`, `web` until applied or released.\n" + cmds},
		{"released and held", []ProjectResult{rel("web")}, open(held("api")),
			"This pull request released its lock on `web`. It still holds a lock on `api` until applied or released.\n" + cmds},
		{"scoped", nil, open(HeldLock{Project: "web", Scoped: true}),
			"This pull request holds a lock on `web` until applied or released.\n" + replay + "\n" + cmds},
		{"unknown released", []ProjectResult{rel("web")}, PullRequestLocks{},
			"This pull request released its lock on `web`."},
		{"unknown held scoped", []ProjectResult{{ProjectName: "web", Locked: true, ScopeArgs: []string{"-l", "a"}}}, PullRequestLocks{},
			"This pull request holds a lock on `web` until applied or released.\n" + replay + "\n" + cmds},
		{"closed none", nil, closed(), "This pull request is closed and holds no locks."},
		{"closed pending one", nil, closed(HeldLock{Project: "api", ReleasedAfter: "apply"}),
			"This pull request is closed. Its lock on `api` is released once its running apply finishes."},
		{"closed pending several", nil, closed(HeldLock{Project: "db", ReleasedAfter: "apply"}, HeldLock{Project: "api", ReleasedAfter: "diff"}),
			"This pull request is closed. Its locks on `api`, `db` are released once their running operations finish."},
		{"closed kept one", nil, closed(HeldLock{Project: "web", Scoped: true}),
			"This pull request is closed. It still holds a lock on `web`. Reopen and close the pull request to release it."},
		{"closed kept several", nil, closed(held("web"), held("db")),
			"This pull request is closed. It still holds locks on `db`, `web`. Reopen and close the pull request to release them."},
		{"closed both", nil, closed(HeldLock{Project: "api", ReleasedAfter: "apply"}, held("web")),
			"This pull request is closed. Its lock on `api` is released once its running apply finishes. It still holds a lock on `web`. Reopen and close the pull request to release it."},
		{"closed unknown none", nil, PullRequestLocks{Closed: true}, "This pull request is closed."},
		{"closed unknown own held", []ProjectResult{{ProjectName: "web", Locked: true}}, PullRequestLocks{Closed: true},
			"This pull request is closed. It still holds a lock on `web`. Reopen and close the pull request to release it."},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, buildFooter(tc.results, tc.pr))
		})
	}
}

func TestBuildConsolidatedComment_ClosedOffersNoCommand(t *testing.T) {
	r := ProjectResult{ProjectName: "web", Operation: "diff", Success: true, Locked: true,
		PlanOperation: "diff", ApplyOperation: "apply"}
	bodies := BuildConsolidatedComment([]ProjectResult{r}, PullRequestLocks{Closed: true, Known: true}, testMaxParts)
	assert.NotContains(t, bodies[0], "/turnip")
	assert.Contains(t, bodies[0], "This pull request is closed and holds no locks.")

	bodies = BuildConsolidatedComment([]ProjectResult{r}, PullRequestLocks{}, testMaxParts)
	assert.Contains(t, bodies[0], "Re-plan it")
}
