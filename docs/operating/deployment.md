# Deploying turnip

> **For operators**: deploying and configuring the Server. End users: see
> [`turnip.yaml`](../using/turnip-yaml.md).

The manifests themselves live under [`deploy/`](../../deploy/) as a
Kustomize base plus environment-specific overlays. This guide covers
installing a real, versioned release; `deploy/overlays/kind/` (referenced
in [Local development](../development/README.md#local-development)) is a
separate, local-testing-only example, not something to copy as a
starting point for a real deployment.

## Prerequisites

1. **A Kubernetes cluster, v1.32 or later**: any cluster `kubectl apply
   -f` can reach.

   The version floor comes from how the Server identifies a Runner. Each
   Runner container presents a Runner identity, a ServiceAccount token
   projected with one of turnip's two audiences (the clone identity in
   the clone container, the report identity in the container that runs
   the tool; see
   [Runner access](runner-access.md#how-a-runner-gets-its-github-credential)),
   and the Server validates it with a `TokenReview`. What makes a Runner
   identity bind to *one* operation rather than merely prove "some
   Runner" is the `authentication.kubernetes.io/pod-uid` extra the API
   server reports alongside it. That extra exists from v1.29 but sits
   behind a feature gate until v1.32, and a gate turnip cannot detect
   from a response is not a version it can claim to support, because an
   older cluster simply answers without the extra, which is
   indistinguishable from a Runner identity that never carried one.
   turnip refuses such a stream rather than relaxing the check, so on a
   cluster below v1.32 no operation will ever report its result.
2. **Redis or Valkey, with persistence enabled**: turnip's own manifests
   deliberately don't include one (`deploy/base/kustomization.yaml` ships
   no `TURNIP_REDIS_ADDR` default at all): the Server is stateless, and
   its only state, every Lock and every recorded plan, lives in whichever
   Redis/Valkey instance you point it at. Bring your own (managed or
   self-hosted), but check two things before picking one:

   - **It must persist its data.** Redis without persistence loses
     everything it holds on a restart: every Lock a pull request holds,
     and every plan turnip has recorded for it, gone at once. A pull
     request that held a four-day-old plan has to plan again before it
     can apply, with nothing in the pull request itself hinting that
     happened. Turn on append-only file persistence or periodic
     snapshots, on a volume that survives the Redis Pod being recreated
     (not the Pod's own ephemeral storage); a managed service such as
     Amazon ElastiCache gives you this as a configuration option rather
     than something you set up yourself. Either way, the point is the
     same: **losing Redis's data is indistinguishable, from the pull
     request's side, from turnip forgetting every plan and lock it ever
     held**, so persistence is not an optimization, it's what keeps
     "planned" meaning something between now and when someone applies.
   - **It must be a single, non-clustered endpoint.** turnip connects to
     one address. A primary with optional replicas works (on Amazon
     ElastiCache, cluster mode disabled); a clustered Redis does not
     (ElastiCache cluster mode enabled), and its operations fail with
     `MOVED` errors. See
     [Troubleshooting](troubleshooting.md#redis-connection-and-startup-errors).
   - **Version.** Redis 5.0 or later (or Valkey), and 6.0 or later when
     the address carries a username, since a username needs ACLs.
   - **TLS and AUTH are supported, and recommended for anything outside
     the cluster.** `TURNIP_REDIS_ADDR` takes a bare `host:port` (no TLS,
     no AUTH), `redis://host:port` or `rediss://host:port` (TLS, with the
     certificate always verified); the password comes from
     `TURNIP_REDIS_PASSWORD_PATH` (a mounted Secret) or
     `TURNIP_REDIS_PASSWORD`, and a private CA from
     `TURNIP_REDIS_CA_PATH`. Every setting is in
     [Server settings](server-settings.md). A bare in-cluster
     `Deployment` plus `Service` works with the bare form (e.g.
     `TURNIP_REDIS_ADDR=redis.redis-ns.svc.cluster.local:6379`). A typo
     such as `redis://` for `rediss://` means plaintext, so after a
     deploy confirm `tls=true` in the startup line or `/readyz` (see
     [Verify your deployment](#verify-your-deployment)).
3. **Public HTTPS ingress for the webhook path**: turnip ships no
   Ingress, Gateway API resource, or LoadBalancer Service (`deploy/base`
   has only a plain `ClusterIP` one, `deploy/base/service.yaml`). GitHub
   needs to reach the Server's `/github/webhook` path over HTTPS (the root
   path returns 404), so you need your own
   Ingress/Gateway/LoadBalancer (whatever your cluster already uses)
   routing a real, publicly-resolvable hostname to the `turnip-server`
   Service's HTTP port (`8080` by default), plus DNS and a TLS
   certificate for that hostname. See
   [The GitHub App](github-app.md#webhook)'s Webhook URL section for the
   exact shape this feeds into (`https://<your-hostname>/github/webhook`).
   Route `/healthz` too if you want the public check in
   [Verify your deployment](#verify-your-deployment) to work.
4. **A GitHub App**, installed on whichever repositories should trigger
   turnip. You'll need its App ID, its private key (PEM), and a webhook
   secret you choose yourself. See [The GitHub App](github-app.md) for
   the exact permissions, webhook events, and how to generate the key.

## Installing turnip

### Pinning the images

turnip publishes two images, `ghcr.io/turnip-sh/turnip/server` and
`ghcr.io/turnip-sh/turnip/runner`, each for `linux/amd64` and
`linux/arm64`. There is no `latest` tag. You pin both to the same tag,
and the tag is one of:

| Tag | When it exists | Where to find it |
|---|---|---|
| a commit's full 40-character SHA | every push to `main` whose checks pass publishes it | the commit's page on [GitHub](https://github.com/turnip-sh/turnip/commits/main) (copy the full SHA, not the short one) |
| a version, `vX.Y.Z` | a release publishes it | the [releases page](https://github.com/turnip-sh/turnip/releases) |

The Server image is set in your Kustomize `images:` entry (or a Helmfile
release's `ImageTagTransformer`); the Runner image is the
`TURNIP_RUNNER_IMAGE` setting. The steps below show both.

The base's Deployment runs `ghcr.io/turnip-sh/turnip/server:pin-a-tag`.
`pin-a-tag` is a placeholder, not a tag that exists: applying the base
without replacing it fails to pull the image. The single-file install
below has the release's tag already in place for the Server, but you still
set `TURNIP_RUNNER_IMAGE` yourself.

### With Kustomize (recommended)

Rather than applying a static file and then patching in your
environment's values with follow-up `kubectl` commands, point your own
`kustomization.yaml` at turnip's released base and let Kustomize generate
everything (the Deployment, Service, RBAC, your config, and your
credentials Secret) as one consistent set, applied in one command.

**Step 1**: in a directory of your choice (ideally one you keep under
version control), reference turnip's base as a remote resource, pinned to
a release tag or a commit's full SHA (never an unpinned branch), so an
upgrade is a deliberate edit to this file, not something that happens
underneath you. Use the same tag for the base, the Server image and the
Runner image; the examples use a release, `vX.Y.Z`, and the commit form
follows them:

```yaml
# kustomization.yaml
namespace: turnip-system
resources:
  - github.com/turnip-sh/turnip//deploy/base?ref=vX.Y.Z
transformers:
  - github.com/turnip-sh/turnip//deploy/transformers/namespaces?ref=vX.Y.Z
```

The `namespace:` and `transformers:` lines are both required, even if you
keep the default name. Create the namespace before you apply
(`kubectl create namespace turnip-system`). Out of the box the Server and
its Runner Jobs share it; separating the Runner namespace is recommended
and adds a Role patch and one transformer line. See
[Choosing namespaces](#choosing-namespaces) below for both.

**Step 2**: pin your Server's own image (replacing the base's `pin-a-tag`, see [Pinning the images](#pinning-the-images)) to a version or a commit SHA, and three
ConfigMap values: the Redis address, the GitHub App's id and the Runner
image, which have no sane shared default (every environment's Redis and
GitHub App are different, and the Runner image is pinned to the same
tag as the Server). The base ships no ConfigMap, so you create
`turnip-server-config` with a generator, the way you create the Secret in
step 3:

```yaml
images:
  - name: ghcr.io/turnip-sh/turnip/server
    newTag: vX.Y.Z

configMapGenerator:
  - name: turnip-server-config
    literals:
      - TURNIP_REDIS_ADDR=<your-redis-host>:6379
      - TURNIP_GITHUB_APP_ID=<your-github-app-id>
      - TURNIP_RUNNER_IMAGE=ghcr.io/turnip-sh/turnip/runner:vX.Y.Z
```

To run the build of a commit on `main` rather than a release, write the
commit's full SHA in all three places (the base's `?ref=`, the Server's
`newTag` and `TURNIP_RUNNER_IMAGE`):

```yaml
resources:
  - github.com/turnip-sh/turnip//deploy/base?ref=<commit sha>
images:
  - name: ghcr.io/turnip-sh/turnip/server
    newTag: <commit sha>
# ...and in turnip-server-config:
#   TURNIP_RUNNER_IMAGE=ghcr.io/turnip-sh/turnip/runner:<commit sha>
```

Every setting goes in this ConfigMap; you never patch the Deployment for
one. Kustomize appends a hash of the contents to the generated name and
rewrites the Deployment's reference to match, so a changed value renames
the ConfigMap and rolls the Server by itself; there is no restart to run.

Every other setting either has a default in the Server or is optional;
[Server settings](server-settings.md) lists them all. Two of the optional ones are opt-ins the base
leaves deliberately unset, and each widens what a pull request can
choose: `TURNIP_ALLOWED_OVERRIDES` (letting `turnip.yaml` pick the
Runner's ServiceAccount or its submodule depth) and `TURNIP_ALLOWED_IMAGES`
(letting `uses:` name a tool image other than the built-in aliases, such
as one with a cloud CLI added). Add them to the same `literals:` only
after reading what each costs in [`SECURITY.md`](../../SECURITY.md).

#### Choosing namespaces

Out of the box, turnip uses one namespace, `turnip-system`. The Server
(its Deployment, Service and ServiceAccount), your `turnip-server-config`
ConfigMap and `turnip-server-secrets` Secret, the Server's Role and
RoleBinding, and the Runner Jobs all run there: the Server's Runner
namespace is the namespace of its Role, which is its own unless you
separate it. turnip does not create the namespace:

```sh
kubectl create namespace turnip-system
```

**Both lines in your `kustomization.yaml` are required**, even with the
default name:

- `namespace:` puts everything, including the Secret your
  `secretGenerator` makes, beside the Deployment. Without it, the Secret
  has no namespace and lands wherever `kubectl` points.
- The `namespaces` transformer points the subjects of the Server's
  RoleBinding and ClusterRoleBinding at the namespace its ServiceAccount
  ends up in. A `namespace:` in your kustomization moves every resource
  but leaves those subjects naming `turnip-system`, the base's namespace.
  With the default name that changes nothing, and the line is there so
  that renaming later is a one-word edit rather than a second step that
  is easy to miss. It reads no setting.

**Renaming the namespace.** Edit `namespace:`, create the new namespace,
and keep the `namespaces` line:

```yaml
namespace: ops
resources:
  - github.com/turnip-sh/turnip//deploy/base?ref=vX.Y.Z
transformers:
  - github.com/turnip-sh/turnip//deploy/transformers/namespaces?ref=vX.Y.Z
```

The Server, its Role and RoleBinding, and the Runner Jobs all move to
`ops`, and both bindings' subjects follow.

**Separating the Runner namespace (recommended).** A Runner runs a pull
request's code, and an operator often gives its ServiceAccount broad
rights in its own namespace. While Runners share the Server's namespace,
a Runner ServiceAccount granted `get` on Secrets or `exec` on Pods there
reaches the `turnip-server-secrets` Secret, which holds the GitHub App's
private key, and the Server Pod. With the Runners in a namespace of their
own, that namespace holds nothing of the Server's, and the same grants
reach neither. See
[Runner access](runner-access.md#grants-that-reach-the-github-credential)
for what a Runner's grants mean.

Separating adds one file and one line to your kustomization. The Runner
namespace is the namespace of the Server's Role, so you state it once, in
a patch of the Role, and list the `runner-namespace` transformer in place
of `namespaces`. Both go under `transformers:`, not `patches:`: a
kustomization's patches run before its `namespace:`, which would move the
Role back, while transformers run after it.

```yaml
# kustomization.yaml
namespace: ops
resources:
  - github.com/turnip-sh/turnip//deploy/base?ref=vX.Y.Z
transformers:
  - runner-role-namespace.yaml
  - github.com/turnip-sh/turnip//deploy/transformers/runner-namespace?ref=vX.Y.Z
# ...the configMapGenerator and secretGenerator of steps 2 and 3
```

```yaml
# runner-role-namespace.yaml
apiVersion: builtin
kind: PatchTransformer
metadata:
  name: runner-role-namespace
target:
  kind: Role
  name: turnip-server
patch: |-
  - op: replace
    path: /metadata/namespace
    value: ops-runners
```

Create the Runner namespace before you apply. turnip does not create it:
it is where you attach your own policies, quotas and cloud identity
bindings, and its lifetime should not be tied to turnip's manifests.

```sh
kubectl create namespace ops-runners
```

`runner-namespace` does what `namespaces` does and also copies the Role's
namespace to the RoleBinding and to the Server's `TURNIP_RUNNER_NAMESPACE`
variable, so the Server's permissions on Jobs and Pods are granted in the
Runner namespace and nowhere in its own, and it creates Jobs there. The
Runner's ServiceAccount and your repositories' Secrets go in the Runner
namespace too (see [Runner access](runner-access.md)). Any names work.

**A missing or wrong transformer line** builds without an error. The
first two cases below show up as a Forbidden error when the Server
creates its first Runner Job (see
[Troubleshooting](troubleshooting.md#forbidden-creating-a-runner-job)),
and the last raises no error at all:

- **A renamed `namespace:` with no transformer line.** Both bindings'
  subjects still name `turnip-system`, so the Server is forbidden from
  creating Runner Jobs, and from the token reviews that authenticate a
  Runner.
- **A separated Runner namespace with `namespaces` instead of
  `runner-namespace`.** The patch moves the Role, but the RoleBinding
  and the Server's `TURNIP_RUNNER_NAMESPACE` stay in the Server
  namespace, so the Server tries to create Jobs in its own namespace and
  is forbidden there.
- **The Role patch listed under `patches:`.** `namespace:` runs after
  it and moves the Role back to the Server namespace, with the
  RoleBinding and `TURNIP_RUNNER_NAMESPACE` following it: Runner Jobs
  silently run beside the Server (see
  [Troubleshooting](troubleshooting.md#runner-jobs-run-in-the-server-namespace)).
  List the patch under `transformers:`.

**The Runner's address follows the Server namespace.** The Deployment
sets `TURNIP_RUNNER_SERVER_ADDR` from the Pod's own namespace
(`turnip-server.<namespace>.svc:9090`, using the Downward API), so
renaming the Server namespace needs no edit. The Deployment's `env` wins
over the ConfigMap, so a `TURNIP_RUNNER_SERVER_ADDR` or
`TURNIP_RUNNER_NAMESPACE` in the ConfigMap is ignored; the Runner
namespace is set only through the Role, as above. To point Runners somewhere
else, patch the `TURNIP_RUNNER_SERVER_ADDR` entry in the Deployment's
`env`. The Server logs the address at startup (`runner_server_addr`), and
the Runner namespace it resolved (`runner_namespace`).

**Step 3**: generate the `turnip-server-secrets` Secret from local files. It
holds all of the Server's secret material: the GitHub App's webhook secret
and private key (`webhook-secret` and `private-key`, both required) and,
if your Redis needs a password, a `redis-password` key. Use `files:`, not
`literals:`, so the actual secret material never has to appear inline in
this YAML at all (keep those files outside version control; if this
`kustomization.yaml` itself lives in a Git repo, add them to its
`.gitignore`):

```yaml
secretGenerator:
  - name: turnip-server-secrets
    files:
      - webhook-secret=./secrets/webhook-secret.txt
      - private-key=./secrets/private-key.pem
      - redis-password=./secrets/redis-password.txt # optional
```

The base mounts the whole Secret, read-only, at `/etc/turnip/secrets`, so
any key you add is a file there. To use the Redis password, add
`TURNIP_REDIS_PASSWORD_PATH=/etc/turnip/secrets/redis-password` to the
`literals:` of the step 2 `configMapGenerator`. A further secret is a
new key in the Secret and a line in the ConfigMap, never a patch. The
Secret is the Server's alone: every key in it is readable by the Server's
container.

**Step 4**: deploy. Kustomize's generators mean the Deployment's
existing `secretKeyRef`, volume and `configMapRef` names are automatically
rewritten to match what gets generated, so there's nothing left to patch
by hand:

```sh
kubectl apply -k .
```

Both generated names carry a hash, so changing a setting or a secret and
applying again renames the object and rolls the Server by itself.

### Installing with Helmfile

Helmfile installs `deploy/base` as one release and applies the release's
`transformers:` to the rendered base, in a second pass. The base ships
neither the ConfigMap nor the Secret, so each is a release of its own,
under the fixed names `turnip-server-config` and `turnip-server-secrets`
that the Deployment references; the `turnip` release `needs` both. The
`chart:` uses Helmfile's `git::` form (`<repository>.git@<path>?ref=<tag>`),
not Kustomize's `//` remote base syntax, which Helmfile rejects. Pin it to
a real release tag, as with Kustomize. Helmfile renders a Kustomize
directory through chartify, which needs `kustomize` or `kubectl` on
`PATH`.

Name the file `helmfile.yaml.gotmpl`: the Secret release reads its values
with `requiredEnv`, and Helmfile v1 renders templates only in a file with
the `.gotmpl` extension. A plain `helmfile.yaml` fails to parse.

```yaml
# helmfile.yaml.gotmpl
repositories:
  - name: incubator
    url: https://charts.helm.sh/incubator

releases:
  - name: turnip-config
    namespace: turnip-system
    chart: incubator/raw
    values:
      - resources:
          - apiVersion: v1
            kind: ConfigMap
            metadata:
              name: turnip-server-config
            data:
              TURNIP_REDIS_ADDR: <your-redis-host>:6379
              TURNIP_GITHUB_APP_ID: "<your-github-app-id>"
              TURNIP_RUNNER_IMAGE: ghcr.io/turnip-sh/turnip/runner:vX.Y.Z
              TURNIP_REDIS_PASSWORD_PATH: /etc/turnip/secrets/redis-password

  - name: turnip-secrets
    namespace: turnip-system
    chart: incubator/raw
    values:
      - resources:
          - apiVersion: v1
            kind: Secret
            metadata:
              name: turnip-server-secrets
            stringData:
              webhook-secret: {{ requiredEnv "TURNIP_WEBHOOK_SECRET" | quote }}
              private-key: {{ requiredEnv "TURNIP_PRIVATE_KEY" | quote }}
              redis-password: {{ requiredEnv "TURNIP_REDIS_PASSWORD" | quote }}

  - name: turnip
    namespace: turnip-system
    chart: git::https://github.com/turnip-sh/turnip.git@deploy/base?ref=vX.Y.Z
    needs:
      - turnip-system/turnip-config
      - turnip-system/turnip-secrets
    transformers:
      - apiVersion: builtin
        kind: ImageTagTransformer
        metadata:
          name: server-image
        imageTag:
          name: ghcr.io/turnip-sh/turnip/server
          newTag: vX.Y.Z
      # Only when separating the Runner namespace (see Choosing
      # namespaces): the Role's namespace, then the contents of
      # deploy/transformers/runner-namespace/runner-namespace.yaml, inline.
      - apiVersion: builtin
        kind: PatchTransformer
        metadata:
          name: runner-role-namespace
        target:
          kind: Role
          name: turnip-server
        patch: |-
          - op: replace
            path: /metadata/namespace
            value: turnip-runners
      - apiVersion: builtin
        kind: ReplacementTransformer
        metadata:
          name: turnip-runner-namespace
        replacements:
          - source:
              kind: Role
              name: turnip-server
              fieldPath: metadata.namespace
            targets:
              - select: {kind: RoleBinding, name: turnip-server}
                fieldPaths: [metadata.namespace]
              - select:
                  kind: Deployment
                  name: turnip-server
                fieldPaths:
                  - spec.template.spec.containers.[name=server].env.[name=TURNIP_RUNNER_NAMESPACE].value
```

The image transformer chooses the Server image, and the ConfigMap release
holds every setting. Nothing patches the Deployment. Drop the last two
transformers to keep Runners in the Server namespace, and drop
`TURNIP_REDIS_PASSWORD_PATH` and the `redis-password` key if Redis has no
password. Create the namespaces before you sync. The Secret release can
instead be your secrets manager's operator, or an object applied directly,
as long as it is named `turnip-server-secrets` in the Server namespace
with the keys from [Kustomize step 3](#with-kustomize-recommended).

Nothing restarts the Server when a setting or the Secret changes. After
`helmfile apply`, run:

```sh
kubectl rollout restart deployment/turnip-server -n turnip-system
```

### Quick install (single file)

If you'd rather not write any Kustomize yourself, every
[GitHub Release](https://github.com/turnip-sh/turnip/releases) also ships a
single, already-rendered manifest, `turnip-install.yaml`, built by CI
from `deploy/overlays/release/` with that release's own image tag already
baked in:

```sh
kubectl apply -f https://github.com/turnip-sh/turnip/releases/download/vX.Y.Z/turnip-install.yaml

```

Unlike the Kustomize path above, this one *does* need follow-up
imperative commands: a single static file can't generate anything at
apply time, so the file carries neither the `turnip-server-config`
ConfigMap nor the `turnip-server-secrets` Secret, and you create both
afterward. The ConfigMap holds the three settings with no default, and the
Server is restarted to read them:

```sh
kubectl create namespace turnip-system

kubectl create configmap turnip-server-config -n turnip-system \
  --from-literal=TURNIP_REDIS_ADDR=<your-redis-host>:6379 \
  --from-literal=TURNIP_GITHUB_APP_ID=<your-github-app-id> \
  --from-literal=TURNIP_RUNNER_IMAGE=ghcr.io/turnip-sh/turnip/runner:vX.Y.Z

kubectl create secret generic turnip-server-secrets -n turnip-system \
  --from-literal=webhook-secret=<your-webhook-secret> \
  --from-file=private-key=<path-to-your-app-private-key.pem>

kubectl rollout restart deployment/turnip-server -n turnip-system
```

A Redis password is one more key, `--from-file=redis-password=<path>`, with
`--from-literal=TURNIP_REDIS_PASSWORD_PATH=/etc/turnip/secrets/redis-password`
on the ConfigMap. Nothing restarts the Server when either object changes:
to change a setting or the Secret later, recreate or patch it and run the
`rollout restart` again.

Create the namespace first; after that, the Pod won't come up `Ready`
until the settings and the Secret are in place, and it'll retry on its own
until then. The restart makes it read the settings you just created.

The single file uses one namespace, `turnip-system`, as `deploy/base`
does, and runs Runner Jobs beside the Server. Use the Kustomize path to
install under another name or to separate the Runner namespace, which is
recommended (see [Choosing namespaces](#choosing-namespaces)).

## Connecting to ElastiCache

For Amazon ElastiCache for Redis OSS or Valkey, with a replication group
that has **cluster mode disabled**:

1. Enable **in-transit encryption** and set an **AUTH token** (or a user
   with a password, which needs Redis 6.0 or later), and enable
   persistence as described under [Prerequisites](#prerequisites).
2. Store the token as the `redis-password` key of the `turnip-server-secrets`
   Secret (see [Kustomize step 3](#with-kustomize-recommended)), which the
   base mounts at `/etc/turnip/secrets`. Set `TURNIP_REDIS_PASSWORD_PATH`
   to `/etc/turnip/secrets/redis-password`. turnip re-reads the file for
   each new connection, so rotating the token (ElastiCache accepts the old
   and new together for a while) needs no restart once the mounted Secret
   updates.
3. Set `TURNIP_REDIS_ADDR` to the primary endpoint with the `rediss://`
   scheme, e.g. `rediss://<primary-endpoint>:6379`. ElastiCache's
   certificates chain to a public CA, so `TURNIP_REDIS_CA_PATH` is not
   needed. Do not put the token in the address: the Server refuses to
   start.
4. Deploy, run `kubectl rollout restart deployment/turnip-server` so the
   Server reads the new settings, and confirm the transport. The startup log has one line, and
   `/readyz` returns the same facts (never the token):

   ```text
   redis connected addr=<primary-endpoint>:6379 tls=true auth=password custom_ca=false
   ```

   ```json
   {"redis":{"addr":"<primary-endpoint>:6379","tls":true,"auth":"password","custom_ca":false}}
   ```

A new instance starts empty, so every open pull request plans again.

**ElastiCache Serverless is unverified.** AWS documents Serverless
caches as always cluster mode enabled, fronted by a single endpoint and a
proxy, and says clients must support cluster mode to connect to one.
turnip uses a single-node client, so whether it works against Serverless
is unverified. If you want to use it, test a plan and apply on a scratch
pull request first, and watch for `MOVED` errors. The tested path is a
node-based replication group with cluster mode disabled.

## Verify your deployment

The Server exposes `/healthz` (always 200 once the process is up) and
`/readyz` (200 only when it can currently reach Redis). Port-forward and
check both (add `-n turnip-system`, or your Server namespace, to every
`kubectl` command here):

```sh
kubectl port-forward -n turnip-system svc/turnip-server 8080:8080 &
curl -i localhost:8080/healthz   # expect: HTTP/1.1 200 OK
curl -i localhost:8080/readyz    # expect: HTTP/1.1 200 OK once Redis is reachable
```

The `/readyz` body is JSON naming how the Server reaches Redis
(`{"redis":{"addr":...,"tls":...,"auth":...,"custom_ca":...}}`), with no
credential. Check that `tls` is `true` if you expect an encrypted
connection; the same fields are logged once as `redis connected` after
the first successful ping.

A `503` from `/readyz` with a `200` from `/healthz` means the process is
up but can't currently reach Redis. Check `TURNIP_REDIS_ADDR` and that
your Redis is actually reachable from the cluster. If neither endpoint
responds at all, check the Server Pod:

- **A missing `turnip-server-secrets` Secret** (step 3 above): the container
  is never created, so there is nothing in `kubectl logs`. The Pod shows
  `CreateContainerConfigError`; `kubectl describe pod` (or
  `kubectl get events`) names the missing Secret.
- **A missing `TURNIP_REDIS_ADDR` or `TURNIP_GITHUB_APP_ID`**: the
  process starts and exits at once, and the Pod goes into
  `CrashLoopBackOff`. `kubectl logs` shows "missing required environment
  variable(s): ..." naming every one that is unset.

The port-forward check above only proves the Pod itself works; it says
nothing about the public ingress from Prerequisites #3. Confirm that
separately, from outside the cluster: `curl -i https://<your-hostname>/healthz`
should also return `200`. Once it does, go set the GitHub App's Webhook
URL to `https://<your-hostname>/github/webhook` and check **Active**
([The GitHub App](github-app.md#webhook)'s Webhook section); that's the
last piece needed for GitHub to actually start delivering events.

Then confirm a delivery arrived. The App's **Advanced** tab lists recent
deliveries with the response each got: GitHub's `ping`, if it sent one
when the webhook was set up, and otherwise the event from opening or
pushing to a pull request in the repository. Each should show `200`. A
`401` means the webhook secret the App sends does not match
`TURNIP_GITHUB_WEBHOOK_SECRET`; a `404` means the URL's path is not
`/github/webhook`.

### Upgrading across the images change

An Operation that is running while the Server is upgraded across the
change that moved the images to `ghcr.io/turnip-sh/turnip` and renamed
the labels and Runner audiences fails, and must be run again. Its Job carries the old labels and its
Runner's token carries the old audience, so the new Server neither
recognizes the Job nor accepts the token. Upgrade with nothing running:
wait for in-flight plans and applies to finish, then deploy.

### Upgrading an installation created before the webhook moved

turnip used to serve webhooks at the root path. If your GitHub App still
points at `https://<your-hostname>/`, its deliveries will start returning
404 as soon as you deploy a version with this change: the root path is no
longer served at all.

**There is no ordering that avoids a short gap.** Updating the App first
sends deliveries to a path the running Server does not yet serve; deploying
first leaves the App pointing at a path the new Server no longer serves.
Either way the window is however long the two steps are apart.

The gap is recoverable, so keep it short rather than trying to eliminate
it:

1. Deploy the new version.
2. Change the App's **Webhook URL** to
   `https://<your-hostname>/github/webhook`.
3. Redeliver anything that failed in between. GitHub keeps recent
   deliveries under the App's **Advanced** tab, each with a **Redeliver**
   button.

A delivery that 404s is not retried by GitHub on its own, so step 3 is how
a pull request that was opened mid-window gets its plan.

## What turnip asks of your cluster

Two grants, in `deploy/base`:

| Scope | Grant | Why |
|---|---|---|
| Namespaced (`Role`, in the Runner namespace: the Server's own unless you [separate it](#choosing-namespaces)) | `jobs` create/delete/get/list/watch, `pods` get/list | dispatching Runners, diagnosing ones that never start, and resolving which Pod belongs to which operation |
| Cluster (`ClusterRole`) | `tokenreviews` create | validating a Runner identity against turnip's two audiences (clone and report) |

Both are bound to the Server's ServiceAccount in the Server namespace.
Once the Runner namespace is separated, the Server holds no grant in its
own namespace.

The `tokenreviews` grant is turnip's only cluster-scoped ask, and it has
to be: `TokenReview` is a cluster-scoped API, so the permission to create
one cannot live in a namespaced Role. turnip ships its own narrow
`ClusterRole` rather than binding the conventional `system:auth-delegator`,
which also carries `subjectaccessreviews`; turnip asks the cluster *who
is this*, never *may they do X*.

## Runner-to-Server traffic is not encrypted

Runners report their logs and results to the Server over gRPC, and that
channel is **plaintext** today. Encryption is tracked separately and is
not part of the authentication described in
[Runner access](runner-access.md#how-a-runner-gets-its-github-credential).

What that does and doesn't mean:

- A Runner proves which Pod it is before it can write anything, so
  knowing an operation's id is no longer enough to forge a plan result or
  release a lock. That check does not depend on encryption.
- The Runner identity a Runner presents is scoped to one of turnip's two
  audiences, expires in minutes, and is accepted for exactly one
  operation. It is useless against the Kubernetes API or anything else.
  The report identity (the container that runs the tool) authorizes only
  writing that operation's result; the clone identity (the clone
  container) also authorizes fetching that operation's GitHub credential
  (see
  [Runner access](runner-access.md#how-a-runner-gets-its-github-credential)).
- Someone able to capture pod-to-pod traffic can read your plan and diff
  output, and can capture a Runner identity within its lifetime. A
  captured clone identity can be traded for the operation's GitHub
  credential until it expires, and the GitHub credential itself crosses
  the same channel when the clone fetches it. That requires network
  position on the cluster (node access or `CAP_NET_RAW`) rather than the
  ability to read a Pod spec.

If your cluster carries infrastructure detail you consider sensitive in
plan output, run turnip inside a service mesh that provides transport
encryption, or restrict who can attach to the pod network, until turnip
offers TLS of its own.

## Optional: the Grafana dashboard

`deploy/components/grafana-dashboard` packages turnip's Grafana dashboard
as a ConfigMap labeled `grafana_dashboard: "1"` (the convention most
Grafana operators auto-discover dashboards by). It isn't part of
`turnip-install.yaml`; apply it separately if you want it:

```sh
kubectl apply -k https://github.com/turnip-sh/turnip/deploy/components/grafana-dashboard?ref=vX.Y.Z
```

(Or, from a local clone: `kubectl apply -k deploy/components/grafana-dashboard`.)

## Scaling up

The Server is stateless and safe to run at more than one replica: all
state lives in Redis, so there's no coordination between replicas to
configure:

```sh
kubectl scale -n turnip-system deployment/turnip-server --replicas=3
```

No replica owns a pull request's work. What a trigger (an automatic
plan, or one comment with all its commands) still has to do is kept in
Redis, and it continues on whichever replica finishes its last step: the
replica a Runner reports to starts the comment's next command, or posts
the results comment. Replacing every replica while an apply runs,
including an apply that upgrades turnip itself, loses neither. See
[High-availability / multi-instance behavior](troubleshooting.md#high-availability--multi-instance-behavior)
for the one case that does lose a comment.

Operations that are running while you upgrade to the first version that
works this way (from one that did not) lose their results comment, once:
their checks and locks are still updated, so read the checks for what
they did. Upgrade when nothing is running to avoid it.

## Next

Once the Server is up and `/readyz` is green, add a `turnip.yaml` to a
repository the GitHub App is installed on; see
[`turnip.yaml`](../using/turnip-yaml.md) for its schema, and
[Pull requests](../using/pull-requests.md) for what happens once a PR
opens.
