package runner

import (
	"encoding/base64"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func fullEnv() map[string]string {
	return map[string]string{
		"TURNIP_SERVER_ADDR":  "server:9443",
		"TURNIP_OPERATION_ID": "op-1",
		"TURNIP_PROJECT_NAME": "web",
		"TURNIP_PROJECT_DIR":  "infra/web",
		"TURNIP_TOOL":         "helmfile",
		"TURNIP_OPERATION":    "diff",
		"TURNIP_REPO_URL":     "https://github.com/acme/repo.git",
		"TURNIP_COMMIT_SHA":   "abc123",
		"TURNIP_BASE_SHA":     "def456",
		"TURNIP_TOKEN_FILE":   "/turnip/run/secrets/token",
		"TURNIP_TOOLS_DIR":    "/tools",
		"TURNIP_TOOL_CONFIG":  `{"environment":"staging"}`,
		"TURNIP_EXTRA_ARGS":   `["--quiet"]`,
		"TURNIP_PLAN_DATA":    base64.StdEncoding.EncodeToString([]byte("plan-bytes")),
	}
}

func lookup(env map[string]string) func(string) string {
	return func(name string) string { return env[name] }
}

func TestConfigFromEnv_FullyPopulated(t *testing.T) {
	cfg, err := ConfigFromEnv(lookup(fullEnv()))
	require.NoError(t, err)

	assert.Equal(t, "server:9443", cfg.ServerAddr)
	assert.Equal(t, "op-1", cfg.OperationID)
	assert.Equal(t, "web", cfg.ProjectName)
	assert.Equal(t, "infra/web", cfg.ProjectDir)
	assert.Equal(t, "helmfile", cfg.Tool)
	assert.Equal(t, "diff", cfg.Operation)
	assert.Equal(t, "https://github.com/acme/repo.git", cfg.RepoURL)
	assert.Equal(t, "abc123", cfg.CommitSHA)
	assert.Equal(t, "def456", cfg.BaseCommit)
	assert.Equal(t, "/turnip/run/secrets/token", cfg.TokenFile)
	assert.Equal(t, "/tools", cfg.ToolsDir)
	assert.Equal(t, map[string]string{"environment": "staging"}, cfg.ToolConfig)
	assert.Equal(t, []string{"--quiet"}, cfg.ExtraArgs)
	assert.Equal(t, []byte("plan-bytes"), cfg.PlanData)
}

func TestConfigFromEnv_OptionalFieldsDefaultEmpty(t *testing.T) {
	env := fullEnv()
	delete(env, "TURNIP_TOOL_CONFIG")
	delete(env, "TURNIP_EXTRA_ARGS")
	delete(env, "TURNIP_PLAN_DATA")

	cfg, err := ConfigFromEnv(lookup(env))
	require.NoError(t, err)
	assert.Nil(t, cfg.ToolConfig)
	assert.Nil(t, cfg.ExtraArgs)
	assert.Nil(t, cfg.PlanData)
}

func TestConfigFromEnv_MissingVariablesNamedTogether(t *testing.T) {
	env := fullEnv()
	delete(env, "TURNIP_SERVER_ADDR")
	delete(env, "TURNIP_OPERATION_ID")

	_, err := ConfigFromEnv(lookup(env))
	require.Error(t, err)
	var missing *MissingEnvVarsError
	require.ErrorAs(t, err, &missing)
	assert.ElementsMatch(t, []string{"TURNIP_SERVER_ADDR", "TURNIP_OPERATION_ID"}, missing.Names)
}

// An empty base commit means the pull request names no base branch, and
// the clone checks out the commit alone (the checkout capability).
func TestConfigFromEnv_BaseCommitIsOptional(t *testing.T) {
	for name, set := range map[string]func(env map[string]string){
		"missing": func(env map[string]string) { delete(env, "TURNIP_BASE_SHA") },
		"empty":   func(env map[string]string) { env["TURNIP_BASE_SHA"] = "" },
	} {
		t.Run(name, func(t *testing.T) {
			env := fullEnv()
			set(env)

			cfg, err := ConfigFromEnv(lookup(env))
			require.NoError(t, err)
			assert.Empty(t, cfg.BaseCommit)
		})
	}
}

func TestConfigFromEnv_BaseRefIsNoLongerRead(t *testing.T) {
	env := fullEnv()
	delete(env, "TURNIP_BASE_SHA")
	env["TURNIP_BASE_REF"] = "main"

	cfg, err := ConfigFromEnv(lookup(env))
	require.NoError(t, err)
	assert.Empty(t, cfg.BaseCommit, "the branch name is not taken as a base commit")
}

// The environment BuildJob actually sets on the container that runs the
// tool: no GitHub token (it goes to the clone initContainer alone) and, under
// the run-in-image strategy, no tools directory either. Requiring either
// would make the Runner refuse to start in every Job turnip builds — a
// failure no other test here can see, because they all start from an
// environment carrying every variable at once.
func TestConfigFromEnv_ToolContainerEnvironmentIsAccepted(t *testing.T) {
	env := fullEnv()
	delete(env, "TURNIP_TOOLS_DIR")

	cfg, err := ConfigFromEnv(lookup(env))
	require.NoError(t, err)
	assert.Empty(t, cfg.ToolsDir, "run-in-image leaves the tool on the vendor image's own PATH")
}

// The credential is required on every container that reaches the Server
// — unlike the GitHub token above, which only the clone carries. A Runner
// started without it would present nothing and be refused; saying which
// variable is absent beats discovering it as a rejected stream.
func TestConfigFromEnv_CredentialVariableIsRequired(t *testing.T) {
	env := fullEnv()
	delete(env, "TURNIP_TOKEN_FILE")

	_, err := ConfigFromEnv(lookup(env))
	require.Error(t, err)
	var missing *MissingEnvVarsError
	require.ErrorAs(t, err, &missing)
	assert.Equal(t, []string{"TURNIP_TOKEN_FILE"}, missing.Names)
}

func TestConfigFromEnv_InvalidToolConfigJSON(t *testing.T) {
	env := fullEnv()
	env["TURNIP_TOOL_CONFIG"] = "{not json"

	_, err := ConfigFromEnv(lookup(env))
	require.Error(t, err)
}

func TestConfigFromEnv_InvalidPlanDataBase64(t *testing.T) {
	env := fullEnv()
	env["TURNIP_PLAN_DATA"] = "not-base64!!"

	_, err := ConfigFromEnv(lookup(env))
	require.Error(t, err)
}

func TestConfigFromEnv_IdleTimeoutDefaultsToThirtyMinutes(t *testing.T) {
	for _, value := range []string{"", "unset"} {
		env := fullEnv()
		if value != "unset" {
			env["TURNIP_IDLE_TIMEOUT"] = value
		}

		cfg, err := ConfigFromEnv(lookup(env))
		require.NoError(t, err)
		assert.Equal(t, 30*time.Minute, cfg.IdleTimeout, "TURNIP_IDLE_TIMEOUT %q", value)
	}
}

func TestConfigFromEnv_IdleTimeoutParsed(t *testing.T) {
	env := fullEnv()
	env["TURNIP_IDLE_TIMEOUT"] = "45m0s"

	cfg, err := ConfigFromEnv(lookup(env))
	require.NoError(t, err)
	assert.Equal(t, 45*time.Minute, cfg.IdleTimeout)
}

func TestConfigFromEnv_MalformedIdleTimeoutFails(t *testing.T) {
	for _, value := range []string{"soon", "30", "0s", "-5m"} {
		env := fullEnv()
		env["TURNIP_IDLE_TIMEOUT"] = value

		_, err := ConfigFromEnv(lookup(env))
		require.Error(t, err, value)
		assert.Contains(t, err.Error(), "TURNIP_IDLE_TIMEOUT", value)
	}
}
