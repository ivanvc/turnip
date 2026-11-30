package jobs

import (
	"slices"
	"strings"
	"testing"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/turnip-sh/turnip/internal/config"
	"github.com/turnip-sh/turnip/internal/provisioning"
)

// testSpecs stand in for what a Plugin declares, one per strategy, so
// this package's tests need no Plugin. helmfile is the run-in-image tool;
// terraform is a copy-out fixture only, with no Plugin behind it.
var testSpecs = map[string]provisioning.Spec{
	"terraform": {Strategy: provisioning.CopyOut, Image: "hashicorp/terraform", BinaryPath: "/bin/terraform"},
	"helmfile":  {Strategy: provisioning.RunInImage, Image: "ghcr.io/helmfile/helmfile"},
}

// testVersions are written the way each vendor tags its images: helmfile's
// tags carry a "v", terraform's do not.
var testVersions = map[string]string{
	"terraform": "1.9.5",
	"helmfile":  "v1.7.4",
}

// testProject builds a Project the way Parse would have left one: Tool and
// ToolVersion are derived from Uses, and applyDefaults runs only inside
// Parse.
//
// Which tool a test picks decides which Job shape it exercises, through
// the Spec testParams pairs with it, so tests name the tool they mean
// rather than relying on a default.
func testProject(tool string) config.Project {
	return config.Project{
		Name:        "web",
		Directory:   "infra/web",
		Uses:        tool + "@" + testVersions[tool],
		Tool:        tool,
		ToolVersion: testVersions[tool],
		With:        map[string]string{"environment": "staging"},
	}
}

func testParams(tool string) OperationParams {
	return OperationParams{
		OperationID:  "op-123",
		Operation:    "diff",
		RepoURL:      "https://github.com/acme/repo.git",
		CommitSHA:    "abc123",
		BaseCommit:   "def456",
		ServerAddr:   "server.turnip.svc:9443",
		ExtraArgs:    []string{"--quiet"},
		PlanData:     []byte("plan-bytes"),
		RunnerImage:  "ghcr.io/turnip-sh/turnip/runner:v0.0.0-test",
		Provisioning: testSpecs[tool],
		// The reference the orchestrator composes for a Tag.
		ImageRef:   testSpecs[tool].Image + ":" + testVersions[tool],
		PullAlways: true,
	}
}

func envMap(container corev1.Container) map[string]string {
	out := make(map[string]string, len(container.Env))
	for _, e := range container.Env {
		out[e.Name] = e.Value
	}
	return out
}

func mainContainer(t *testing.T, job *batchv1.Job) corev1.Container {
	t.Helper()
	require.Len(t, job.Spec.Template.Spec.Containers, 1)
	return job.Spec.Template.Spec.Containers[0]
}

// initContainerNamed takes require.TestingT rather than *testing.T so the
// property tests can use it too — *rapid.T satisfies testify's TestingT,
// this repo's established convention.
func initContainerNamed(t require.TestingT, name string, job *batchv1.Job) corev1.Container {
	for _, c := range job.Spec.Template.Spec.InitContainers {
		if c.Name == name {
			return c
		}
	}
	require.Failf(t, "initContainer not found", "no initContainer named %q in %v", name, initContainerNames(job))
	return corev1.Container{}
}

func initContainerNames(job *batchv1.Job) []string {
	names := make([]string, 0, len(job.Spec.Template.Spec.InitContainers))
	for _, c := range job.Spec.Template.Spec.InitContainers {
		names = append(names, c.Name)
	}
	return names
}

// Every Job clones in an initContainer running turnip's own image, whatever
// the tool's strategy — that is what lets the container running the tool
// need nothing from its image but the tool.
func TestBuildJob_EveryStrategyClonesInAnInitContainer(t *testing.T) {
	for tool := range testSpecs {
		t.Run(tool, func(t *testing.T) {
			job, err := BuildJob(testProject(tool), testParams(tool))
			require.NoError(t, err)

			clone := initContainerNamed(t, "clone", job)
			assert.Equal(t, testParams(tool).RunnerImage, clone.Image, "the clone runs in turnip's image, which has git")
			assert.Equal(t, []string{"clone"}, clone.Args)
			assert.Equal(t, []corev1.VolumeMount{
				{Name: workspaceVolumeName, MountPath: workspaceMountPath},
				{Name: cloneIdentityVolumeName, MountPath: tokenMountPath, ReadOnly: true},
			}, clone.VolumeMounts, "it writes the workspace, reads its clone identity, and touches nothing else")
		})
	}
}

