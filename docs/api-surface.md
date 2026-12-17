# API surface

## Sources of truth

AWS publishes the API as service models in `aws/api-models-aws`. botocore carries the same models as `service-2.json`.

| Source | Use |
|--------|-----|
| botocore `lambda-microvms/2025-09-09` and `lambda-core/2026-04-30` | The operation inventory, `conformance/inventory.json`, is generated from them. `just model-watch` compares the two and fails on any difference that `conformance/accepted-drift.json` does not list |
| AWS API reference docs | Semantics and the error taxonomy |

When both are silent, a [recording](conformance.md) of the live service decides. If nothing was recorded, [the rule](unrecorded.md) does.

## Operations

`Lambda Microvms` (`apiVersion 2025-09-09`, rest-json) carries images, VMs and tokens. `Lambda Core` (`apiVersion 2026-04-30`, rest-json, URI prefix `/2026-04-04/`) carries network connectors. Tags use the classic Lambda tags API at `/2017-03-31/tags/`. Both services sign as `lambda`. m80 serves all three URI families on one port.

### Lambda Microvms — 24 operations

| Group | Operation | Route |
|-------|-----------|-------|
| VMs | `RunMicrovm` | `POST /2025-09-09/microvms` |
| | `GetMicrovm` | `GET /2025-09-09/microvms/{microvmIdentifier}` |
| | `ListMicrovms` | `GET /2025-09-09/microvms` |
| | `SuspendMicrovm` | `POST .../{microvmIdentifier}/suspend` |
| | `ResumeMicrovm` | `POST .../{microvmIdentifier}/resume` |
| | `TerminateMicrovm` | `DELETE /2025-09-09/microvms/{microvmIdentifier}` |
| Tokens | `CreateMicrovmAuthToken` | `POST .../{microvmIdentifier}/auth-token` |
| | `CreateMicrovmShellAuthToken` | `POST .../{microvmIdentifier}/shell-auth-token` |
| Images | `CreateMicrovmImage`, `GetMicrovmImage`, `ListMicrovmImages`, `DeleteMicrovmImage`, `UpdateMicrovmImage` | `/2025-09-09/microvm-images...` |
| Versions | `GetMicrovmImageVersion`, `ListMicrovmImageVersions`, `DeleteMicrovmImageVersion`, `UpdateMicrovmImageVersion` | `.../versions/{imageVersion}` |
| Builds | `GetMicrovmImageBuild`, `ListMicrovmImageBuilds` | `.../builds/{buildId}` |
| Managed images | `ListManagedMicrovmImages`, `ListManagedMicrovmImageVersions` | `/2025-09-09/managed-microvm-images...` |
| Tags | `TagResource`, `UntagResource`, `ListTags` | `/2017-03-31/tags/{Resource}` |

The shell token operation backs `microvm exec`.

### Lambda Core — 6 operations

`CreateNetworkConnector`, `GetNetworkConnector`, `ListNetworkConnectors`, `ListNetworkConnectorVersions`, `UpdateNetworkConnector` and `DeleteNetworkConnector`, under `/2026-04-04/network-connectors`.

## Recorded behaviour the model does not state

