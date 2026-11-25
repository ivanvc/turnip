package jobs

import (
	"cmp"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"

	"github.com/ivanvc/turnip/internal/config"
	"github.com/ivanvc/turnip/internal/provisioning"
)

const (
	// Everything turnip puts in the Runner Pod lives under a single
	// /turnip root, so a path in a Pod is recognizable at a glance and
	// nothing collides with the tool image's own filesystem.
	//
	// toolsVolumeName/toolsMountPath are the shared emptyDir volume an
	// initContainer copies a tool binary onto, and the main container
	// reads it from (Requirement 8.1/8.2). Used by CopyOut only.
	toolsVolumeName = "tools"
	toolsMountPath  = "/turnip/tools"

	// binVolumeName/binMountPath carry turnip's *own* runner binary into a
	// vendor image under RunInImage. Deliberately separate from the tools
	// volume: what lands here is turnip's binary, not the tool's, and
	// naming it "tools" would make the Pod lie about what it holds.
	binVolumeName = "bin"
	binMountPath  = "/turnip/bin"

	// workspaceVolumeName/workspaceMountPath are the emptyDir the
	// repository is cloned into, by the clone initContainer. Both that
	// container and the one running the tool mount it; the path is fixed
	// rather than randomly named because committed configuration may
	// reference it.
	workspaceVolumeName = "workspace"
	workspaceMountPath  = "/turnip/src"

	// cloneIdentityVolumeName, reportIdentityVolumeName, tokenMountPath
	// and tokenFileName carry the Runner identities: ServiceAccount
	// tokens projected with turnip's own audiences, which the Server
	// validates with a TokenReview before letting the caller write to an
	// Operation (Slice 25). Each container mounts only its own identity,
	// at the same path, so TURNIP_TOKEN_FILE is one value for both.
	//
	// They are volume projections, a field of the Pod spec turnip already
	// writes, and not a change to any ServiceAccount object. That is what
	// keeps Slice 13's runner.serviceAccount override orthogonal: a
	// Project may still choose which account the Pod runs as, because the
	// identity that matters here is the Pod's, not the account's.
	cloneIdentityVolumeName  = "turnip-clone-identity"
	reportIdentityVolumeName = "turnip-report-identity"
	tokenMountPath           = "/turnip/run/secrets"
	tokenFileName            = "token"

	// tokenExpirationSeconds is how long kubelet lets a projected identity
	// live before rotating it in place. Ten minutes is the API server's
	// own floor; asking for less gets silently rounded up. The Runner
	// re-reads the file on every stream it opens rather than caching what
	// it read at startup, so a rotation mid-Operation costs nothing.
	tokenExpirationSeconds = int64(10 * 60)

	// repositorySecretsVolumeName/repositorySecretsMountPath carry the keys
	// a Project lists in runner.secrets, out of its repository's own
	// Secret. Only the runner container mounts them: the clone and the
	// provisioning containers have no use for a credential the tool
	// reads, and the clone must not hold more than it needs.
	repositorySecretsVolumeName = "repository-secrets"
	repositorySecretsMountPath  = "/turnip/repository-secrets"

	// repositorySecretsMode lets a tool image running as a non-root user
	// read the files. The container they land in holds only the tool.
	repositorySecretsMode = int32(0o444)

	// repositorySecretPrefix starts the name of every repository's
	// Secret; RepositorySecretName appends the repository id.
	repositorySecretPrefix = "turnip-repository-"

	// jobTTLSeconds bounds how long Kubernetes keeps a finished Job (and
	// its Pod) around (Requirement 7.4/9.1) — matching the reporter's
	// final-result-delivery retry budget (design.md), so a Job whose
	// Runner is still mid-retry is never garbage-collected out from
	// under it.
	jobTTLSeconds = int32(15 * 60)

	// runnerContainerName is the Pod's one regular container, under both
	// strategies. provisionContainerPrefix starts the name of the CopyOut
	// initContainer that copies the tool out of its image. Status reads
	// both to find which container ran the tool's image.
	runnerContainerName      = "runner"
	provisionContainerPrefix = "provision-"
)