// No container carries a GitHub credential any more. The clone asks the
// Server for one when git needs it, so reading this Pod — or the etcd
// behind it — yields nothing worth having.
func TestBuildJob_NoContainerCarriesAGitHubCredential(t *testing.T) {
	for tool := range testSpecs {
		t.Run(tool, func(t *testing.T) {
			job, err := BuildJob(testProject(tool), testParams(tool))
			require.NoError(t, err)

			spec := job.Spec.Template.Spec
			for _, c := range append(slices.Clone(spec.InitContainers), spec.Containers...) {
				for _, e := range c.Env {
					assert.NotContains(t, e.Name, "GITHUB_TOKEN", "container %q", c.Name)
					assert.NotContains(t, strings.ToLower(e.Value), "ghs_", "container %q env %q", c.Name, e.Name)
				}
			}
		})
	}
}

func TestBuildJob_CopyOutShape(t *testing.T) {
	job, err := BuildJob(testProject("terraform"), testParams("terraform"))
	require.NoError(t, err)

	provision := initContainerNamed(t, "provision-terraform", job)
	assert.Contains(t, provision.Image, "hashicorp/terraform")
	require.Len(t, provision.Command, 3)
	assert.Contains(t, provision.Command[2], "/bin/terraform", "copies the vendor's binary")
	assert.Contains(t, provision.Command[2], toolsMountPath+"/terraform", "onto the shared volume")

	// Provisioning runs before the clone so an unpullable version fails
	// before turnip fetches a repository it is about to discard.
	assert.Equal(t, []string{"provision-terraform", "clone"}, initContainerNames(job))

	main := mainContainer(t, job)
	assert.Equal(t, testParams("terraform").RunnerImage, main.Image, "turnip's image executes the copied binary")
	assert.Empty(t, main.Command, "it keeps its own entrypoint")
	assert.Equal(t, toolsMountPath, envMap(main)["TURNIP_TOOLS_DIR"])
	assert.ElementsMatch(t, []corev1.VolumeMount{
		{Name: toolsVolumeName, MountPath: toolsMountPath},
		{Name: workspaceVolumeName, MountPath: workspaceMountPath},
		{Name: reportIdentityVolumeName, MountPath: tokenMountPath, ReadOnly: true},
	}, main.VolumeMounts)
}

func TestBuildJob_RunInImageShape(t *testing.T) {
	job, err := BuildJob(testProject("helmfile"), testParams("helmfile"))
	require.NoError(t, err)

	copyRunner := initContainerNamed(t, "copy-runner", job)
	assert.Equal(t, testParams("helmfile").RunnerImage, copyRunner.Image)
	require.Len(t, copyRunner.Command, 3)
	assert.Contains(t, copyRunner.Command[2], "/runner "+binMountPath+"/runner")

	assert.NotContains(t, initContainerNames(job), "provision-helmfile",
		"nothing is copied out of the vendor image under this strategy")

	main := mainContainer(t, job)
	assert.Contains(t, main.Image, "ghcr.io/helmfile/helmfile",
		"the vendor's own image is the container that runs the tool")
	assert.Equal(t, []string{binMountPath + "/runner"}, main.Command,
		"overriding the vendor entrypoint with turnip's statically linked binary")
	assert.NotContains(t, envMap(main), "TURNIP_TOOLS_DIR",
		"the tool is already on the vendor image's own PATH")
	assert.ElementsMatch(t, []corev1.VolumeMount{
		{Name: binVolumeName, MountPath: binMountPath},
		{Name: workspaceVolumeName, MountPath: workspaceMountPath},
		{Name: reportIdentityVolumeName, MountPath: tokenMountPath, ReadOnly: true},
	}, main.VolumeMounts)
}

