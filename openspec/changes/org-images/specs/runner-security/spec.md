## MODIFIED Requirements

### Requirement: Runner identity token
Every Runner Pod SHALL carry two Runner identities, each a Kubernetes ServiceAccount token projected in its own volume with an expiration of 10 minutes (rotated in place by the kubelet), mounted read-only at `/turnip/run/secrets/token` in its own container only, and named to the Runner by `TURNIP_TOKEN_FILE`:

| Runner identity | Container | Audience |
|---|---|---|
| clone identity | the clone init container | `turnip.sh/clone` |
| report identity | the `runner` container, which runs the tool | `turnip.sh` |

No other container SHALL mount either Runner identity. The Runner SHALL read the file afresh each time it opens a connection to the Server, so a rotation during an Operation does not interrupt it. The projection SHALL NOT modify any ServiceAccount object, so it holds whichever ServiceAccount the Pod runs as (see the `runner-access` capability). A Runner started without `TURNIP_TOKEN_FILE` SHALL exit naming it as a missing required variable.

#### Scenario: Token rotated mid-Operation
- **WHEN** an Operation runs longer than the Runner identity's lifetime and the kubelet rotates the file
- **THEN** the next stream the Runner opens presents the rotated Runner identity and is accepted

#### Scenario: Tool provisioning container has no token
- **WHEN** a Runner Job is built
- **THEN** the init container that copies a tool or the runner binary mounts neither Runner identity

#### Scenario: The tool container holds no clone identity
- **WHEN** a Runner Job is built
- **THEN** the `runner` container mounts only the report identity, and the clone identity is mounted only into the clone container

#### Scenario: An identity with the former audience
- **WHEN** a Runner presents a token whose audience is `turnip.ivan.vc`, as one created before an upgrade across this change does
- **THEN** the review reports neither Runner identity's audience and the call is refused with `Unauthenticated`

### Requirement: Every RPC is authenticated and bound to one Operation
The Server SHALL authenticate every Runner RPC, streaming and unary alike, before any handler acts on it. A caller SHALL present gRPC metadata with exactly one `authorization` value of the form `Bearer <token>`, carrying a Runner identity, and exactly one non-empty `turnip-operation-id` value. The Server SHALL validate the Runner identity with a Kubernetes `TokenReview` naming the audiences of both the clone identity and the report identity, SHALL require the review to report at least one of them and exactly one `authentication.kubernetes.io/pod-uid` extra, and SHALL admit the call only when that Pod uid equals the uid of the single Pod of the single Job labeled `turnip.sh/operation-id=<id>` in the Runner namespace (see the `server` capability). Pods SHALL be compared by uid, never by name. The Server SHALL record which Runner identity an admitted call presented. The result stream SHALL accept either Runner identity; a GitHub credential fetch SHALL require the clone identity. The Operation an admitted call writes to SHALL be the authenticated one; an Operation id inside the stream's start message SHALL be ignored, and a disagreeing one only logged as a warning. A Server with no authenticator configured SHALL refuse every call.

Refusals SHALL use these gRPC codes:

| Condition | Code | Server log |
|---|---|---|
| metadata missing, duplicated, not a bearer credential, or empty | `Unauthenticated` | warning `refusing rpc: malformed credential` |
| review failed or unauthenticated, neither Runner identity's audience reported, no pod-uid extra (clusters below Kubernetes 1.32), or not exactly one Job or Pod for the Operation | `Unauthenticated` | warning `refusing rpc: credential not accepted` |
| a valid Runner identity for a different Pod than the Operation's | `PermissionDenied` | error `refusing rpc: caller is not this operation's runner` |
| a GitHub credential fetch presenting the report identity | `PermissionDenied` | error `refusing rpc: credential fetch requires the clone identity` |

#### Scenario: Forged result from another Pod
- **WHEN** a Pod holding a valid report identity sends a result claiming Operation `op-a`, which runs on a different Pod
- **THEN** the stream is refused with `PermissionDenied`, nothing is recorded for `op-a`, and the Server logs `refusing rpc: caller is not this operation's runner` at error level

#### Scenario: Default ServiceAccount token presented
- **WHEN** a caller presents the Pod's default ServiceAccount token (audience of the API server) instead of a Runner identity
- **THEN** the review reports neither Runner identity's audience and the call is refused with `Unauthenticated`

#### Scenario: Cluster older than 1.32
- **WHEN** the API server's review carries no `authentication.kubernetes.io/pod-uid` extra
- **THEN** every Runner stream is refused with `Unauthenticated`, with an error saying turnip requires Kubernetes v1.32 or later, and no Operation reports a result

#### Scenario: Operation id known but no token
- **WHEN** a caller sends only `turnip-operation-id` with no `authorization`
- **THEN** the call is refused with `Unauthenticated`

#### Scenario: Tool container asks for a GitHub credential
- **WHEN** code in the `runner` container presents the report identity to fetch a GitHub credential for its own Operation
- **THEN** the call is refused with `PermissionDenied`, no GitHub credential is minted, and the Server logs `refusing rpc: credential fetch requires the clone identity` at error level

#### Scenario: Clone container reports a clone failure
- **WHEN** the clone container presents the clone identity on the result stream to report a failed clone
- **THEN** the stream is accepted and the failure is recorded for the Operation

### Requirement: Plaintext Runner channel
The Runner-to-Server gRPC channel, for both the operation stream and the GitHub credential fetch, SHALL be unencrypted. Authentication SHALL NOT depend on encryption: a captured Runner identity is limited to its own audience (`turnip.sh/clone` for the clone identity, `turnip.sh` for the report identity), expires within minutes, and is accepted for exactly one Operation. A captured report identity admits only writes to that Operation; a captured clone identity also admits fetching that Operation's GitHub credential until it expires. A captured GitHub credential is limited as stated under Clone credential scope. Plan and log output, the Runner identities and the GitHub credential SHALL be readable by anyone able to capture pod-to-pod traffic.

#### Scenario: Traffic capture
- **WHEN** an attacker with network position on the cluster captures a Runner's stream
- **THEN** they can read the Operation's output and the Runner identity presented, and that Runner identity is not accepted by the Kubernetes API for any other audience

#### Scenario: Captured clone identity
- **WHEN** an attacker captures the clone identity a clone container presents to fetch a GitHub credential
- **THEN** until it expires they can fetch a GitHub credential for that Operation, and for no other Operation
