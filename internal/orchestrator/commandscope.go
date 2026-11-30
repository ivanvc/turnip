package orchestrator

import (
	"context"
	"fmt"
	"sync"

	"github.com/turnip-sh/turnip/internal/config"
	"github.com/turnip-sh/turnip/internal/github"
)

// commandScope is what the Projects of one command share while they are
// dispatched, each from its own goroutine: the base branch's tip its plans
// merge, and the configuration at each older plan commit its mutating
// Operations run at. Each is read from GitHub at most once per command,
// and only when a Project needs it, so a command with no plans never reads
// the base branch and a mutating command whose plans ran at the head reads
// no configuration.
type commandScope struct {
	baseOnce sync.Once
	base     string
	baseErr  error

	mu      sync.Mutex
	configs map[string]*commitConfig
}

// commitConfig is the configuration at one commit, read once.
type commitConfig struct {
	once sync.Once
	cfg  *config.Config
	err  error
}

func newCommandScope() *commandScope {
	return &commandScope{configs: make(map[string]*commitConfig)}
}

// baseCommit is the commit branch points at, read the first time a plan
// of the command asks. No branch reads as no base commit, which the clone
// takes as "check out the pull request's commit alone".
func (s *commandScope) baseCommit(ctx context.Context, client github.GitHubClient, repo github.Repository, branch string) (string, error) {
	s.baseOnce.Do(func() {
		if branch == "" {
			return
		}
		s.base, s.baseErr = client.GetBranchHead(ctx, repo.Owner, repo.Name, branch)
	})
	return s.base, s.baseErr
}

// configAt is the configuration at commit, fetched and parsed the first
// time a Project of the command asks for it. A failure is kept as well:
// every Project of the command that ran its plan at that commit is refused
// with the same error, rather than each asking GitHub again.
func (s *commandScope) configAt(ctx context.Context, client github.GitHubClient, repo github.Repository, commit string, catalog config.Catalog) (*config.Config, error) {
	s.mu.Lock()
	c, ok := s.configs[commit]
	if !ok {
		c = &commitConfig{}
		s.configs[commit] = c
	}
	s.mu.Unlock()
	c.once.Do(func() {
		c.cfg, c.err = fetchConfig(ctx, client, repo.Owner, repo.Name, commit, catalog)
	})
	return c.cfg, c.err
}

// projectAt is the Project named name, and the repository's clone
// settings, as the configuration at commit declares them.
func (s *commandScope) projectAt(ctx context.Context, client github.GitHubClient, repo github.Repository, commit, name string, catalog config.Catalog) (config.Project, config.CloneSpec, error) {
	cfg, err := s.configAt(ctx, client, repo, commit, catalog)
	if err != nil {
		return config.Project{}, config.CloneSpec{}, err
	}
	for _, p := range cfg.Projects {
		if p.Name == name {
			return p, cfg.Clone, nil
		}
	}
	return config.Project{}, config.CloneSpec{}, fmt.Errorf("project %q is not declared there", name)
}

// shortCommit is a commit as the pull request shows it: its first seven
// characters.
func shortCommit(sha string) string {
	if len(sha) > 7 {
		return sha[:7]
	}
	return sha
}