func TestBuildJob_VolumesPerStrategy(t *testing.T) {
	copyOutJob, err := BuildJob(testProject("terraform"), testParams("terraform"))
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{toolsVolumeName, workspaceVolumeName, cloneIdentityVolumeName, reportIdentityVolumeName}, volumeNames(copyOutJob))

	runInImageJob, err := BuildJob(testProject("helmfile"), testParams("helmfile"))
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{binVolumeName, workspaceVolumeName, cloneIdentityVolumeName, reportIdentityVolumeName}, volumeNames(runInImageJob))

	// A Project listing keys adds the repository's Secret, and only that,
	// under either strategy.
	copyOutWithKeys := testProject("terraform")
	copyOutWithKeys.Runner.Secrets = config.SecretKeys{"web-kubeconfig"}
	copyOutKeysJob, err := BuildJob(copyOutWithKeys, testParamsWithRepository("terraform"))
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{toolsVolumeName, workspaceVolumeName, cloneIdentityVolumeName, reportIdentityVolumeName, repositorySecretsVolumeName}, volumeNames(copyOutKeysJob))

	runInImageWithKeys := testProject("helmfile")
	runInImageWithKeys.Runner.Secrets = config.SecretKeys{"web-kubeconfig"}
	runInImageKeysJob, err := BuildJob(runInImageWithKeys, testParamsWithRepository("helmfile"))
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{binVolumeName, workspaceVolumeName, cloneIdentityVolumeName, reportIdentityVolumeName, repositorySecretsVolumeName}, volumeNames(runInImageKeysJob))

	// Every volume turnip adds is scratch space, with three exceptions: the
	// Runner identities, which kubelet mints and rotates and so cannot be
	// an emptyDir, and the repository's Secret.
	for _, job := range []*batchv1.Job{copyOutJob, runInImageJob, copyOutKeysJob, runInImageKeysJob} {
		for _, v := range job.Spec.Template.Spec.Volumes {
			if v.Name == cloneIdentityVolumeName || v.Name == reportIdentityVolumeName {
				assert.NotNil(t, v.Projected, "a Runner identity is a projection, not scratch space")
				continue
			}
			if v.Name == repositorySecretsVolumeName {
				assert.NotNil(t, v.Secret, "the repository's keys come from its Secret")
				continue
			}
			assert.NotNil(t, v.EmptyDir, "volume %q", v.Name)
		}
	}
}

func volumeNames(job *batchv1.Job) []string {
	names := make([]string, 0, len(job.Spec.Template.Spec.Volumes))
	for _, v := range job.Spec.Template.Spec.Volumes {
		names = append(names, v.Name)
	}
	return names
}

func TestBuildJob_MainContainerHasAllEnvironmentVariables(t *testing.T) {
	project := testProject("helmfile")
	params := testParams("helmfile")

	job, err := BuildJob(project, params)
	require.NoError(t, err)
	env := envMap(mainContainer(t, job))

	assert.Equal(t, params.ServerAddr, env["TURNIP_SERVER_ADDR"])
	assert.Equal(t, params.OperationID, env["TURNIP_OPERATION_ID"])
	assert.Equal(t, project.Name, env["TURNIP_PROJECT_NAME"])
	assert.Equal(t, project.Directory, env["TURNIP_PROJECT_DIR"])
	assert.Equal(t, project.Tool, env["TURNIP_TOOL"])
	assert.Equal(t, params.Operation, env["TURNIP_OPERATION"])
	assert.Equal(t, params.RepoURL, env["TURNIP_REPO_URL"])
	assert.Equal(t, params.CommitSHA, env["TURNIP_COMMIT_SHA"])
	assert.Equal(t, params.BaseCommit, env["TURNIP_BASE_SHA"])
	assert.JSONEq(t, `{"environment":"staging"}`, env["TURNIP_TOOL_CONFIG"])
	assert.JSONEq(t, `["--quiet"]`, env["TURNIP_EXTRA_ARGS"])
	assert.NotEmpty(t, env["TURNIP_PLAN_DATA"])
	assert.Equal(t, workspaceMountPath, env["TURNIP_WORKSPACE_DIR"])
	assert.NotContains(t, env, "PATH", "PATH must be composed by the Runner at startup, not overridden by the Job spec")
}