// ReportAudience and CloneAudience scope the two Runner identities a
// Runner Pod carries, one projected token per container that talks to
// the Server. The report identity, held by the container that runs the
// tool, may only report the Operation's result. The clone identity, held
// only by the clone init container, may also fetch the GitHub credential
// git uses to clone. Repository code runs in the tool container, so it
// must never hold an identity that can fetch that credential.
//
// Neither is the API server's own audience. A Pod's default
// token — the one at /var/run/secrets/kubernetes.io/serviceaccount —
// would be accepted by any component that merely checks "is this a valid
// token", and the Server could then replay it to the API server *as* the
// Runner's ServiceAccount. Scoping to an audience nothing else honors
// makes that impossible rather than merely discouraged.
const (
	ReportAudience = "turnip.ivan.vc"
	CloneAudience  = "turnip.ivan.vc/clone"
)

const (
	// DefaultIdleTimeout and DefaultDeadline apply when OperationParams
	// leaves IdleTimeout or Deadline zero. They mirror the Server's
	// TURNIP_RUNNER_IDLE_TIMEOUT and TURNIP_RUNNER_DEADLINE defaults.
	DefaultIdleTimeout = 30 * time.Minute
	DefaultDeadline    = 4 * time.Hour

	// terminationGracePeriodSeconds leaves the Runner time to interrupt
	// its tool (up to 30 seconds), wait for it, and report (up to 20).
	terminationGracePeriodSeconds = int64(60)
)

var jobTTLSecondsAfterFinished = ptr.To(jobTTLSeconds)

// RepositorySecretName is the name of the Secret a repository's Runner
// Pods mount keys from: "turnip-repository-<id>".
//
// It is the only place the name is derived, so the Pod and the sweep's
// start-timeout hint can never name different Secrets. The id is the
// repository's numeric GitHub id from the webhook, a value a pull request
// cannot influence; nothing in turnip.yaml takes part in the name.
func RepositorySecretName(repositoryID int64) string {
	return repositorySecretPrefix + strconv.FormatInt(repositoryID, 10)
}

// OperationParams carries the per-invocation values a Job needs beyond what
// the matched Project already provides.
type OperationParams struct {
	OperationID string
	Operation   string
	RepoURL     string
	// CommitSHA is the commit the Runner checks out, and BaseCommit the
	// base branch commit it merges in: both the Operation Record's, so a
	// mutating Operation runs at its plan's commits, not the head's.
	CommitSHA  string
	BaseCommit string
	ServerAddr string
	ExtraArgs  []string
	PlanData   []byte
	// RunnerImage is turnip's own image, from the Server's
	// TURNIP_RUNNER_IMAGE config. It serves two roles depending on the
	// tool's strategy: under CopyOut it is the main container's image,
	// and under RunInImage it is the image the runner binary is copied
	// *out of*, while the vendor's image runs as the main container. One
	// field rather than two, because a Job never needs two turnip images.
	RunnerImage string
	// IdleTimeout is how long the Runner lets the tool write nothing,
	// carried to the runner container as TURNIP_IDLE_TIMEOUT. Zero means
	// DefaultIdleTimeout.
	IdleTimeout time.Duration
	// Deadline becomes the Job's activeDeadlineSeconds. Zero means
	// DefaultDeadline.
	Deadline time.Duration
	// ServiceAccount is the Kubernetes ServiceAccount the Runner Pod runs
	// as — the identity cloud providers map to an IAM role (EKS Pod
	// Identity/IRSA) and that in-cluster API calls authenticate with.
	// Empty leaves it unset, so the namespace's default ServiceAccount
	// applies. The Server resolves this value (including whether a
	// Project may choose it at all) before calling BuildJob.
	ServiceAccount string
	// Submodules is the Submodule_Mode the clone uses, resolved by the
	// Server from its own default and the repository's override (and
	// whether that override is permitted) before calling BuildJob. Empty
	// means top-level, so a Job carrying no value still initializes
	// submodules rather than silently leaving an empty directory.
	Submodules string
	// Provisioning is how the Project's tool reaches this Job, as its
	// Plugin declares it. This package keeps no table of tools: it
	// implements each Strategy once and builds whichever one it is handed.
	// Only its Strategy and BinaryPath are read; the image comes from
	// ImageRef.
	Provisioning provisioning.Spec
	// ImageRef is the tool's image, a finished reference (image:tag or
	// image@sha256:...) composed by the Server. BuildJob uses it as given.
	ImageRef string
	// PullAlways sets the pull policy of the container running the tool:
	// Always when true (a tag, whose meaning can move), IfNotPresent
	// otherwise (a digest, which cannot).
	PullAlways bool
	// RepositoryID is the repository's numeric GitHub id, read from the
	// webhook. It names the repository's Secret (RepositorySecretName)
	// when the Project lists keys in runner.secrets. Zero means unknown:
	// BuildJob refuses a Project that lists keys rather than mount a
	// Secret that cannot be the repository's.
	RepositoryID int64
}

