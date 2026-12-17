# Scope

## Emulated

The Lambda MicroVMs control plane and the minimal data-plane edges a client can observe.

| Area | Behavior |
|------|----------|
| MicroVM images | Create from an S3 source reference, `ARM_64` and `X86_64` builds, build lifecycle with deterministic delay, base image catalog, versions, asynchronous delete |
| MicroVMs | Create from an image, run, suspend, resume, terminate, idle and suspend timers |
| State preservation | A suspended VM resumes with its prior state marker intact, the eight hour cap enforced on the injected clock |
| Tokens | Issue per-VM auth tokens, validate `X-aws-proxy-auth` on the VM endpoint |
| Endpoints | Each running VM exposes an HTTPS endpoint URL, m80 answers it with a configurable stub, enough for `curl` and readiness checks |
| Network connectors | CRUD for VPC egress connectors, subnet and security group references accepted as opaque strings, service limits enforced |
| `sts:GetCallerIdentity` | Off unless `-serve-sts`. A shim for consumers whose startup gate calls it, not an STS emulation: every other action answers 501. See [standing up KubeMicroVM](kubemicrovm.md) |
| Limits | The five memory tiers, name patterns and lengths, connector subnet and security-group bounds, token expiry and port grants, the recorded account memory ceiling |
| Failure injection | Off unless `-enable-injection`. `POST /_m80/inject` arms a build that settles `FAILED`, or a connector that settles `FAILED` with one of the seven reason codes — the failures real AWS will not produce on request. See [lifecycle](lifecycle.md#drift-levers) |

## Refused, on purpose

| Not emulated | Why |
|--------------|-----|
| Actually running guest code | m80 is control-plane. The endpoint stub is observable, not a VM. [mudflaps](https://github.com/INTENTIUS/mudflaps) — the same idea for the Fly.io Machines API — drew the same line and it held |
| CloudFormation | Lives in floci where the CFN engine is, see [floci.md](floci.md) |
| Replica pools, classes, sidecar injection | KubeMicroVM operator constructs, above the service API |
| IAM evaluation | Roles and ARNs are accepted and echoed, never evaluated |
| Service Quotas | The operator works without it. See [calls outside the MicroVMs API](#calls-outside-the-microvms-api) |
| STS beyond one action | `-serve-sts` answers `GetCallerIdentity` and refuses the rest. Anything needing `AssumeRole` wants a real AWS emulator |
| Real S3 | The image source reference is recorded, not fetched |
| Billing | Suspended-costs-nothing is a pricing fact, not wire behavior |

## Why the refusals are safe for the operator

KubeMicroVM depends on four AWS SDK clients and no others: `lambdamicrovms`, `lambdacore`, `sts` and `servicequotas`. There is no S3, IAM, EC2 or CloudFormation client anywhere in it. Role ARNs and S3 URIs are strings it hands to the MicroVMs API, so accepting them as opaque costs the operator nothing.

The work those strings cause — the service assuming the role, fetching the object, building the image, EC2 creating ENIs — happens inside AWS and is unreachable by any emulator. See [division of labor with floci](floci.md).

## Calls outside the MicroVMs API

m80 answers a call to another AWS service only when all four of these hold:

1. **A consumer cannot proceed without it.** KubeMicroVM's operator calls `sts:GetCallerIdentity` before it reports ready, so without an answer nothing else runs.
2. **The answer is constant and knowable.** `GetCallerIdentity` returns m80's own account. A call whose answer needs state, evaluation or a decision does not qualify.
3. **It is one action, and the rest of that service is refused.** Every other action on the protocol answers 501, saying m80 does not emulate that service.
4. **It is listed on this page**, both in what m80 emulates and in what it refuses.

A call that fails any of these belongs to a general AWS emulator, reached through `AWS_ENDPOINT_URL`, as the [KubeMicroVM harness](kubemicrovm.md) does for every other service.

Under this rule, `servicequotas:GetServiceQuota` is not served. The operator's quota discovery is off by default and falls back to configured values when the call fails, and the six quotas it reads are configuration rather than a constant fact about the account.

## When neither a recording nor the model decides

Some requests reach neither: the model permits them and nothing was ever recorded doing them. m80 has a stated rule for those, and a list of the twenty-one places it has had to use it — see [when m80 has not seen it](unrecorded.md). The short version is that m80 will omit, reuse or refuse before it invents, because a wrong invented value is the one kind of answer a consumer cannot recover from.

## Fidelity anchors

Wire shapes come from the AWS SDK service model. KubeMicroVM vendors the model JSON in `operator-aws-client/src/main/resources/codegen-resources/service-2.json`, and aws-sdk-go-v2 generates from the same source. Field parity with the generated Go client is the contract: the provider publishes that client continuously, so it is the wire-truth reference nothing hand-written can drift from.

Behavioral truth comes from the AWS docs and, where docs are silent, from probing the real service and recording the answer in the conformance suite. Silence in the docs is never license to invent.

## Non-goals that could become goals

GPU support, if AWS adds it. Multi-region behavior beyond a region field on every resource. Each waits for the real service to move first.