// The literal paths are pinned, not just compared to their own constants:
// committed configuration in a consumer repository may reference the
// workspace path, so changing it is a breaking change that should fail
// here rather than silently in someone's helmfile.
func TestBuildJob_MountPathsLiveUnderTurnipRoot(t *testing.T) {
	assert.Equal(t, "/turnip/tools", toolsMountPath)
	assert.Equal(t, "/turnip/bin", binMountPath)
	assert.Equal(t, "/turnip/src", workspaceMountPath)
	assert.Equal(t, "/turnip/run/secrets", tokenMountPath)
	assert.Equal(t, "/turnip/repository-secrets", repositorySecretsMountPath,
		"runner.env points a tool at a key's file by this absolute path")
}

func TestBuildJob_RestartPolicyAndTTL(t *testing.T) {
	job, err := BuildJob(testProject("helmfile"), testParams("helmfile"))
	require.NoError(t, err)

	assert.Equal(t, corev1.RestartPolicyNever, job.Spec.Template.Spec.RestartPolicy)
	require.NotNil(t, job.Spec.TTLSecondsAfterFinished)
	assert.Equal(t, jobTTLSeconds, *job.Spec.TTLSecondsAfterFinished)
	require.NotNil(t, job.Spec.BackoffLimit)
	assert.Equal(t, int32(0), *job.Spec.BackoffLimit)
}

// TURNIP_TOOL_CONFIG used to carry the whole `config` map, including two
// keys no Plugin ever read — the tool version, which reaches the image tag
// and TURNIP_TOOL_VERSION, and the ServiceAccount, resolved by the
// orchestrator. It now carries `with` alone, and both of those reach the
// Job spec through their own fields instead.
func TestBuildJob_ToolConfigCarriesOnlyWith(t *testing.T) {
	project := testProject("helmfile")
	project.Runner.ServiceAccount = "turnip-runner"

	job, err := BuildJob(project, testParams("helmfile"))
	require.NoError(t, err)

	main := mainContainer(t, job)
	env := envMap(main)
	assert.JSONEq(t, `{"environment":"staging"}`, env["TURNIP_TOOL_CONFIG"])
	assert.NotContains(t, env["TURNIP_TOOL_CONFIG"], "version",
		"the tool version tags the image, not a Plugin's config to read")
	assert.NotContains(t, env["TURNIP_TOOL_CONFIG"], "serviceAccount",
		"nor is the Pod's identity")

	// Under run-in-image the pinned version selects the *main* container's
	// image, since that is where the tool lives.
	assert.Contains(t, main.Image, "v1.7.4")
}

// A Project's env reaches the tool as ordinary Job-spec variables: no
// transport, no Runner-side parsing.
func TestBuildJob_ProjectEnvOnRunnerContainer(t *testing.T) {
	project := testProject("helmfile")
	project.Runner.Env = map[string]string{"AWS_PROFILE": "prod", "HELM_EXPERIMENTAL": "true"}

	job, err := BuildJob(project, testParams("helmfile"))
	require.NoError(t, err)

	env := envMap(mainContainer(t, job))
	assert.Equal(t, "prod", env["AWS_PROFILE"])
	assert.Equal(t, "true", env["HELM_EXPERIMENTAL"])

	assert.NotContains(t, envMap(initContainerNamed(t, "clone", job)), "AWS_PROFILE",
		"a Project's environment configures the tool, not the clone")
}

// Kubernetes expands $(VAR) inside env values against the variables
// declared earlier in the same list, which would silently rewrite a value
// the Project meant literally. Doubling every $ is the documented escape,
// and an escaped reference is left alone whether or not the name exists.
func TestBuildJob_ProjectEnvValuesAreEscapedAgainstExpansion(t *testing.T) {
	project := testProject("helmfile")
	project.Runner.Env = map[string]string{
		"EXPANDABLE": "$(TURNIP_TOOL) and $HOME",
		"PLAIN":      "no dollars here",
	}

	job, err := BuildJob(project, testParams("helmfile"))
	require.NoError(t, err)

	env := envMap(mainContainer(t, job))
	assert.Equal(t, "$$(TURNIP_TOOL) and $$HOME", env["EXPANDABLE"])
	assert.Equal(t, "no dollars here", env["PLAIN"], "a value with no $ is byte-identical")
}

