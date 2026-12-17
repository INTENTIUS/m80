# Lifecycle

State strings are the real enums from the service model. The transitions between them come from recordings of the live service where one exists.

## Images

Three layers, each with its own state enum.

| Layer | Enum | Values |
|-------|------|--------|
| Image (the named resource) | `MicrovmImageState` | `CREATING`, `CREATED`, `CREATE_FAILED`, `UPDATING`, `UPDATED`, `UPDATE_FAILED`, `DELETING`, `DELETE_FAILED`, `DELETED` |
| Version (one build lineage) | `MicrovmImageVersionState` | `PENDING`, `IN_PROGRESS`, `SUCCESSFUL`, `FAILED`, `DELETING`, `DELETED`, `DELETE_FAILED` |
| Build (one attempt) | `BuildState` | `PENDING`, `IN_PROGRESS`, `SUCCESSFUL`, `FAILED` |

Versions also carry `MicrovmImageVersionStatus` (`ACTIVE`, `INACTIVE`), separate from build progress.

`cpuConfigurations` on create and update has one entry per architecture, `ARM_64` or `X86_64`, and the image and each version echo it. Without it the response has `cpuConfigurations: null` and the build is `ARM_64`. Each version has two builds per architecture, Graviton generations `4` then `3`. [When m80 has not seen it](unrecorded.md) covers invalid entries and `X86_64` builds.

Each build transition takes `-build-delay` (default `1s`) on the injected clock, which Go tests advance directly.

Image delete is asynchronous and refused mid-build. [API surface](api-surface.md#recorded-behaviour-the-model-does-not-state) has the responses. A rebuild mints a new version, earlier versions remain until deleted, and a version in use refuses deletion. Each build attempt is readable through `GetMicrovmImageBuild`.

## VMs

`MicrovmState`: `PENDING`, `RUNNING`, `SUSPENDING`, `SUSPENDED`, `TERMINATING`, `TERMINATED`. VM ids are `microvm-<uuid>`.

```
PENDING ──▶ RUNNING ──▶ SUSPENDING ──▶ SUSPENDED
               ▲                           │
               └───────── (resume) ◀───────┘
RUNNING | SUSPENDED ──▶ TERMINATING ──▶ TERMINATED
```

There is no `RESUMING` state, and resume does not pass back through `PENDING`. These sequences were recorded with a five-second poll, which caught `PENDING` on launch but not on resume. A briefer state may be missing.

| Transition | Observed |
|------------|----------|
| Launch | `PENDING` → `RUNNING` |
| Suspend | `RUNNING` → `SUSPENDED`, and once `RUNNING` → `SUSPENDING` → `SUSPENDED` |
| Resume | `SUSPENDED` → `RUNNING` |
| Terminate | `RUNNING` → `TERMINATED` |
| Build | `IN_PROGRESS` → `SUCCESSFUL` |

`TERMINATING` and a build's `PENDING` were never sampled. They are in the model's enums, so m80 passes through them on the injected clock.

| Behaviour | Rule |
|----------|------|
| Idle suspend | `maxIdleDurationSeconds` with no endpoint traffic moves `RUNNING` to `SUSPENDING` |
| Suspend cap | `suspendedDurationSeconds` in `SUSPENDED` moves the VM to `TERMINATING` |
| Session cap | `maximumDurationInSeconds` bounds total life in any state: eight hours when unset, at most eight hours when set |
| Resume | `SUSPENDED` back to `RUNNING` keeps the state marker, a counter clients read through the endpoint to check state survived |
| Terminate | `200 {}`, settling through `TERMINATING`. A second terminate on a `TERMINATED` VM also returns `200 {}`. Suspend or resume on a terminated VM returns `400 ValidationException` ("has been terminated and its state cannot be changed"), not either modelled conflict type |

## Network connectors

`NetworkConnectorState`: `PENDING`, `ACTIVE`, `INACTIVE`, `FAILED`, `DELETING`, `DELETE_FAILED`. The reason codes `InvalidSubnet`, `InvalidSecurityGroup`, `SubnetOutOfIPAddresses`, `InsufficientRolePermissions`, `Ec2RequestLimitExceeded`, `DisallowedByVpcEncryptionControl` and `InternalError` are shared by the state and the last-update status. m80 can inject any of them.

## Drift levers

Any client can cause drift with `SuspendMicrovm` or `TerminateMicrovm`. AWS will not fail a build or run a subnet out of addresses on request, so m80 has two levers for that.

- `images.Service.FailNextBuild` makes the next build of a named image settle `FAILED`.
- `connectors.Service.FailNext` makes the next connector of a given name settle `FAILED` with any of the seven reason codes.

Go tests call them directly. Over HTTP, `POST /_m80/inject` arms them when m80 runs with `-enable-injection`, and [using it](using-it.md#making-things-fail-on-purpose) has the calls.

- The build and connector levers are keyed by name, because they are armed before the resource exists and has an ARN. The capacity and token-conflict errors are keyed by operation.
- The response carries `"injected": true`. m80 never sets it on a state it reached by its own rules, so a test can tell the two apart.
- Without the flag the route answers 404 with a message naming the flag. The flag is required because nothing under `/_m80/` is signed, the same reason `-serve-sts` is off by default.
