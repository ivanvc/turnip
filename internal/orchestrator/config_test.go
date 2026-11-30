package orchestrator

import (
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func envMap(overrides map[string]string) func(string) string {
	defaults := map[string]string{
		"TURNIP_GITHUB_APP_ID":         "123",
		"TURNIP_GITHUB_PRIVATE_KEY":    "fake-pem",
		"TURNIP_GITHUB_WEBHOOK_SECRET": "secret",
		"TURNIP_REDIS_ADDR":            "localhost:6379",
		"TURNIP_RUNNER_NAMESPACE":      "turnip",
		"TURNIP_HTTP_ADDR":             ":8080",
		"TURNIP_GRPC_ADDR":             ":9090",
		"TURNIP_RUNNER_SERVER_ADDR":    "turnip-server:9090",
		"TURNIP_RUNNER_IMAGE":          "ghcr.io/turnip-sh/turnip/runner:v0.0.0-test",
	}
	for k, v := range overrides {
		if v == "" {
			delete(defaults, k)
		} else {
			defaults[k] = v
		}
	}
	return func(key string) string { return defaults[key] }
}

func TestConfigFromEnv_FullyPopulated(t *testing.T) {
	cfg, err := ConfigFromEnv(envMap(nil), NewPluginRegistry())
	require.NoError(t, err)
	assert.EqualValues(t, 123, cfg.GitHubAppID)
	assert.Equal(t, []byte("fake-pem"), cfg.GitHubPrivateKey)
	assert.Equal(t, "secret", cfg.GitHubWebhookSecret)
	assert.Equal(t, "localhost:6379", cfg.RedisAddr)
	assert.Equal(t, "turnip", cfg.RunnerNamespace)
	assert.Equal(t, ":8080", cfg.HTTPAddr)
	assert.Equal(t, ":9090", cfg.GRPCAddr)
	assert.Equal(t, "turnip-server:9090", cfg.RunnerServerAddr)
	assert.False(t, cfg.MinimizeOutdatedPlanComments)
	assert.Equal(t, "ghcr.io/turnip-sh/turnip/runner:v0.0.0-test", cfg.RunnerImage)
}

func TestConfigFromEnv_MinimizeFlagDefaultsFalse(t *testing.T) {
	cfg, err := ConfigFromEnv(envMap(nil), NewPluginRegistry())
	require.NoError(t, err)
	assert.False(t, cfg.MinimizeOutdatedPlanComments)
}

func TestConfigFromEnv_MinimizeFlagParsesTrue(t *testing.T) {
	cfg, err := ConfigFromEnv(envMap(map[string]string{"TURNIP_MINIMIZE_OUTDATED_PLAN_COMMENTS": "true"}), NewPluginRegistry())
	require.NoError(t, err)
	assert.True(t, cfg.MinimizeOutdatedPlanComments)
}

func TestConfigFromEnv_MinimizeFlagInvalidValue(t *testing.T) {
	_, err := ConfigFromEnv(envMap(map[string]string{"TURNIP_MINIMIZE_OUTDATED_PLAN_COMMENTS": "not-a-bool"}), NewPluginRegistry())
	assert.Error(t, err)
}

func TestConfigFromEnv_RunnerImageRoundTrip(t *testing.T) {
	cfg, err := ConfigFromEnv(envMap(map[string]string{"TURNIP_RUNNER_IMAGE": "ghcr.io/turnip-sh/turnip/runner:v1.2.3"}), NewPluginRegistry())
	require.NoError(t, err)
	assert.Equal(t, "ghcr.io/turnip-sh/turnip/runner:v1.2.3", cfg.RunnerImage)
}

func TestConfigFromEnv_LogLevelRoundTrip(t *testing.T) {
	for _, tc := range []struct {
		name string
		raw  string
		want slog.Level
	}{
		{"debug", "debug", slog.LevelDebug},
		{"mixed case", "WARN", slog.LevelWarn},
		{"error", "error", slog.LevelError},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := ConfigFromEnv(envMap(map[string]string{"TURNIP_LOG_LEVEL": tc.raw}), NewPluginRegistry())
			require.NoError(t, err)
			assert.Equal(t, tc.want, cfg.LogLevel)
		})
	}
}