// Map iteration order is random; a Job spec that reorders between builds
// is noise in every diff of it.
func TestBuildJob_ProjectEnvInSortedKeyOrder(t *testing.T) {
	project := testProject("helmfile")
	project.Runner.Env = map[string]string{"CHARLIE": "3", "ALPHA": "1", "BRAVO": "2"}

	job, err := BuildJob(project, testParams("helmfile"))
	require.NoError(t, err)

	var got []string
	for _, e := range mainContainer(t, job).Env {
		if _, ok := project.Runner.Env[e.Name]; ok {
			got = append(got, e.Name)
		}
	}
	assert.Equal(t, []string{"ALPHA", "BRAVO", "CHARLIE"}, got)
}

// A Project's runner.env comes after every one of turnip's own
// variables, TURNIP_IDLE_TIMEOUT included, so it can never shadow one.
func TestBuildJob_ProjectEnvComesLast(t *testing.T) {
	project := testProject("helmfile")
	project.Runner.Env = map[string]string{"ALPHA": "1", "BRAVO": "2"}

	job, err := BuildJob(project, testParams("helmfile"))
	require.NoError(t, err)

	env := mainContainer(t, job).Env
	require.Greater(t, len(env), 2)
	var names []string
	for _, e := range env {
		names = append(names, e.Name)
	}
	assert.Equal(t, []string{"ALPHA", "BRAVO"}, names[len(names)-2:])
	assert.Contains(t, names[:len(names)-2], "TURNIP_IDLE_TIMEOUT")
}

func TestBuildJob_ServiceAccountFromParams(t *testing.T) {
	params := testParams("helmfile")
	params.ServiceAccount = "turnip-runner"

	job, err := BuildJob(testProject("helmfile"), params)
	require.NoError(t, err)
	assert.Equal(t, "turnip-runner", job.Spec.Template.Spec.ServiceAccountName)
}

func TestBuildJob_EmptyServiceAccountLeavesPodOnNamespaceDefault(t *testing.T) {
	params := testParams("helmfile")
	params.ServiceAccount = ""

	job, err := BuildJob(testProject("helmfile"), params)
	require.NoError(t, err)
	assert.Empty(t, job.Spec.Template.Spec.ServiceAccountName)
}

// Under copy-out the Runner image is the main container; under
// run-in-image it is the image the runner binary is copied out of. Both
// roles are the same parameter.
func TestBuildJob_RunnerImageFromParams(t *testing.T) {
	const runnerImage = "ghcr.io/turnip-sh/turnip/runner:v1.2.3"

	params := testParams("terraform")
	params.RunnerImage = runnerImage
	copyOutJob, err := BuildJob(testProject("terraform"), params)
	require.NoError(t, err)
	assert.Equal(t, params.RunnerImage, mainContainer(t, copyOutJob).Image)

	params = testParams("helmfile")
	params.RunnerImage = runnerImage
	runInImageJob, err := BuildJob(testProject("helmfile"), params)
	require.NoError(t, err)
	assert.Equal(t, params.RunnerImage, initContainerNamed(t, "copy-runner", runInImageJob).Image)
	assert.Equal(t, params.RunnerImage, initContainerNamed(t, "clone", runInImageJob).Image)
	assert.NotEqual(t, params.RunnerImage, mainContainer(t, runInImageJob).Image,
		"the main container is the vendor's image here")
}

// The tool's image is ImageRef exactly as given: BuildJob composes nothing
// from the Spec's image or the Project's version, so a digest reference
// reaches the Pod unchanged.
func TestBuildJob_ImageIsImageRefAsGiven(t *testing.T) {
	const digestRef = "ghcr.io/helmfile/helmfile@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

	params := testParams("terraform")
	params.ImageRef = "registry.local:5000/terraform@sha256:abc"
	copyOutJob, err := BuildJob(testProject("terraform"), params)
	require.NoError(t, err)
	assert.Equal(t, params.ImageRef, initContainerNamed(t, "provision-terraform", copyOutJob).Image)

	params = testParams("helmfile")
	params.ImageRef = digestRef
	runInImageJob, err := BuildJob(testProject("helmfile"), params)
	require.NoError(t, err)
	assert.Equal(t, digestRef, mainContainer(t, runInImageJob).Image)
}

