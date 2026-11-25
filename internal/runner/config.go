package runner

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// DefaultIdleTimeout is the idle timeout when TURNIP_IDLE_TIMEOUT is unset
// or empty: a Runner run outside a turnip-built Job, or one built by a
// Server that does not send it.
const DefaultIdleTimeout = 30 * time.Minute

// Config carries everything the Runner needs to execute one Operation,
// read from the environment variables internal/jobs.BuildJob sets on the
// Runner container.
type Config struct {
	ServerAddr  string
	OperationID string
	ProjectName string
	ProjectDir  string
	Tool        string
	ToolVersion string
	Operation   string
	RepoURL     string
	CommitSHA   string
	BaseCommit  string
	ToolConfig  map[string]string
	ExtraArgs   []string
	PlanData    []byte

	// ToolsDir is where internal/jobs.BuildJob's initContainer copied the
	// tool binary; Run prepends it to the Runner's own PATH at startup
	// (see run.go) rather than the Job spec trying to override PATH
	// directly, which can't compose with the image's own PATH.
	ToolsDir string

	// WorkspaceDir is the directory the repository is cloned into — a
	// volume mount point owned by the Pod, so it is used as-is and never
	// removed. Unlike ToolsDir it is optional: an empty value means
	// "create a temporary directory and remove it afterwards", which is
	// what the Runner's own tests exercise and what any caller outside a
	// turnip-built Job gets.
	WorkspaceDir string

	// TokenFile is where internal/jobs.BuildJob projected this
	// container's Runner identity: the clone identity
	// (jobs.CloneAudience) in the clone init container, the report
	// identity (jobs.ReportAudience) in the runner container. Both are
	// mounted at the same path, so the Runner reads one file whichever
	// container it runs in. The reporter reads it on every stream it opens
	// rather than once at startup, because kubelet rotates a projected
	// Runner identity in place and a reconnect after rotation must present
	// the current one.
	TokenFile string

	// CloneSubmodules is the Submodule_Mode this Operation's clone uses:
	// one of config.Submodules{None,TopLevel,Recursive}. It is set on the
	// clone initContainer and deliberately absent from the container that
	// runs the tool, so it is optional here and read only in clone mode. An empty value means top-level rather than
	// "off", so a Job built by an older Server still initializes
	// submodules instead of silently producing an empty directory.
	CloneSubmodules string

	// IdleTimeout stops the tool once it has written nothing for this
	// long (see plugin.ExecuteOptions.IdleTimeout). It is read from
	// TURNIP_IDLE_TIMEOUT, set on the container that runs the tool only;
	// unset or empty means DefaultIdleTimeout.
	IdleTimeout time.Duration
}

// MissingEnvVarsError names every required environment variable that was
// unset, accumulated in one error rather than reported one at a time
// (mirroring internal/config's accumulate-everything validation
// convention).
type MissingEnvVarsError struct {
	Names []string
}

func (e *MissingEnvVarsError) Error() string {
	return fmt.Sprintf("runner: missing required environment variable(s): %s", strings.Join(e.Names, ", "))
}

// ConfigFromEnv builds a Config from env, an injectable lookup function
// (mirroring internal/plugin's commandRunner testability-seam convention)
// rather than calling os.Getenv directly, so it's testable without
// mutating process-wide environment variables.
func ConfigFromEnv(env func(string) string) (Config, error) {
	cfg := Config{}
	required := []struct {
		name string
		dst  *string
	}{
		{"TURNIP_SERVER_ADDR", &cfg.ServerAddr},
		{"TURNIP_OPERATION_ID", &cfg.OperationID},
		{"TURNIP_PROJECT_NAME", &cfg.ProjectName},
		{"TURNIP_PROJECT_DIR", &cfg.ProjectDir},
		{"TURNIP_TOOL", &cfg.Tool},
		{"TURNIP_OPERATION", &cfg.Operation},
		{"TURNIP_REPO_URL", &cfg.RepoURL},
		{"TURNIP_COMMIT_SHA", &cfg.CommitSHA},
		// Required on every container that reaches the Server: without it
		// the Runner presents nothing and the Server refuses the stream.
		// Failing here says which variable is absent; failing later says
		// only that the stream was rejected.
		{"TURNIP_TOKEN_FILE", &cfg.TokenFile},
	}

	var missing []string
	for _, req := range required {
		value := env(req.name)
		if value == "" {
			missing = append(missing, req.name)
			continue
		}
		*req.dst = value
	}
	if len(missing) > 0 {
		return Config{}, &MissingEnvVarsError{Names: missing}
	}

	// The values below are optional because each is set on some
	// containers and deliberately absent from others — requiring them
	// would make the Runner refuse to start in exactly the Jobs turnip
	// builds.

	// Empty when the pull request names no base branch, in which case the
	// clone checks out the commit alone rather than merging anything.
	cfg.BaseCommit = env("TURNIP_BASE_SHA")

	// Set only under the copy-out strategy. Under run-in-image the tool is
	// already on the vendor image's own PATH, and pathWithToolsDir leaves
	// PATH untouched when this is empty.
	cfg.ToolVersion = env("TURNIP_TOOL_VERSION")
	cfg.ToolsDir = env("TURNIP_TOOLS_DIR")

	// An unset value is the documented temporary-directory fallback for
	// the Runner — though not for clone mode, which has nowhere durable to
	// write and rejects it (see runCloneWith).
	cfg.WorkspaceDir = env("TURNIP_WORKSPACE_DIR")

	// Set on the clone initContainer and nowhere else, since only the
	// clone reads it. Empty means top-level, not "off"; see
	// initSubmodules.
	cfg.CloneSubmodules = env("TURNIP_CLONE_SUBMODULES")

	cfg.IdleTimeout = DefaultIdleTimeout
	if raw := env("TURNIP_IDLE_TIMEOUT"); raw != "" {
		idle, err := time.ParseDuration(raw)
		if err != nil {
			return Config{}, fmt.Errorf("runner: parse TURNIP_IDLE_TIMEOUT: %w", err)
		}
		// Zero would mean no idle timeout at all, which the Server never
		// sends: it is a malformed value, not a way to turn the timer off.
		if idle <= 0 {
			return Config{}, fmt.Errorf("runner: TURNIP_IDLE_TIMEOUT must be positive, got %q", raw)
		}
		cfg.IdleTimeout = idle
	}

	if raw := env("TURNIP_TOOL_CONFIG"); raw != "" {
		if err := json.Unmarshal([]byte(raw), &cfg.ToolConfig); err != nil {
			return Config{}, fmt.Errorf("runner: parse TURNIP_TOOL_CONFIG: %w", err)
		}
	}

	if raw := env("TURNIP_EXTRA_ARGS"); raw != "" {
		if err := json.Unmarshal([]byte(raw), &cfg.ExtraArgs); err != nil {
			return Config{}, fmt.Errorf("runner: parse TURNIP_EXTRA_ARGS: %w", err)
		}
	}

	if raw := env("TURNIP_PLAN_DATA"); raw != "" {
		planData, err := base64.StdEncoding.DecodeString(raw)
		if err != nil {
			return Config{}, fmt.Errorf("runner: parse TURNIP_PLAN_DATA: %w", err)
		}
		cfg.PlanData = planData
	}

	return cfg, nil
}