// Unset must keep behaving exactly as turnip did before the setting
// moved here: logging.ParseLevel's own default for an empty value.
func TestConfigFromEnv_LogLevelDefaultsToInfo(t *testing.T) {
	cfg, err := ConfigFromEnv(envMap(nil), NewPluginRegistry())
	require.NoError(t, err)
	assert.Equal(t, slog.LevelInfo, cfg.LogLevel)
}

func TestConfigFromEnv_RunnerServiceAccountRoundTrip(t *testing.T) {
	cfg, err := ConfigFromEnv(envMap(map[string]string{"TURNIP_RUNNER_SERVICE_ACCOUNT": "turnip-runner"}), NewPluginRegistry())
	require.NoError(t, err)
	assert.Equal(t, "turnip-runner", cfg.RunnerServiceAccount)
}

func TestConfigFromEnv_RunnerServiceAccountOptional(t *testing.T) {
	cfg, err := ConfigFromEnv(envMap(nil), NewPluginRegistry())
	require.NoError(t, err)
	assert.Empty(t, cfg.RunnerServiceAccount, "unset must not be a missing-variable error")
}

// Unset must keep behaving exactly as turnip did before the setting
// existed: a repository could never choose its own ServiceAccount.
func TestConfigFromEnv_AllowedOverridesDefaultsToNothing(t *testing.T) {
	cfg, err := ConfigFromEnv(envMap(nil), NewPluginRegistry())
	require.NoError(t, err)
	assert.Empty(t, cfg.AllowedOverrides)
}

func TestConfigFromEnv_AllowedOverridesParsesList(t *testing.T) {
	cfg, err := ConfigFromEnv(envMap(map[string]string{
		"TURNIP_ALLOWED_OVERRIDES": " runner.serviceAccount ",
	}), NewPluginRegistry())
	require.NoError(t, err)
	assert.True(t, cfg.AllowedOverrides[overrideServiceAccount], "surrounding whitespace is trimmed")
}

// An unrecognized path would gate nothing while looking like it gated
// something — the operator-side version of the silently-ignored key this
// schema version removes from turnip.yaml.
func TestConfigFromEnv_AllowedOverridesUnknownPathIsAnError(t *testing.T) {
	_, err := ConfigFromEnv(envMap(map[string]string{
		"TURNIP_ALLOWED_OVERRIDES": "runner.serviceaccount",
	}), NewPluginRegistry())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "runner.serviceaccount", "the error names what was written")
	assert.Contains(t, err.Error(), overrideServiceAccount, "and what was probably meant")
}

func TestConfigFromEnv_MutationRequirements(t *testing.T) {
	for _, tc := range []struct {
		name string
		raw  string
		want []string
	}{
		{"unset requires nothing", "", nil},
		{"blank fields require nothing", " , ,", nil},
		{"approved", MutationRequirementApproved, []string{MutationRequirementApproved}},
		{"mergeable", MutationRequirementMergeable, []string{MutationRequirementMergeable}},
		{"both", "approved,mergeable", []string{MutationRequirementApproved, MutationRequirementMergeable}},
		{"whitespace trimmed", "  mergeable , approved  ", []string{MutationRequirementMergeable, MutationRequirementApproved}},
		{"duplicates collapsed", "approved, approved,mergeable,approved", []string{MutationRequirementApproved, MutationRequirementMergeable}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := ConfigFromEnv(envMap(map[string]string{"TURNIP_MUTATION_REQUIREMENTS": tc.raw}), NewPluginRegistry())
			require.NoError(t, err)
			assert.Equal(t, tc.want, cfg.MutationRequirements)
		})
	}
}

// An unrecognized name would require nothing while looking like it
// required something, so the Server refuses to start.
func TestConfigFromEnv_MutationRequirementsUnknownNameIsAnError(t *testing.T) {
	_, err := ConfigFromEnv(envMap(map[string]string{
		"TURNIP_MUTATION_REQUIREMENTS": "approved, undiverged",
	}), NewPluginRegistry())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "TURNIP_MUTATION_REQUIREMENTS")
	assert.Contains(t, err.Error(), `"undiverged"`, "the error names what was written")
	assert.Contains(t, err.Error(), "approved, mergeable", "and lists the recognized names")
}

