# Proposal

## Why

A Runner Pod has no CPU, memory or ephemeral-storage requests or
limits: `internal/jobs` sets no `resources` on any of its containers,
so every Runner is BestEffort. Three things follow:

- The scheduler places it as though it needs nothing, so a large plan
  can land on a node with no room for it.
- A cluster autoscaler never adds a node on its account, since it asks
  for nothing.
- Under node pressure it is the first Pod the kubelet evicts. Disk
  pressure included: the workspace (`/turnip/src`) is an `emptyDir` on
  the node's disk, where Terraform keeps its modules and providers, and
  the kubelet evicts first the Pods whose disk use most exceeds their
  ephemeral-storage request, which for a Runner with none is all of it.

An evicted Runner is not retried (`backoffLimit: 0`, by design, so a
mutating Operation never runs twice): its Operation fails, and the
plan or apply has to be run again.

The archived roadmap's Slice 39 (in
`changes/archive/2026-10-09-multi-iac-automation-platform/roadmap.md`)
holds the original analysis; this proposal brings it up to date with
the code as it is now.

## What Changes

- Every Runner Pod can be given CPU, memory and ephemeral-storage
  sizes, each set as a request **equal to its limit**. CPU and memory
  set together put the Pod in the Guaranteed QoS class, last in line
  for eviction, and what the scheduler reserves is what the Runner may
  use. A Runner is a CI job: bursting past its request buys a little
  speed, at the price of being evicted or OOM-killed on a node never
  sized for it.
- One value per resource, not a request and a limit: the premise is
  that they are equal, and two fields invite setting them apart.
- Two layers, as for the other Runner settings:

  | Layer | Form | Role |
  |---|---|---|
  | Server environment | `TURNIP_RUNNER_CPU`, `TURNIP_RUNNER_MEMORY`, `TURNIP_RUNNER_EPHEMERAL_STORAGE`, one Kubernetes quantity each | the operator's size for every Runner |
  | `turnip.yaml` | `runner.resources: {cpu, memory, ephemeralStorage}`, at the top level or on a Project | a repository, or one Project, that needs more (a large state refresh, many providers) or less |

  The Project's value wins, then the top level's, then the Server's,
  **per resource**: a Project that raises `memory` keeps the shared
  `cpu`, as `env` is merged per variable. A resource set at no level
  stays unset.
- **A repository's sizes are gated**: `runner.resources` becomes a
  `TURNIP_ALLOWED_OVERRIDES` path, so a Project whose effective
  `runner:` block sets any size (its own, or inherited from the top
  level) is refused until the operator permits it, as
  `runner.serviceAccount` is today. `turnip.yaml` is read from the pull
  request's head commit, and sizes grant cost (`cpu: 64` makes an
  autoscaler buy a node). The gate only permits or refuses: turnip
  holds no bounds of its own, and an operator who permits it sets the
  ceiling with a namespace `LimitRange`, which Kubernetes enforces at
  admission (decided 2026-12-04).
- **No default size**, in code or in the manifests, by decision: the
  right size depends on the tool, the size of the state and the
  cluster's nodes, and any number turnip picked would be wrong for most
  deployments while looking chosen. With nothing set, a Runner Pod is
  exactly what it is today.
- **Every container** of the Pod carries the same sizes: the init
  containers (`provision-<tool>` or `copy-runner`, then `clone`) and
  `runner`. Kubernetes counts a Pod's request as the larger of its
  biggest init container and its regular containers, and init
  containers never run beside `runner`, so this reserves nothing extra,
  and the QoS class needs it.
- **The start timeout becomes a Server setting**,
  `TURNIP_RUNNER_START_TIMEOUT`, 5 minutes by default. Sizes are what
  make an autoscaler add a node, and a Pod waiting for one stays
  Pending until it is ready; a slow scale-up, plus pulling the tool's
  image on a fresh node, can outlast today's fixed 5 minutes
  (`defaultStartTimeout`) and time out an Operation that would have run
  (decided 2026-12-04).
- **Validated where it is set**: a malformed quantity or duration in
  the Server's environment stops it at startup, naming the variable; a
  malformed quantity in `turnip.yaml` is reported on the pull request
  like any other configuration problem, never found when the API server
  rejects the Job.
- **The diagnostics name the size problem.** A Runner Pod the
  scheduler cannot place, and a Runner the kubelet evicts, read today
  as `Pod still Pending after 5 minutes` and `Pod evicted`. Both carry
  Kubernetes' own reason instead, so the author knows which size to
  change, and the start timeout is written as the configured duration,
  as the deadline already is (`stopped at its deadline of 4h0m0s`).
- Docs: both References gain their rows; the deployment guide explains
  why an autoscaled cluster needs sizes set and a longer start timeout,
  gives starting sizes per tool (marked as starting points, not
  defaults), and shows the `LimitRange` that caps what a permitted
  repository may ask for.

## What you'll see

A pull request whose `turnip.yaml` sets `memory: 2 GB` in Project
`web`'s `runner.resources` gets the invalid-configuration comment, its
code fence listing (exact wording settled in the specs):

