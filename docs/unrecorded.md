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
| `endpoint-shell-token` | A shell token presented to the HTTP endpoint | extrapolate | Refused as a token that does not match. Recording it needs `SHELL_INGRESS` on the image |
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
| `build-pending-visible` | Whether a build's `PENDING` state is observable | follow-the-model | Goes through it for one build delay before `IN_PROGRESS`. Never sampled at a five-second poll; it is in `BuildState` and `MicrovmImageVersionState` |
| `x86-build-chipset` | `chipset` and `chipsetGeneration` on an `X86_64` build | reuse-recorded | `INTEL`, the model's x86 chipset, at the recorded Graviton generations `4` then `3`. No `INTEL` generation was ever recorded |
| `one-architecture-per-version` | `cpuConfigurations` naming two architectures | follow-the-guide | 400 `ValidationException` in m80's own words. The guide says each image version has a fixed architecture. One architecture named twice is one |
| `base-image-architecture` | An architecture the base image version does not support | follow-the-guide | 400 `ValidationException`, `The requested CPU architecture <arch> is not available for base MicroVM image <arn> version <v>`. The guide quotes the message with the end elided |
| `base-image-v3` | The managed catalog after the recording | follow-the-guide | Version 3, released 2026-11-11, is `AVAILABLE` and supports `ARM_64` and `X86_64`. The recorded versions 0 and 1 support `ARM_64` only. Versions 2 and 4 are left out |
| `image-constraints` | `CreateMicrovmImage` and `UpdateMicrovmImage` values outside the model's bounds | follow-the-model | 400 `ValidationException` for each trait on the request's shapes, in the constraint layer's recorded wording, after the recorded required-member and name failures. Hook timeouts run 1 to 60 seconds at run time and 1 to 3600 at build. Up to 100 environment variables are allowed, the model's limit; the guide still says 50. Their values are sensitive and never quoted |
| `image-request-echo` | What image and version responses report for members the request set | follow-the-model | Each comes back as sent. Unset, they answer as recorded: null, the managed `INTERNET_EGRESS` connector, `baseImageVersion` `"1.0"`. `kmsKeyIdentifier` appears only when sent. Versions answer `tags` null, as recorded; the image carries them |
| `image-client-token` | `CreateMicrovmImage` or `UpdateMicrovmImage` repeating a `clientToken` | follow-the-model | The image the first call made, as it stands now. No second image or version is made, and the other members are not compared |
| `base-image-version` | `baseImageVersion` on an image create or update | reuse-recorded | Both `"N"` and `"N.0"` name catalog version N, since the recording echoed `"1.0"` for version `"1"`. A version not in the catalog gets `Invalid base image version: <v>`, in the recorded form for an unknown base image ARN. When it is omitted the build uses the newest `AVAILABLE` version, as the guide says, and the response still reads `"1.0"` |
| `image-egress-arn` | An image `egressNetworkConnectors` entry that is not a connector ARN | reuse-recorded | 400 `Invalid network connector ARN: <value>`, in the recorded form for an unknown base image ARN. Whether the connector exists is not checked |
| `cpu-architecture-invalid` | A `cpuConfigurations` entry whose `architecture` is missing or outside the model's enum | extrapolate | `400 ValidationException` in the recorded enum-violation form, at `cpuConfigurations.N.member.architecture` (1-indexed), counted with the request's other member failures. The service's own wording for a list member was never recorded |
| `update-deleting-image` | `UpdateMicrovmImage` on an image that is `DELETING` | extrapolate | 400 `ValidationException`, `Cannot update MicroVM image in its current state: DELETING`, in the recorded form of a delete the image's state does not allow. Accepting it would turn a draining image `UPDATING` |
| `update-snapshot-cap` | `UpdateMicrovmImage` with the concurrent snapshot-create cap reached | extrapolate | Refused with the create path's throttle. An update mints a build as a create does, so it counts against the same cap |
| `version-delete-running-vms` | `DeleteMicrovmImageVersion` on a version VMs still run | reuse-recorded | 400 with the recorded image-delete message, `Cannot delete microvm image with running microvms.` Other versions of the image can still be deleted |
| `architecture-memory-pool` | `RunMicrovm` over an `-max-arm64-memory-mib` or `-max-x86-64-memory-mib` pool | reuse-recorded | The recorded `402` for the account's memory. A VM counts against the pool of the version it runs |
| `count-quota-message` | Going over `-max-images`, `-max-image-versions` or `-max-concurrent-image-builds` | extrapolate | The model's `402 ServiceQuotaExceededException` with null detail members, as recorded for memory, and a message naming the quota in the recorded message's form |
| `connector-count-limit` | `CreateNetworkConnector` over `-max-network-connectors` | follow-the-model | `400 NetworkConnectorLimitExceededException` with `Type` `User`, the model's error for this case, in place of the 402 quota error. The message is m80's |
| `list-default-page` | A List call with no `maxResults` | omit | Every item in one response. The service's default page size was never recorded |
| `list-bad-token` | A `nextToken` that is malformed, stale, or from a query with other filters | extrapolate | 400 `ValidationException` with m80's own message, `Invalid nextToken: …`. A `Marker` on `ListNetworkConnectors` gets that operation's modeled `InvalidParameterValueException` instead. The wording was never recorded |
| `list-bad-marker` | A bad `Marker` on `ListNetworkConnectors` | follow-the-model | `InvalidParameterValueException`, the error that operation's model lists; its `MaxItems` and `State` failures stay `ValidationException`, as the connector constraints are recorded |
| `list-name-filter` | `nameFilter` on `ListMicrovmImages` | follow-the-model | The model says images whose name contains the string. m80 matches the substring case-sensitively; case was never recorded |
| `list-vm-image-filter` | `imageIdentifier` and `imageVersion` on `ListMicrovms` | follow-the-model | VMs of that image (ARN or bare name) and exact version. An image that does not exist gives an empty list, not the not-found the model lists |

## Using this list

A test assertion that touches a row here tests m80's judgement. Avoid it, or record the real behaviour and delete the row. A new decision of this kind needs a row and a marker.