// BuildJob constructs the Kubernetes Job that runs one Operation for one
// Project.
//
// The Job's shape depends on the tool's provisioning strategy: CopyOut
// copies a binary out of the vendor image for turnip's Runner image to
// execute, while RunInImage makes the vendor image the main container and
// hands it turnip's runner binary instead. Either way the repository is
// cloned by an initContainer, so the container that runs the tool needs
// nothing from its image but the tool.
//
// The tool's image is op.ImageRef exactly as the Server composed it; this
// package adds no tag and resolves nothing. Only the container running
// the tool's image follows op.PullAlways; turnip's own Runner-image
// containers keep the cluster's default policy.
func BuildJob(project config.Project, op OperationParams) (*batchv1.Job, error) {
	version := project.ToolVersion
	toolImageRef := op.ImageRef
	toolPullPolicy := corev1.PullIfNotPresent
	if op.PullAlways {
		toolPullPolicy = corev1.PullAlways
	}

	// The Secret is named from the repository id alone. Without one there
	// is no Secret that could be the repository's, so a Project listing
	// keys is refused rather than mounted from the wrong name or left to
	// fail later on a missing file.
	listsKeys := len(project.Runner.Secrets) > 0
	if listsKeys && op.RepositoryID == 0 {
		return nil, fmt.Errorf("jobs: runner.secrets lists keys but the repository id is unknown")
	}

	toolConfig, err := json.Marshal(project.With)
	if err != nil {
		return nil, fmt.Errorf("jobs: marshal tool config: %w", err)
	}
	extraArgs, err := json.Marshal(op.ExtraArgs)
	if err != nil {
		return nil, fmt.Errorf("jobs: marshal extra args: %w", err)
	}

	// baseEnv is what both the clone initContainer and the container
	// running the tool need. Two things are deliberately absent: the
	// GitHub token, which only the clone needs, and TURNIP_TOOLS_DIR,
	// which only means anything under CopyOut.
	baseEnv := []corev1.EnvVar{
		{Name: "TURNIP_SERVER_ADDR", Value: op.ServerAddr},
		{Name: "TURNIP_OPERATION_ID", Value: op.OperationID},
		{Name: "TURNIP_PROJECT_NAME", Value: project.Name},
		{Name: "TURNIP_PROJECT_DIR", Value: project.Directory},
		{Name: "TURNIP_TOOL", Value: project.Tool},
		// The version this Job's tool image was built from. The Runner
		// records it in the execution transcript so a pull request read
		// months later says which binary produced its output — the usual
		// answer to "why did this change when I did not touch anything".
		//
		// It is the Tag_Spec as the Project wrote it. A tag may float, so
		// the digest that actually ran is read from the Pod afterward
		// (JobStatus.ImageID), not from this value.
		{Name: "TURNIP_TOOL_VERSION", Value: version},
		{Name: "TURNIP_OPERATION", Value: op.Operation},
		{Name: "TURNIP_REPO_URL", Value: op.RepoURL},
		{Name: "TURNIP_COMMIT_SHA", Value: op.CommitSHA},
		{Name: "TURNIP_BASE_SHA", Value: op.BaseCommit},
		{Name: "TURNIP_TOOL_CONFIG", Value: string(toolConfig)},
		{Name: "TURNIP_EXTRA_ARGS", Value: string(extraArgs)},
		{Name: "TURNIP_PLAN_DATA", Value: base64.StdEncoding.EncodeToString(op.PlanData)},
		// TURNIP_WORKSPACE_DIR is the mounted workspace volume: where the
		// clone initContainer writes the repository, and where the tool
		// then finds it.
		{Name: "TURNIP_WORKSPACE_DIR", Value: workspaceMountPath},
		// Both containers that reach the Server need to prove who they
		// are, so the token path is base environment rather than
		// per-container: the clone reports its own failures over the same
		// authenticated stream the tool's container later uses.
		{Name: "TURNIP_TOKEN_FILE", Value: tokenMountPath + "/" + tokenFileName},
	}

	toolsMount := corev1.VolumeMount{Name: toolsVolumeName, MountPath: toolsMountPath}
	binMount := corev1.VolumeMount{Name: binVolumeName, MountPath: binMountPath}
	workspaceMount := corev1.VolumeMount{Name: workspaceVolumeName, MountPath: workspaceMountPath}
	// ReadOnly because nothing in the Pod has any business rewriting the
	// identity kubelet maintains there. The clone init container mounts
	// the clone identity and the runner container the report identity,
	// both at tokenMountPath. Provisioning init containers mount neither:
	// they run vendor images that need no identity.
	cloneIdentityMount := corev1.VolumeMount{Name: cloneIdentityVolumeName, MountPath: tokenMountPath, ReadOnly: true}
	reportIdentityMount := corev1.VolumeMount{Name: reportIdentityVolumeName, MountPath: tokenMountPath, ReadOnly: true}

	// The clone runs in turnip's own image, which has git — so the image
	// that runs the tool needs nothing but the tool, and can be a vendor
	// image turnip does not control.
	//
	// No GitHub credential is set on any container. The clone asks the
	// Server for one when git needs it, over the channel Slice 25
	// authenticates — so reading this Pod, or the etcd behind it, yields
	// nothing worth having (Slice 24, Requirement 2.1).
	cloneContainer := corev1.Container{
		Name:  "clone",
		Image: op.RunnerImage,
		Args:  []string{"clone"},
		// The submodule mode is set here for the same reason as the token:
		// only the clone reads it, so the container that runs the tool has
		// no business carrying it.
		Env: append(slices.Clone(baseEnv),
			corev1.EnvVar{Name: "TURNIP_CLONE_SUBMODULES", Value: op.Submodules},
		),
		VolumeMounts: []corev1.VolumeMount{workspaceMount, cloneIdentityMount},
	}

	var (
		initContainers []corev1.Container
		mainImage      string
		mainPullPolicy corev1.PullPolicy
		mainCommand    []string
		mainMounts     []corev1.VolumeMount
		volumes        []corev1.Volume
	)
	mainEnv := slices.Clone(baseEnv)

	// Why a tool picks one strategy over the other is documented on
	// provisioning.Strategy and on each Plugin's Provisioning method.
	switch op.Provisioning.Strategy {
	case provisioning.RunInImage:
		initContainers = []corev1.Container{
			{
				Name:         "copy-runner",
				Image:        op.RunnerImage,
				Command:      []string{"sh", "-c", fmt.Sprintf("cp /runner %s/runner", binMountPath)},
				VolumeMounts: []corev1.VolumeMount{binMount},
			},
			cloneContainer,
		}
		mainImage = toolImageRef
		mainPullPolicy = toolPullPolicy
		// Overrides the vendor image's own entrypoint. The runner binary
		// is statically linked (CGO_ENABLED=0), so it executes in any
		// image regardless of libc.
		mainCommand = []string{binMountPath + "/runner"}
		mainMounts = []corev1.VolumeMount{binMount, workspaceMount, reportIdentityMount}
		volumes = []corev1.Volume{emptyDirVolume(binVolumeName), emptyDirVolume(workspaceVolumeName), identityVolume(cloneIdentityVolumeName, CloneAudience), identityVolume(reportIdentityVolumeName, ReportAudience)}

		// No TURNIP_TOOLS_DIR: the tool is already on the vendor image's
		// own PATH. The Runner needs no branch for this — pathWithToolsDir
		// leaves PATH untouched when the variable is absent.

	default: // provisioning.CopyOut
		initContainers = []corev1.Container{
			{
				// Provisioning runs before the clone so an unpullable tool
				// version fails before turnip fetches a repository it is
				// about to throw away.
				Name:            provisionContainerPrefix + project.Tool,
				Image:           toolImageRef,
				ImagePullPolicy: toolPullPolicy,
				Command:         []string{"sh", "-c", fmt.Sprintf("cp %s %s/%s", op.Provisioning.BinaryPath, toolsMountPath, project.Tool)},
				VolumeMounts:    []corev1.VolumeMount{toolsMount},
			},
			cloneContainer,
		}
		mainImage = op.RunnerImage
		mainMounts = []corev1.VolumeMount{toolsMount, workspaceMount, reportIdentityMount}
		volumes = []corev1.Volume{emptyDirVolume(toolsVolumeName), emptyDirVolume(workspaceVolumeName), identityVolume(cloneIdentityVolumeName, CloneAudience), identityVolume(reportIdentityVolumeName, ReportAudience)}

		// TURNIP_TOOLS_DIR tells the Runner where the initContainer copied
		// the tool binary, so it can prepend that directory to its own
		// process's PATH at startup. This can't be done as a static PATH
		// override here instead: Kubernetes' $(VAR) env-value substitution
		// only resolves references to other variables declared in this
		// same list, never a running container's image-provided PATH, so
		// there is no way to express "prepend to whatever PATH already
		// is" from the Job spec alone.
		mainEnv = append(mainEnv, corev1.EnvVar{Name: "TURNIP_TOOLS_DIR", Value: toolsMountPath})
	}

	// Added after the switch, and to the runner container only, so it is
	// the same under both strategies and no init container ever mounts it.
	if listsKeys {
		volumes = append(volumes, repositorySecretsVolume(op.RepositoryID, project.Runner.Secrets))
		mainMounts = append(mainMounts, corev1.VolumeMount{
			Name:      repositorySecretsVolumeName,
			MountPath: repositorySecretsMountPath,
			ReadOnly:  true,
		})
	}

	idleTimeout := cmp.Or(op.IdleTimeout, DefaultIdleTimeout)
	deadline := cmp.Or(op.Deadline, DefaultDeadline)
	mainEnv = append(mainEnv, corev1.EnvVar{Name: "TURNIP_IDLE_TIMEOUT", Value: idleTimeout.String()})

	// A Project's own environment rides the Job spec rather than a
	// transport of its own, so the Runner needs no code for it — the
	// variables are simply present in the process it spawns. They come
	// last so a Project can never shadow one of turnip's, and they go on
	// the container running the tool rather than on the clone, which they
	// have nothing to do with.
	//
	// Kubernetes expands $(VAR) in env values against the variables
	// declared earlier in this same list, which would silently rewrite a
	// value that happens to contain $(...). Doubling every $ is the
	// documented escape, and an escaped reference is left alone whether
	// or not the name it mentions exists. Sorted so the spec is
	// deterministic and diffable.
	for _, name := range slices.Sorted(maps.Keys(project.Runner.Env)) {
		mainEnv = append(mainEnv, corev1.EnvVar{
			Name:  name,
			Value: strings.ReplaceAll(project.Runner.Env[name], "$", "$$"),
		})
	}

	job := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			GenerateName: "turnip-runner-",
			Labels: map[string]string{
				"app.kubernetes.io/name": "turnip-runner",
				OperationIDLabel:         op.OperationID,
				ProjectLabel:             project.Name,
			},
		},
		Spec: batchv1.JobSpec{
			// A failed Operation is a reported failure, not something
			// Kubernetes should retry by re-running the whole Pod — that
			// would re-run e.g. `terraform apply` a second time, which is
			// exactly the drift locking exists to prevent. RestartPolicy
			// alone only governs in-Pod container restarts; BackoffLimit
			// is what stops the Job controller from creating a *new* Pod
			// after this one fails, so both are set to disable retries.
			BackoffLimit:            new(int32),
			TTLSecondsAfterFinished: jobTTLSecondsAfterFinished,
			ActiveDeadlineSeconds:   ptr.To(int64(deadline / time.Second)),
			Template: corev1.PodTemplateSpec{
				Spec: corev1.PodSpec{
					ServiceAccountName:            op.ServiceAccount,
					RestartPolicy:                 corev1.RestartPolicyNever,
					TerminationGracePeriodSeconds: ptr.To(terminationGracePeriodSeconds),
					InitContainers:                initContainers,
					Containers: []corev1.Container{
						{
							// Named "runner" under both strategies, so
							// `kubectl logs -c runner` works regardless of
							// which image it happens to be.
							Name:            runnerContainerName,
							Image:           mainImage,
							ImagePullPolicy: mainPullPolicy,
							Command:         mainCommand,
							Env:             mainEnv,
							VolumeMounts:    mainMounts,
						},
					},
					Volumes: volumes,
				},
			},
		},
	}

	return job, nil
}