// The container running the tool's image pulls Always for a tag and
// IfNotPresent otherwise; turnip's own Runner-image containers are left
// with the cluster's default policy (Requirement 6.4).
func TestBuildJob_PullPolicyOnToolContainer(t *testing.T) {
	for _, pullAlways := range []bool{true, false} {
		want := corev1.PullIfNotPresent
		if pullAlways {
			want = corev1.PullAlways
		}

		params := testParams("terraform")
		params.PullAlways = pullAlways
		copyOutJob, err := BuildJob(testProject("terraform"), params)
		require.NoError(t, err)
		assert.Equal(t, want, initContainerNamed(t, "provision-terraform", copyOutJob).ImagePullPolicy)
		assert.Empty(t, initContainerNamed(t, "clone", copyOutJob).ImagePullPolicy)
		assert.Empty(t, mainContainer(t, copyOutJob).ImagePullPolicy)

		params = testParams("helmfile")
		params.PullAlways = pullAlways
		runInImageJob, err := BuildJob(testProject("helmfile"), params)
		require.NoError(t, err)
		assert.Equal(t, want, mainContainer(t, runInImageJob).ImagePullPolicy)
		assert.Empty(t, initContainerNamed(t, "copy-runner", runInImageJob).ImagePullPolicy)
		assert.Empty(t, initContainerNamed(t, "clone", runInImageJob).ImagePullPolicy)
	}
}

// Each Runner identity is a ServiceAccountToken projection scoped to its
// own turnip audience. The audience is the load-bearing part: a token
// minted for the API server's audience would be replayable by whoever
// received it *as* the Runner's ServiceAccount, which is exactly what
// scoping prevents.
func TestBuildJob_ProjectsAudienceScopedIdentities(t *testing.T) {
	for tool := range testSpecs {
		t.Run(tool, func(t *testing.T) {
			job, err := BuildJob(testProject(tool), testParams(tool))
			require.NoError(t, err)

			for volume, audience := range map[string]string{
				cloneIdentityVolumeName:  CloneAudience,
				reportIdentityVolumeName: ReportAudience,
			} {
				v := identityVolumeOf(t, job, volume)
				require.NotNil(t, v.Projected)
				require.Len(t, v.Projected.Sources, 1)
				projection := v.Projected.Sources[0].ServiceAccountToken
				require.NotNil(t, projection, "volume %q", volume)

				assert.Equal(t, audience, projection.Audience,
					"a token for the API server's own audience would be replayable as the Pod's ServiceAccount")
				require.NotNil(t, projection.ExpirationSeconds)
				assert.Equal(t, tokenExpirationSeconds, *projection.ExpirationSeconds)
				assert.Equal(t, tokenFileName, projection.Path)
			}
		})
	}
}

// identityMountsOf returns the volumes of c that are Runner identities.
func identityMountsOf(c corev1.Container) []corev1.VolumeMount {
	var out []corev1.VolumeMount
	for _, m := range c.VolumeMounts {
		if m.Name == cloneIdentityVolumeName || m.Name == reportIdentityVolumeName {
			out = append(out, m)
		}
	}
	return out
}

// The clone identity may fetch a GitHub credential; the report identity may
// only report. Repository code runs in the runner container, so it must
// mount the report identity alone and the clone identity must never be
// reachable from it, under either strategy. The provisioning containers
// run vendor images and need neither.
func TestBuildJob_EachContainerMountsOnlyItsOwnIdentity(t *testing.T) {
	for tool := range testSpecs {
		t.Run(tool, func(t *testing.T) {
			job, err := BuildJob(testProject(tool), testParams(tool))
			require.NoError(t, err)

			audienceMounted := func(c corev1.Container) []string {
				var audiences []string
				for _, m := range identityMountsOf(c) {
					assert.Equal(t, tokenMountPath, m.MountPath)
					assert.True(t, m.ReadOnly)
					audiences = append(audiences,
						identityVolumeOf(t, job, m.Name).Projected.Sources[0].ServiceAccountToken.Audience)
				}
				return audiences
			}

			assert.Equal(t, []string{CloneAudience}, audienceMounted(initContainerNamed(t, "clone", job)))
			assert.Equal(t, []string{ReportAudience}, audienceMounted(mainContainer(t, job)))

			for _, c := range job.Spec.Template.Spec.InitContainers {
				if c.Name == "clone" {
					continue
				}
				assert.Empty(t, identityMountsOf(c), "provisioning container %q mounts no identity", c.Name)
			}
		})
	}
}