// The Requirement_Set is operator-side only: a repository must never be
// permitted to set it through TURNIP_ALLOWED_OVERRIDES.
func TestConfigFromEnv_MutationRequirementsIsNotAnOverridePath(t *testing.T) {
	assert.Equal(t, []string{overrideCloneSubmodules, overrideServiceAccount}, knownOverridePaths)
	_, err := ConfigFromEnv(envMap(map[string]string{
		"TURNIP_ALLOWED_OVERRIDES": "mutationRequirements",
	}), NewPluginRegistry())
	require.Error(t, err)
}

func TestConfigFromEnv_MissingRunnerImage(t *testing.T) {
	_, err := ConfigFromEnv(envMap(map[string]string{"TURNIP_RUNNER_IMAGE": ""}), NewPluginRegistry())
	require.Error(t, err)
	var missing *MissingEnvVarsError
	require.ErrorAs(t, err, &missing)
	assert.Contains(t, missing.Names, "TURNIP_RUNNER_IMAGE")
}

func TestConfigFromEnv_MissingVariablesNamedTogether(t *testing.T) {
	_, err := ConfigFromEnv(envMap(map[string]string{
		"TURNIP_REDIS_ADDR":         "",
		"TURNIP_RUNNER_SERVER_ADDR": "",
	}), NewPluginRegistry())
	require.Error(t, err)
	var missing *MissingEnvVarsError
	require.ErrorAs(t, err, &missing)
	assert.Contains(t, missing.Names, "TURNIP_REDIS_ADDR")
	assert.Contains(t, missing.Names, "TURNIP_RUNNER_SERVER_ADDR")
}

func TestConfigFromEnv_BindAddressesDefault(t *testing.T) {
	cfg, err := ConfigFromEnv(envMap(map[string]string{
		"TURNIP_HTTP_ADDR": "",
		"TURNIP_GRPC_ADDR": "",
	}), NewPluginRegistry())
	require.NoError(t, err)
	assert.Equal(t, ":8080", cfg.HTTPAddr)
	assert.Equal(t, ":9090", cfg.GRPCAddr)
}

func TestConfigFromEnv_BindAddressesNotRequired(t *testing.T) {
	_, err := ConfigFromEnv(envMap(map[string]string{
		"TURNIP_HTTP_ADDR":  "",
		"TURNIP_GRPC_ADDR":  "",
		"TURNIP_REDIS_ADDR": "",
	}), NewPluginRegistry())
	var missing *MissingEnvVarsError
	require.ErrorAs(t, err, &missing)
	assert.Equal(t, []string{"TURNIP_REDIS_ADDR"}, missing.Names)
}

func TestConfigFromEnv_BindAddressesOverride(t *testing.T) {
	cfg, err := ConfigFromEnv(envMap(map[string]string{
		"TURNIP_HTTP_ADDR": ":1",
		"TURNIP_GRPC_ADDR": ":2",
	}), NewPluginRegistry())
	require.NoError(t, err)
	assert.Equal(t, ":1", cfg.HTTPAddr)
	assert.Equal(t, ":2", cfg.GRPCAddr)
}

func TestConfigFromEnv_MissingAppID(t *testing.T) {
	_, err := ConfigFromEnv(envMap(map[string]string{"TURNIP_GITHUB_APP_ID": ""}), NewPluginRegistry())
	require.Error(t, err)
	var missing *MissingEnvVarsError
	require.ErrorAs(t, err, &missing)
	assert.Contains(t, missing.Names, "TURNIP_GITHUB_APP_ID")
}

func TestConfigFromEnv_InvalidAppID(t *testing.T) {
	_, err := ConfigFromEnv(envMap(map[string]string{"TURNIP_GITHUB_APP_ID": "not-a-number"}), NewPluginRegistry())
	assert.Error(t, err)
}

func TestConfigFromEnv_PrivateKeyFromPath(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "key.pem")
	require.NoError(t, os.WriteFile(path, []byte("pem-from-file"), 0o600))

	cfg, err := ConfigFromEnv(envMap(map[string]string{
		"TURNIP_GITHUB_PRIVATE_KEY":      "",
		"TURNIP_GITHUB_PRIVATE_KEY_PATH": path,
	}), NewPluginRegistry())
	require.NoError(t, err)
	assert.Equal(t, []byte("pem-from-file"), cfg.GitHubPrivateKey)
}