| Fact | Detail |
|------|--------|
| Image identifiers are ARNs | Image paths take the full image ARN, and a bare name gets `400 {"message":"Invalid ARN format: …"}`. Raw colons in the path are accepted |
| VM ids | `microvm-<uuid>`. VM routes take the id, not an ARN |
| `allowedPorts` union | `allPorts` targets `Unit`, so send `{"allPorts": {}}`. A boolean gets `400 {"Message":"Expected null"}` |
| Image delete is asynchronous | `200 {"imageIdentifier": …, "state": "DELETING"}`. The image stays listed until the delete completes, and a create reusing the name meanwhile gets `400 "already exists"` |
| Delete refused mid-build | While the first build runs: `400 {"message":"Cannot delete MicroVM image in its current state: …"}` |
| Delete refused while VMs run | `400 "Cannot delete microvm image with running microvms."` Terminate is asynchronous, so a delete right after it can still hit this |
| Version delete is asynchronous | An image delete while a version delete drains gets `400 "Cannot delete MicroVM image in its current state"`, and succeeds once it drains |
| Create response has extra members | `CreateMicrovmImage` returns `id`, `buildPhaseOverrides` and `roleConfiguration`, which neither model has |
| `UpdateMicrovmImage` (PUT) replaces in full | Omitting `baseImageArn` or `codeArtifact` gets per-member validation errors |
| Image update is asynchronous and rebuilds | The image goes through `UPDATING`, and a version PATCH meanwhile gets `409 "MicroVM Image is already in state: UPDATING"`. The rebuild adds version "2.0" |
| `idlePolicy` members are all required | `idlePolicy` is optional, but when present it needs `autoResumeEnabled`, `maxIdleDurationSeconds` and `suspendedDurationSeconds`. One `N validation errors detected` message names each missing one |
| Connector members the model marks optional are required | For `VPC_EGRESS`: `ClientToken` (`"ClientToken is a required field"`), `OperatorRole` (`"NetworkConnectorOperatorRole is required for VPC_EGRESS connector type"`), `NetworkProtocol` ("cannot be null or empty") and `AssociatedComputeResourceTypes`. chant's `MicrovmApp` sends all four |
| The operator role is checked at create | Connector creation assumes the role and calls EC2 at once. Without the documented ENI grants: `400 "Encountered unauthorized operation while calling EC2 due to invalid ConnectorOperatorRole permissions"` |
| Managed ingress connectors | `HTTP_INGRESS`, `SHELL_INGRESS` and `NO_INGRESS` are passed to `RunMicrovm` by ARN, `arn:aws:lambda:<region>:aws:network-connector:aws-network-connector:<NAME>`. The model has no list of them, but the developer guide does, and `HTTP_INGRESS` and `SHELL_INGRESS` can be combined |
| Defaults on running VMs | Managed `INTERNET_EGRESS` and `HTTP_INGRESS` connectors (the second also unmodelled), `maximumDurationInSeconds: 28800`, endpoint `<uuid>.lambda-microvm.<region>.on.aws`, and `stateReason: "Success."` once terminated |
| A suspended VM issues auth tokens | `200` with a token, so a client can get one before waking the VM by calling it |
| `ResourceNotFoundException` members | `resourceId` and `resourceType` are present and `null` on a missing VM |
| Resume skips `PENDING` | See [lifecycle](lifecycle.md#vms) |
| A second `TerminateMicrovm` is `200` | An empty object, like the first. Suspend and resume on a terminated VM get `400` |

## The VM endpoint

m80 answers a running VM's endpoint by `Host` header, or at `/_m80/vm/{microvmId}/`. It returns the stub body (`-vm-stub-body`), checks the token, and carries a state counter in the body and the `X-M80-State-Marker` header. [Using it](using-it.md#calling-a-vms-endpoint) shows the calls.

The token comes in `X-aws-proxy-auth`, or for a WebSocket client in the subprotocol `lambda-microvms.authentication.<token>` beside `lambda-microvms`. The port inside the VM comes from `X-aws-proxy-port`, then the subprotocol `lambda-microvms.port.<N>`, then 8080, as the developer guide orders them. The port the client reached m80 on plays no part. The live service gave these answers.

| Situation | Answer |
|---|---|
| No token, or one that cannot be parsed | `403 Request missing authentication` |
| A token for another VM, or a hostname naming no VM | `403 Token authentication failed` |
| No port named, token grants only 8080 | `200`: the request goes to 8080 |
| VM `SUSPENDED` with `autoResumeEnabled` | `200`, and `GetMicrovm` reads `RUNNING` straight after |
| VM `SUSPENDED` without it, or `TERMINATED` | `502` with an empty body |
| VM `RUNNING`, token good | `200` and whatever the image serves |

The developer guide adds two answers no recording holds yet. A port outside the token's `allowedPorts` gets `403 Token authentication failed`. A malformed port header or subprotocol gets `400 Bad Request`. The first recording sent no port header, so its `200` for an 8080-only token is the default port at work, not an unchecked grant.

Error bodies are plain text without a JSON envelope. A successful body is the image's own, so those fixtures are kept as `.image-owned-body` and checked by status only. The port rules, a `PENDING` VM and a shell token at the HTTP endpoint are unrecorded, as [when m80 has not seen it](unrecorded.md).

## Errors, throttles and quotas

The model names the error types (`AccessDeniedException`, `ConflictException`, `ResourceConflictException`, `ResourceNotFoundException`, `InvalidParameterValueException`, `ServiceQuotaExceededException`, `ThrottlingException`, `TooManyRequestsException`, `InternalServerException`, `ServiceException`) but not which operation returns which, or the status.

| Case | Answer |
|---|---|
| Mutating a terminated VM | `400 ValidationException`, not either modelled conflict type |
| Exceeding the account's memory | `402 ServiceQuotaExceededException`, `"The base maximum allocated memory limit has been reached for this account."` Six concurrent `RunMicrovm` calls at the 2048 MiB default tier ran two and rejected four, a ceiling near 4096 MiB |
| Quota error detail | `quotaCode`, `serviceCode`, `resourceId` and `resourceType` are all `null`. Only the message says which quota |
| Throttling | Never observed, because the memory ceiling fires first. None of the model's six `ThrottleReason` values appeared, `ConcurrentSnapshotCreateLimitExceeded` included |

m80 enforces the memory ceiling at 4096 MiB by default (`-max-account-memory-mib`). Terminating a VM frees its memory. Throttling follows the model alone and is off unless `-throttle-requests-per-interval` is set. Its shape depends on the service:

| Family | Error type | Reason member |
|---|---|---|
| Lambda Microvms (`/2025-09-09/`) | `ThrottlingException`, 429 | none. The model's `TooManyRequestsException` carries only `Type` and `message` |
| Lambda Core (`/2026-04-04/`) and tags (`/2017-03-31/`) | `TooManyRequestsException`, 429 | `Reason`, a `ThrottleReason` |

`CreateMicrovmImage` is in the MicroVM family, so `-max-concurrent-snapshot-creates` names `ConcurrentSnapshotCreateLimitExceeded` in the message.

## Tags

`TagResource`, `UntagResource` and `ListTags` take a whole ARN as one path segment at `/2017-03-31/tags/{Resource}`. Tag and untag answer `204` with an empty body. `ListTags` answers `200` with a `Tags` map, `{}` when there are none. Untag's `tagKeys` may repeat in the query string, as the SDK sends it, or be comma-separated. Tagging merges into the existing set, and untag is idempotent.

An image's tags appear in its own responses. VMs and connectors accept tags, but their recorded responses have no `tags` member, so m80 stores those tags without returning them.

## Network connectors

Create and Delete return `Arn`, `Name`, `Id`, `Configuration`, `OperatorRole`, `State`, `Version` and `VersionArn`. Get adds `LastModified` with the state and update status members. Update adds `LastModified` and the update status, without `StateReason`. Only the list shape, `NetworkConnectorSummary`, carries `Type`. m80 omits a member the recording lacks rather than sending `null`. A connector never updated has no `LastUpdateStatus`, and `ListNetworkConnectors` has no `NextMarker`.

A connector has versions. Create makes version 1, and each update that changes the configuration or operator role makes the next. An update that changes nothing returns the current version. An unqualified `Arn` means the latest version, and `…:network-connector:<id>:<n>` pins version `n`. `GetNetworkConnector` with a pinned ARN returns that version, with `VersionArn` and without `LatestVersion`. `ListNetworkConnectorVersions` takes an unqualified identifier and pages with `Marker` and `MaxItems`. `RunMicrovm` resolves a pinned ARN to its version, and answers 404 for a version that does not exist. A connector, or pinned version, that is not `ACTIVE` gets 409 `ConflictException`. `ElasticIpConfiguration` (`Type` `None` or `ServiceManaged`) is stored, returned by Get, and part of the version, so changing it makes a new one. List lengths come from the model's own limits: sixteen security groups, sixteen subnets.

| Kind | Error type | Body | Shape |
|---|---|---|---|
| Model constraint: list lengths, enum membership | `ValidationException` | lowercase `message` | `1 validation error detected: Value '[…]' at 'configuration.vpcEgressConfiguration.subnetIds' failed to satisfy constraint: Member must have length less than or equal to 16` |
| Service logic: the four required members the model marks optional | `InvalidParameterValueException` | lowercase `message` | prose, e.g. `ClientToken is a required field` |
| Not found | `ResourceNotFoundException` | capital `Message` | `Network connector not found for: arn:aws:lambda:…:network-connector:<id>` |

The service returns `ValidationException` though the Lambda Core model lists it for no connector operation. Its member path is camelCase, while wire members are PascalCase. Not-found echoes the ARN the service built from the identifier. Constraint errors come first and in full: seventeen subnets plus four missing members got only the `subnetIds` error.

The seven `NetworkConnectorStateReasonCode` values are also the `NetworkConnectorLastUpdateStatusReasonCode` values. m80 can [inject](lifecycle.md#drift-levers) them.

## Tokens

`CreateMicrovmAuthToken` returns `authToken`, a map keyed by header name. The recorded scheme has one key, `X-aws-proxy-auth`, whose value is a compact JWE: five parts, an empty encrypted-key segment (`alg: dir`), and a header with a `kid` UUID and `enc: A256GCM`. m80 mints that shape from random bytes and validates by lookup.

`expirationInMinutes` (at most 60) and `allowedPorts` are required. Each `allowedPorts` member is exactly one of `port`, `range` or `allPorts`. m80 checks the grant at issue and enforces it at the endpoint.

`CreateMicrovmShellAuthToken` succeeds for a VM run with the managed `SHELL_INGRESS` connector, alone or beside `HTTP_INGRESS`. Without it, the answer is the recorded `400 ValidationException`, "Shell access requires SHELL_INGRESS network connector to be configured on the MicroVM." `ALL_INGRESS` is accepted on `RunMicrovm` but grants no shell, since neither the model nor the developer guide names it. Its `expirationInMinutes` takes the HTTP token's bounds, 1 to 60. The shell token is refused at the HTTP endpoint, and m80 serves no shell. The endpoint of a VM whose ingress connectors name neither `HTTP_INGRESS` nor `ALL_INGRESS` refuses every token with `403`.

## Health and introspection

`/_m80/health` reports the implemented operations and the regions seen. `/_m80/vm/{microvmId}/` reaches a VM's endpoint, and `POST /_m80/inject` arms a failure when m80 runs with `-enable-injection`.

There is no clock endpoint. An HTTP client waits out delays, or starts m80 with a shorter `-build-delay`.