```
config: web: runner.resources.memory: "2 GB" is not a Kubernetes quantity, such as 512Mi or 2Gi
```

A pull request whose `turnip.yaml` sizes Project `web`, on a Server
that does not permit it, has `web` refused before anything runs:

| | Today | After |
|---|---|---|
| `turnip/plan/web` check title | none: the size is not a field | `runner.resources is not permitted` |
| `web`'s row in the results comment | the plan runs | `Project "web" requested runner.resources, which this turnip deployment does not permit. Add "runner.resources" to TURNIP_ALLOWED_OVERRIDES on the Server to let turnip.yaml size its own Runners.` |

A size inherited from the top-level `runner:` block reads `Project
"web" inherits runner.resources from the top-level runner: block, which
this turnip deployment does not permit.`, followed by the same
instruction.

A plan whose size no node can satisfy fails at the start timeout, as
today, with the scheduler's message in its title:

| | `turnip/plan/web` check title |
|---|---|
| Before | `Job turnip-runner-x7k2p: Pod still Pending after 5 minutes` |
| After | `Job turnip-runner-x7k2p: Pod unschedulable after 5m0s (0/3 nodes are available: 3 Insufficient memory.)` |

Any other Runner still Pending at the start timeout reads `Pod still
Pending after 5m0s`, or after the duration the operator set.

A Runner whose workspace outgrows its ephemeral storage is evicted, and
the check says why:

| | `turnip/plan/web` check title |
|---|---|
| Before | `Job turnip-runner-x7k2p: Pod evicted` |
| After | `Job turnip-runner-x7k2p: Pod evicted (Pod ephemeral local storage usage exceeds the total limit of containers 10Gi.)` |

A Runner that runs out of memory reads `Job turnip-runner-x7k2p:
container runner terminated (OOMKilled)`, as today.

An operator running `kubectl describe pod` on a Runner sized for both
CPU and memory sees `QoS Class: Guaranteed`, where today it reads
`BestEffort`.

## Not in this change

- Bounds in turnip on what a permitted repository may ask for: a
  namespace `LimitRange` sets them, enforced by Kubernetes.
- Failing fast on an unschedulable Pod (the archived Slice 31's
  Decision 3): under an autoscaler a Pod is unschedulable until its
  node arrives, which this change makes common, so it keeps waiting for
  the start timeout and only its diagnostic changes.
  `runner-pod-placement` revisits it, since a node selector that
  matches no node is unschedulable for good.
- A request apart from its limit, and default sizes: decided against
  above.
- A size per operation (an apply larger than its plan): one size per
  Project, for every operation.
- Keeping a Runner from being evicted by a node drain or an autoscaler
  consolidating nodes: `runner-pod-disruption`, which builds on this.
- Moving the workspace off the node's disk: `runner-workspace-volume`,
  after which the ephemeral-storage size only has to cover the
  containers' own use.
- Extended resources (GPUs, hugepages): no tool turnip runs needs them.

## Capabilities

### New Capabilities

### Modified Capabilities
- `configuration`: `runner.resources` at both levels, merged per resource, its quantities validated
- `runner-job`: every container of a Runner Pod carries the resolved sizes, each request equal to its limit
- `runner-access`: `runner.resources` is an override path, and a Project's size is refused unless it is permitted
- `server`: the four new settings in the settings index (three sizes and the start timeout), validated at startup
- `operation-lifecycle`: the start deadline is `TURNIP_RUNNER_START_TIMEOUT` after dispatch, and the start timeout's and a stopped Runner's diagnostics carry Kubernetes' reason for an unschedulable or evicted Pod

## Impact

- `internal/config`: `RunnerSpec` gains `Resources`, with its rule in
  `runnerMergeRules` (`TestRunnerMergeRules_CoverEveryField` fails
  until it has one) and its validation beside `validateRunnerEnv`.
- `internal/orchestrator`: the four Server settings (`config.go`), the
  start timeout in place of `defaultStartTimeout` (`orchestrator.go`),
  the `runner.resources` override path and its refusal (beside
  `serviceaccount.go`), and the two diagnostics (`sweep.go`).
- `internal/jobs`: `OperationParams` carries the resolved sizes,
  `BuildJob` sets them on every container (`build.go`), and the Pod's
  scheduling and eviction reasons are read (`status.go`).
- Docs: `docs/using/turnip-yaml.md` and
  `docs/operating/server-settings.md` (tests check both References
  against the code), `docs/operating/runner-access.md` (the override
  path), `docs/operating/deployment.md`, and both troubleshooting pages,
  which state the start timeout as a fixed 5 minutes.

## Dependencies

- None to start. It extends the two-level `runner:` block and its
  merge table from the archived `runner-defaults` (Slice 43).
- `operation-scheduling` (proposal) also modifies `operation-lifecycle`'s
  "Start timeout and sweep" (its start deadline begins when a slot is
  taken), and `helmfile-hook-policy` (proposal) the `server` settings
  index. Whichever reaches its specs after this one names it in the
  roadmap's "Depends on" and writes its delta on this one's text.
- The planned `runner-pod-disruption` and `runner-workspace-volume`
  depend on it.
