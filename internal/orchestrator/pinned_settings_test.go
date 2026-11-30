package orchestrator

import (
	"context"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/turnip-sh/turnip/internal/config"
	"github.com/turnip-sh/turnip/internal/github"
	"github.com/turnip-sh/turnip/internal/rpc"
)

// A mutating command's settings come from its plan's commit, not the
// head's: the override checks, the clone settings and the clone
// credential's scope (the configuration and runner-security deltas).

// modulesClient serves .gitmodules per commit and records every commit it
// was read at.
type modulesClient struct {
	*pinnedClient
	mu      sync.Mutex
	readAt  []string
	modules map[string][]byte
}

func (c *modulesClient) GetFile(ctx context.Context, owner, repo, path, ref string) ([]byte, error) {
	if path == ".gitmodules" {
		c.mu.Lock()
		c.readAt = append(c.readAt, ref)
		c.mu.Unlock()
		if b, ok := c.modules[ref]; ok {
			return b, nil
		}
		return nil, github.ErrFileNotFound
	}
	return c.pinnedClient.GetFile(ctx, owner, repo, path, ref)
}

// settingsConfig is a one-Project configuration with extra top-level
// settings.
func settingsConfig(extra string) []byte {
	return []byte(`schemaVersion: v1alpha3
` + extra + `projects:
  - name: helm-a
    directory: a
    uses: helmfile@v1.7.4
`)
}

func settingsTarget(t *testing.T, raw []byte, operation string) Target {
	t.Helper()
	cfg, err := config.Parse(raw, testCatalog())
	require.NoError(t, err)
	return Target{Project: cfg.Projects[0], Operation: operation, TriggeredBy: "alice", Clone: cfg.Clone}
}

func planSucceeded() rpc.OperationResult {
	return rpc.OperationResult{Success: true, Changes: rpc.ChangeSummary{Add: 1}}
}

// planSettingsAtA plans helm-a at commit A from raw and reports its result.
func planSettingsAtA(t *testing.T, o *Orchestrator, client github.GitHubClient, raw []byte) {
	t.Helper()
	ctx := context.Background()
	require.Nil(t, o.dispatchOnly(ctx, client, testRepo, prAt(pinnedCommitA), settingsTarget(t, raw, "diff")))
	id := awaitOperation(t, o, "helm-a", "diff")
	require.NoError(t, o.HandleResult(ctx, id, planSucceeded()))
}

func TestPinnedSettings_TheHeadsOverrideDoesNotRefuseAnApply(t *testing.T) {
	o, _, client, jobsClient := pinnedOrchestrator(t)
	o.runnerServiceAccount = "turnip-runner"
	atA := settingsConfig("")
	atB := settingsConfig("runner:\n  serviceAccount: deployer\n")
	client.configs[pinnedCommitA] = atA
	client.configs[pinnedCommitB] = atB
	client.baseHead = pinnedBaseM1
	planSettingsAtA(t, o, client, atA)

	refused := o.dispatchOnly(context.Background(), client, testRepo, prAt(pinnedCommitB), settingsTarget(t, atB, "apply"))
	require.Nil(t, refused, "the head's unpermitted serviceAccount does not run")
	assert.Equal(t, "turnip-runner", jobsClient.lastCreatedJob().Spec.Template.Spec.ServiceAccountName)
}

func TestPinnedSettings_ThePlansOverrideIsCheckedAtApply(t *testing.T) {
	o, _, client, jobsClient := pinnedOrchestrator(t)
	o.runnerServiceAccount = "turnip-runner"
	atA := settingsConfig("runner:\n  serviceAccount: deployer\n")
	atB := settingsConfig("")
	client.configs[pinnedCommitA] = atA
	client.configs[pinnedCommitB] = atB
	client.baseHead = pinnedBaseM1
	o.allowedOverrides = map[string]bool{overrideServiceAccount: true}
	planSettingsAtA(t, o, client, atA)
	jobs := jobsClient.createCount()
	o.allowedOverrides = map[string]bool{} // the operator withdraws the permission

	refused := o.dispatchOnly(context.Background(), client, testRepo, prAt(pinnedCommitB), settingsTarget(t, atB, "apply"))
	require.NotNil(t, refused)
	assert.Contains(t, refused.Output, `inherits runner.serviceAccount "deployer"`)
	assert.Equal(t, jobs, jobsClient.createCount(), "no Job for the refused apply")
}

func TestPinnedSettings_SubmodulesAndTheCredentialScopeComeFromThePlansCommit(t *testing.T) {
	o, _, pinned, jobsClient := pinnedOrchestrator(t)
	client := &modulesClient{pinnedClient: pinned, modules: map[string][]byte{
		pinnedCommitA: []byte("[submodule \"x\"]\n\tpath = x\n\turl = ../shared\n"),
	}}
	o.installationClient = func(int64) github.GitHubClient { return client }
	o.allowedOverrides = map[string]bool{overrideCloneSubmodules: true}
	atA := settingsConfig("clone:\n  submodules: top-level\n")
	atB := settingsConfig("clone:\n  submodules: none\n")
	pinned.configs[pinnedCommitA] = atA
	pinned.configs[pinnedCommitB] = atB
	pinned.baseHead = pinnedBaseM1
	planSettingsAtA(t, o, client, atA)
	client.mu.Lock()
	client.readAt = nil
	client.mu.Unlock()

	ctx := context.Background()
	require.Nil(t, o.dispatchOnly(ctx, client, testRepo, prAt(pinnedCommitB), settingsTarget(t, atB, "apply")))
	id := awaitOperation(t, o, "helm-a", "apply")
	rec, err := o.records.get(ctx, id)
	require.NoError(t, err)
	require.NotNil(t, rec)

	assert.Equal(t, []string{pinnedCommitA}, client.readAt, ".gitmodules is read at the plan's commit only")
	assert.Contains(t, rec.TokenRepositories, "shared")
	assert.Equal(t, "top-level", jobEnvValue(t, jobsClient.lastCreatedJob(), "TURNIP_CLONE_SUBMODULES"))
	assert.Equal(t, pinnedCommitB, rec.HeadSHA)
	assert.Equal(t, pinnedCommitA, rec.Commit)
	assert.Equal(t, pinnedBaseM1, rec.BaseCommit)
}