// The identities ride a field of the Pod spec turnip already writes, so
// a Project choosing its own ServiceAccount (Slice 13) changes nothing
// about how the Runner authenticates. This is the property to protect:
// any rule that makes the projection depend on the account name has
// reintroduced the coupling.
func TestBuildJob_IdentityProjectionIsIndependentOfServiceAccount(t *testing.T) {
	withDefault := testParams("helmfile")
	withDefault.ServiceAccount = ""
	chosen := testParams("helmfile")
	chosen.ServiceAccount = "project-chosen"

	a, err := BuildJob(testProject("helmfile"), withDefault)
	require.NoError(t, err)
	b, err := BuildJob(testProject("helmfile"), chosen)
	require.NoError(t, err)

	assert.Equal(t, a.Spec.Template.Spec.Volumes, b.Spec.Template.Spec.Volumes,
		"the identity that matters is the Pod's, not the account's")
	assert.Equal(t, "project-chosen", b.Spec.Template.Spec.ServiceAccountName)
}

func identityVolumeOf(t require.TestingT, job *batchv1.Job, name string) corev1.Volume {
	for _, v := range job.Spec.Template.Spec.Volumes {
		if v.Name == name {
			return v
		}
	}
	require.Failf(t, "no projected identity volume", "volume %q", name)
	return corev1.Volume{}
}

// Both containers that reach the Server need to prove who they are: the
// clone reports its own failures over the same authenticated stream the
// tool's container later uses, so the identity path is base environment
// rather than per-container. Both identities mount at the same path.
func TestBuildJob_IdentityPathReachesBothContainers(t *testing.T) {
	for tool := range testSpecs {
		t.Run(tool, func(t *testing.T) {
			job, err := BuildJob(testProject(tool), testParams(tool))
			require.NoError(t, err)

			want := tokenMountPath + "/" + tokenFileName
			assert.Equal(t, want, envMap(initContainerNamed(t, "clone", job))["TURNIP_TOKEN_FILE"])
			assert.Equal(t, want, envMap(mainContainer(t, job))["TURNIP_TOKEN_FILE"])
		})
	}
}

func TestBuildJob_RunnerTimeouts(t *testing.T) {
	params := testParams("helmfile")
	params.IdleTimeout = 10 * time.Minute
	params.Deadline = 2 * time.Hour
	job, err := BuildJob(testProject("helmfile"), params)
	require.NoError(t, err)

	require.NotNil(t, job.Spec.ActiveDeadlineSeconds)
	assert.EqualValues(t, 7200, *job.Spec.ActiveDeadlineSeconds)
	require.NotNil(t, job.Spec.Template.Spec.TerminationGracePeriodSeconds)
	assert.EqualValues(t, 60, *job.Spec.Template.Spec.TerminationGracePeriodSeconds)

	for _, c := range job.Spec.Template.Spec.InitContainers {
		assert.NotContains(t, envMap(c), "TURNIP_IDLE_TIMEOUT", "init container %s", c.Name)
	}
	var runner *corev1.Container
	for i := range job.Spec.Template.Spec.Containers {
		runner = &job.Spec.Template.Spec.Containers[i]
	}
	require.NotNil(t, runner)
	assert.Equal(t, "10m0s", envMap(*runner)["TURNIP_IDLE_TIMEOUT"])
}

func TestBuildJob_RunnerTimeoutsDefault(t *testing.T) {
	job, err := BuildJob(testProject("helmfile"), testParams("helmfile"))
	require.NoError(t, err)
	require.NotNil(t, job.Spec.ActiveDeadlineSeconds)
	assert.EqualValues(t, 4*3600, *job.Spec.ActiveDeadlineSeconds)
	assert.Equal(t, "30m0s", envMap(job.Spec.Template.Spec.Containers[0])["TURNIP_IDLE_TIMEOUT"])
}