func TestConfigFromEnv_MissingPrivateKey(t *testing.T) {
	_, err := ConfigFromEnv(envMap(map[string]string{"TURNIP_GITHUB_PRIVATE_KEY": ""}), NewPluginRegistry())
	require.Error(t, err)
	var missing *MissingEnvVarsError
	require.ErrorAs(t, err, &missing)
}

func TestConfigFromEnv_MaxCommentsPerProject(t *testing.T) {
	cfg, err := ConfigFromEnv(envMap(nil), NewPluginRegistry())
	require.NoError(t, err)
	assert.Equal(t, 5, cfg.MaxCommentsPerProject, "unset")

	cfg, err = ConfigFromEnv(envMap(map[string]string{"TURNIP_MAX_COMMENTS_PER_PROJECT": "8"}), NewPluginRegistry())
	require.NoError(t, err)
	assert.Equal(t, 8, cfg.MaxCommentsPerProject)

	for _, bad := range []string{"0", "x", "-2"} {
		_, err = ConfigFromEnv(envMap(map[string]string{"TURNIP_MAX_COMMENTS_PER_PROJECT": bad}), NewPluginRegistry())
		require.Error(t, err, bad)
		assert.Contains(t, err.Error(), "TURNIP_MAX_COMMENTS_PER_PROJECT")
		assert.Contains(t, err.Error(), `"`+bad+`"`)
	}
}

func TestConfigFromEnv_RunnerNamespaceUnsetStaysEmpty(t *testing.T) {
	cfg, err := ConfigFromEnv(envMap(map[string]string{"TURNIP_RUNNER_NAMESPACE": ""}), NewPluginRegistry())
	require.NoError(t, err)
	assert.Empty(t, cfg.RunnerNamespace)
}

func TestConfigFromEnv_LegacyK8sNamespaceIgnored(t *testing.T) {
	cfg, err := ConfigFromEnv(envMap(map[string]string{
		"TURNIP_RUNNER_NAMESPACE": "",
		"TURNIP_K8S_NAMESPACE":    "legacy",
	}), NewPluginRegistry())
	require.NoError(t, err)
	assert.Empty(t, cfg.RunnerNamespace)
}

func TestConfigFromEnv_RunnerTimeoutDefaults(t *testing.T) {
	cfg, err := ConfigFromEnv(envMap(nil), NewPluginRegistry())
	require.NoError(t, err)
	assert.Equal(t, 30*time.Minute, cfg.RunnerIdleTimeout)
	assert.Equal(t, 4*time.Hour, cfg.RunnerDeadline)
}

func TestConfigFromEnv_RunnerTimeoutsParse(t *testing.T) {
	cfg, err := ConfigFromEnv(envMap(map[string]string{
		"TURNIP_RUNNER_IDLE_TIMEOUT": "10m",
		"TURNIP_RUNNER_DEADLINE":     "90m",
	}), NewPluginRegistry())
	require.NoError(t, err)
	assert.Equal(t, 10*time.Minute, cfg.RunnerIdleTimeout)
	assert.Equal(t, 90*time.Minute, cfg.RunnerDeadline)
}

func TestConfigFromEnv_RunnerDeadlineNotLongerThanIdleTimeout(t *testing.T) {
	for _, deadline := range []string{"1h", "2h"} {
		_, err := ConfigFromEnv(envMap(map[string]string{
			"TURNIP_RUNNER_IDLE_TIMEOUT": "2h",
			"TURNIP_RUNNER_DEADLINE":     deadline,
		}), NewPluginRegistry())
		require.Error(t, err)
		assert.Contains(t, err.Error(), "TURNIP_RUNNER_DEADLINE")
		assert.Contains(t, err.Error(), "TURNIP_RUNNER_IDLE_TIMEOUT")
	}
}

func TestConfigFromEnv_RunnerTimeoutMalformed(t *testing.T) {
	for _, name := range []string{"TURNIP_RUNNER_IDLE_TIMEOUT", "TURNIP_RUNNER_DEADLINE"} {
		for _, raw := range []string{"four hours", "0s", "-5m", "30"} {
			_, err := ConfigFromEnv(envMap(map[string]string{name: raw}), NewPluginRegistry())
			require.Error(t, err, "%s=%s", name, raw)
			assert.Contains(t, err.Error(), name)
		}
	}
}