// identityVolume is the ServiceAccountToken projection a Runner container
// presents to the Server. kubelet mints it against the Pod's own
// ServiceAccount, scoped to the given audience (CloneAudience for the
// clone identity, ReportAudience for the report identity), and rotates it
// in place as it nears expiry.
//
// The projection carries the Pod's identity (name and uid) in the
// resulting token's claims, which is what lets the Server bind a caller
// to one Operation rather than merely recognizing that it is some Runner.
func identityVolume(name, audience string) corev1.Volume {
	return corev1.Volume{
		Name: name,
		VolumeSource: corev1.VolumeSource{
			Projected: &corev1.ProjectedVolumeSource{
				Sources: []corev1.VolumeProjection{{
					ServiceAccountToken: &corev1.ServiceAccountTokenProjection{
						Audience:          audience,
						ExpirationSeconds: ptr.To(tokenExpirationSeconds),
						Path:              tokenFileName,
					},
				}},
			},
		},
	}
}

// repositorySecretsVolume projects exactly the listed keys of the
// repository's Secret, each to a file named after its key. Keys the
// Project did not list never appear. The volume is not optional: a missing
// Secret or key keeps the Pod from starting, which the start timeout
// reports, instead of a tool failing later on a missing file.
func repositorySecretsVolume(repositoryID int64, keys config.SecretKeys) corev1.Volume {
	items := make([]corev1.KeyToPath, 0, len(keys))
	for _, key := range keys {
		items = append(items, corev1.KeyToPath{Key: key, Path: key})
	}
	return corev1.Volume{
		Name: repositorySecretsVolumeName,
		VolumeSource: corev1.VolumeSource{
			Secret: &corev1.SecretVolumeSource{
				SecretName:  RepositorySecretName(repositoryID),
				Items:       items,
				DefaultMode: ptr.To(repositorySecretsMode),
				Optional:    ptr.To(false),
			},
		},
	}
}

func emptyDirVolume(name string) corev1.Volume {
	return corev1.Volume{
		Name:         name,
		VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}},
	}
}
