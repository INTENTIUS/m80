# When m80 has not seen it

Every wire shape in m80 comes from a recording against live AWS or from the service model. Some requests reach neither: the model permits them and no recording covers them. This page is the rule for what m80 does then, and the complete list of where it has had to.

It exists because the alternative is a consumer discovering the answer. An emulator that guesses is not the problem — an emulator that guesses *invisibly* is.

## The rule

In order. The first that applies, wins.

**1. A recording decides it.** Not negotiable and not interesting; it is what the conformance suite checks.

**2. The model decides it.** An enum member, a required field, a status the model pins. `TERMINATING` was never sampled at a five-second poll, and it is in `MicrovmState`, so m80 goes through it rather than jumping — the model is evidence, and a faster client than the recorder would see it.

**3. A recorded neighbour decides it, by a rule already observed.** Not "something similar looked like this". The endpoint answers a `PENDING` VM the way it answers every other unavailable VM, because *every unavailable state that was recorded* answers the same way — the rule is the observation, not the resemblance.

**4. Otherwise, prefer the answer that cannot invent data.** Ranked:

- Omit an optional member rather than invent its value.
- Reuse a recorded string rather than coin one.
- Be idempotent rather than invent an error type.

**5. If an honest answer would put invented data on the wire, refuse with 501 and say why.** Not the modelled error shape — a modelled error is m80 claiming the service said no. A 501 is m80 saying it does not know, which is a different and more useful statement.

**The rule behind the rule: never invent a value a consumer could branch on.** That is what [#42](https://github.com/INTENTIUS/m80/issues/42) punished. Omitting, refusing and being idempotent are all recoverable — a client that hits them learns something true. A wrong invented value is not recoverable, because a client builds on it.

## Where it has come up

Twenty-one places. Each is marked in the source with `UNRECORDED: <id> — <disposition>` at the line that decides, and `internal/unrecorded_test.go` fails if this table and those markers disagree.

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
| `x86-build-chipset` | `chipset` and `chipsetGeneration` on an `X86_64` build | reuse-recorded | The recorded `ARM_64` pair with only `architecture` changed: `GRAVITON`, the only value in the model's `Chipset` enum, at generations `4` then `3`. A request naming several architectures gets a pair per architecture, in request order |
| `cpu-architecture-invalid` | A `cpuConfigurations` entry whose `architecture` is missing or outside the model's enum | extrapolate | `400 ValidationException` in the recorded enum-violation form, at `cpuConfigurations.N.member.architecture` (1-indexed), counted with the request's other member failures. The service's own wording for a list member was never recorded |
| `update-deleting-image` | `UpdateMicrovmImage` on an image that is `DELETING` | extrapolate | 400 `ValidationException`, `Cannot update MicroVM image in its current state: DELETING`, in the recorded form of a delete the image's state does not allow. Accepting it would turn a draining image `UPDATING` |
| `update-snapshot-cap` | `UpdateMicrovmImage` with the concurrent snapshot-create cap reached | extrapolate | Refused with the create path's throttle. An update mints a build as a create does, so it counts against the same cap |
| `version-delete-running-vms` | `DeleteMicrovmImageVersion` on a version VMs still run | reuse-recorded | 400 with the recorded image-delete message, `Cannot delete microvm image with running microvms.` Other versions of the image can still be deleted |

## What to do with this list

If you are testing a consumer against m80 and your assertion touches a row here, that assertion is about m80's judgement rather than about AWS. Either avoid it, or record the real behaviour and delete the row — the second is strictly better and is how three of these got shorter already.

If you are adding an operation to m80 and find yourself about to decide one of these, add a row. A guess with a name and a reason is a debt; a guess without one is a defect waiting to be attributed to AWS.
