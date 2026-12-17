# When m80 has not seen it

Some requests are allowed by the service model and covered by no recording. This page is the rule m80 follows for them, and every place it applies.

## The rule

The first that applies wins.

1. A recording decides it.
2. The model decides it, through an enum member, a required field or a pinned status. `TERMINATING` was never sampled, but it is in `MicrovmState`, so m80 passes through it.
3. The developer guide decides it. Where it disagrees with the model, the model wins.
4. A rule seen in recordings decides it. A `PENDING` VM's endpoint answers like the others, because every recorded unavailable state answers the same way.
5. Otherwise, pick the answer that invents no data: omit an optional member, reuse a recorded string, or succeed idempotently instead of inventing an error type.
6. If every honest answer would invent data, refuse with 501 and say why. A modelled error would claim the service said no.

The aim is never to invent a value a consumer could branch on.

## Where it applies

Each row matches a `UNRECORDED: <id> — <disposition>` marker in the source, and `internal/unrecorded_test.go` fails if they disagree.

| Id | Situation | Disposition | What m80 does |
|----|-----------|-------------|----------------|
| `sts-other-actions` | Any STS action but `GetCallerIdentity` | refuse | 501 with a message saying m80 is a shim, not an STS emulator, and that the action will not be added by guessing |
| `terminating-visible` | Whether `TERMINATING` is observable | follow-the-model | Goes through it. Never sampled at a five-second poll; it is in the enum |
| `endpoint-pending-vm` | Calling a `PENDING` VM's endpoint | extrapolate | 502 with an empty body, as every recorded unavailable state answers |
| `endpoint-shell-token` | A shell token presented to the HTTP endpoint | extrapolate | Refused as a token that does not match. Recording it needs a VM run with `SHELL_INGRESS` |
| `endpoint-malformed-port` | What counts as a malformed port header or subprotocol | follow-the-guide | `400 Bad Request` in plain text, before the token is checked. Malformed: a port that is not plain decimal 1 to 65535, `X-aws-proxy-port` or `X-aws-proxy-auth` sent twice, a `lambda-microvms.port.N` or `lambda-microvms.authentication.<token>` subprotocol given twice or without `lambda-microvms`, any other subprotocol in that namespace, and a header token that differs from the subprotocol one. Subprotocols count on any request. The guide says only "an invalid port header or WebSocket subprotocol" |
| `endpoint-port-denied` | A port outside the token's `allowedPorts` | reuse-recorded | `403 Token authentication failed`, the recorded body for a token that does not authorize the request. The guide gives the 403; the body was never recorded |
| `endpoint-upstream-unreachable` | An app named by `-vm-upstream` that cannot be reached | extrapolate | 502 with an empty body, as every recorded unavailable VM answers |
| `shell-token-success` | `CreateMicrovmShellAuthToken` for a VM run with `SHELL_INGRESS` | follow-the-guide | `200` with `authToken` keyed `X-aws-proxy-auth`, as the HTTP token is. The guide documents the connector; no recording reached the success path. The HTTP endpoint refuses the token, and m80 serves no shell |
| `suspend-non-running` | Suspending a VM that is pending, suspending, suspended or terminating | safest-of-two | 200, idempotent. The model offers conflict types; inventing one would make a reconciler's retry an error |
| `cap-terminated-reason` | `stateReason` on a VM the idle or session cap ended | reuse-recorded | `"Success."`, the recorded string for a clean terminate. The service's own wording for a capped end was never recorded |
| `connector-update-reason` | `lastUpdateStatusReason` after an update that changed something | omit | Plain success, no reason member. Only the no-change wording was ever recorded |
| `idle-policy-required` | An `idlePolicy` missing members on `RunMicrovm` | follow-the-model | 400 `ValidationException` naming every missing member in one message: `maxIdleDurationSeconds`, `suspendedDurationSeconds`, `autoResumeEnabled`, in the model's required order. The model marks all three required. No fixture holds the combined refusal |
| `run-constraints` | `RunMicrovm` values outside the model's bounds | follow-the-model | 400 `ValidationException` for each trait on `RunMicrovmRequest`'s shapes: `idlePolicy.maxIdleDurationSeconds` at least 60, `suspendedDurationSeconds` at least 0, `maximumDurationInSeconds` 1 to 28800, string lengths and patterns on `imageVersion`, `executionRoleArn`, `kmsKeyIdentifier`, `runHookPayload` (4096, the trait, not the 16,384 its documentation gives) and `clientToken`, at most 10 connectors a direction. Every failure goes in one message in the constraint layer's recorded wording, ordered by the model's members |
| `run-missing-version` | `RunMicrovm` naming an `imageVersion` the image does not have, or has not built | reuse-recorded | 404 `ResourceNotFoundException` with the recorded `GetMicrovmImageVersion` message, `MicroVMImage not found for MicroVMImage: <image>, Version: <version>`. A missing image still gets the recorded `No active version found` message |
| `run-deleting-image` | `RunMicrovm` against an image that is `DELETING` | reuse-recorded | 404 with the recorded `No active version found for MicroVM image` message, as an image with nothing to run. A VM started then would outlive its image, and an image delete refuses while VMs run |
| `run-missing-connector` | `RunMicrovm` naming a network connector that does not exist, or is `DELETING` | reuse-recorded | 404 `ResourceNotFoundException`, `Network connector not found for: <arn>` as the recorded connector not-found words it, with this family's lowercase `message`, `resourceId` and `resourceType`. Service-managed connectors (`…:aws:network-connector:aws-network-connector:<NAME>`) are accepted under any name |
| `run-request-echo` | What `RunMicrovm` and `GetMicrovm` report for members the run set | follow-the-model | `executionRoleArn`, `kmsKeyIdentifier`, `maximumDurationInSeconds` and both connector lists come back as sent, and `maximumDurationInSeconds` is the session cap. Named connectors replace the managed default rather than joining it; `kmsKeyIdentifier` appears only when sent |
| `run-client-token` | `RunMicrovm` repeating a `clientToken` | follow-the-model | 200 with the VM the first call made, and no second VM. The model marks the member an idempotency token. A retry whose other members differ gets the same answer; what the service says to that was never seen |
| `connector-delete-in-use` | Deleting a network connector a VM still uses | follow-the-model | Deleted, as any other: the model's `DeleteNetworkConnector` documentation says VMs using it lose VPC egress immediately, so the service does not refuse. m80 logs a warning |
| `connector-elastic-ip-constraints` | An `ElasticIpConfiguration` with no `Type`, or one outside `None` and `ServiceManaged` | follow-the-model | 400 `ValidationException` in the constraint layer's wording for the other connector members, at `configuration.vpcEgressConfiguration.elasticIpConfiguration.type` |
| `connector-version-state` | The `State` of a connector version | extrapolate | The latest version has the connector's state. An earlier version is `ACTIVE` until the connector is deleting, because an update leaves the connector `ACTIVE` and existing workloads undisturbed |
| `connector-version-noop` | An update that changes nothing | follow-the-model | No new version; the response names the current one, as the model's `UpdateNetworkConnectorResponse.Version` says. A changed operator role is a change |
| `connector-versions-list` | `ListNetworkConnectorVersions` | follow-the-model | Pages and filters by `State` as `ListNetworkConnectors` does, oldest version first. A version-qualified identifier is `InvalidParameterValueException`, because the model asks for an unqualified one. The order was never recorded |
| `run-connector-not-active` | `RunMicrovm` naming a connector, or a pinned version, that is not `ACTIVE` | follow-the-guide | 409 `ConflictException` with the connector as `resourceId`. The developer guide requires `ACTIVE`; the model names no connector-specific error, and the message wording is m80's |
| `build-pending-visible` | Whether a build's `PENDING` state is observable | follow-the-model | Goes through it for one build delay before `IN_PROGRESS`. Never sampled at a five-second poll; it is in `BuildState` and `MicrovmImageVersionState` |
| `x86-build-chipset` | `chipset` and `chipsetGeneration` on an `X86_64` build | reuse-recorded | The recorded `ARM_64` pair with only `architecture` changed: `GRAVITON`, the only value in the model's `Chipset` enum, at generations `4` then `3`. A request naming several architectures gets a pair per architecture, in request order |
| `cpu-architecture-invalid` | A `cpuConfigurations` entry whose `architecture` is missing or outside the model's enum | extrapolate | `400 ValidationException` in the recorded enum-violation form, at `cpuConfigurations.N.member.architecture` (1-indexed), counted with the request's other member failures. The service's own wording for a list member was never recorded |
| `update-deleting-image` | `UpdateMicrovmImage` on an image that is `DELETING` | extrapolate | 400 `ValidationException`, `Cannot update MicroVM image in its current state: DELETING`, in the recorded form of a delete the image's state does not allow. Accepting it would turn a draining image `UPDATING` |
| `update-snapshot-cap` | `UpdateMicrovmImage` with the concurrent snapshot-create cap reached | extrapolate | Refused with the create path's throttle. An update mints a build as a create does, so it counts against the same cap |
| `version-delete-running-vms` | `DeleteMicrovmImageVersion` on a version VMs still run | reuse-recorded | 400 with the recorded image-delete message, `Cannot delete microvm image with running microvms.` Other versions of the image can still be deleted |
| `list-default-page` | A List call with no `maxResults` | omit | Every item in one response. The service's default page size was never recorded |
| `list-bad-token` | A `nextToken` that is malformed, stale, or from a query with other filters | extrapolate | 400 `ValidationException` with m80's own message, `Invalid nextToken: …`. A `Marker` on `ListNetworkConnectors` gets that operation's modeled `InvalidParameterValueException` instead. The wording was never recorded |
| `list-bad-marker` | A bad `Marker` on `ListNetworkConnectors` | follow-the-model | `InvalidParameterValueException`, the error that operation's model lists; its `MaxItems` and `State` failures stay `ValidationException`, as the connector constraints are recorded |
| `list-name-filter` | `nameFilter` on `ListMicrovmImages` | follow-the-model | The model says images whose name contains the string. m80 matches the substring case-sensitively; case was never recorded |
| `list-vm-image-filter` | `imageIdentifier` and `imageVersion` on `ListMicrovms` | follow-the-model | VMs of that image (ARN or bare name) and exact version. An image that does not exist gives an empty list, not the not-found the model lists |
| `injected-error-bodies` | `InsufficientCapacityException` on `RunMicrovm` and `ConflictException` on a token operation, armed through `/_m80/inject` | extrapolate | The model's status (500, 409) and members. The wording is m80's, and `ConflictException` names the VM as `resourceId` with type `MicroVM`. Without injection m80 never raises either: no source says what makes AWS do it |
| `throttle-aws-defaults` | The per-operation rates behind `-throttle-aws-defaults` | extrapolate | `RunMicrovm` 5, `ResumeMicrovm` 5, `SuspendMicrovm` 2, `TerminateMicrovm` 10, `GetMicrovm` 100, `CreateMicrovmAuthToken` 50, `CreateMicrovmShellAuthToken` 5 requests a second. They come from a third-party summary of the quotas page, not AWS, and are off unless asked for |

## Using this list

A test assertion that touches a row here tests m80's judgement. Avoid it, or record the real behaviour and delete the row. A new decision of this kind needs a row and a marker.
