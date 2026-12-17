# Scope

## Emulated

The Lambda MicroVMs control plane, and the data-plane edges a client can observe.

| Area | Behaviour |
|------|----------|
| MicroVM images | Builds from an S3 reference for `ARM_64` and `X86_64`, versions, the managed base images, asynchronous delete |
| MicroVMs | Run, suspend, resume, terminate, idle and suspend timers, the eight-hour session cap |
| Tokens and endpoints | Per-VM tokens, checked on each VM's endpoint, which answers with a configurable stub and a state marker that survives suspend |
| Network connectors | VPC egress connectors, with subnets and security groups as opaque strings |
| Limits | Memory tiers, name patterns and lengths, connector bounds, token expiry and port grants, the account memory ceiling, the per-architecture memory pools and the count limits |
| `sts:GetCallerIdentity` | Off unless `-serve-sts`. Every other STS action answers 501 |
| Failure injection | Off unless `-enable-injection`. See [lifecycle](lifecycle.md#drift-levers) |

## Refused

| Not emulated | Reason |
|--------------|-----|
| Running guest code | m80 is a control plane, so there is no VM behind the stub |
| CloudFormation | Lives in floci with the CloudFormation engine. See [floci](floci.md) |
| Replica pools, classes, sidecar injection | These are KubeMicroVM constructs, above the service API |
| IAM evaluation | Roles and ARNs are accepted and echoed, never evaluated |
| Service Quotas | The operator works without it, as described below |
| STS beyond `GetCallerIdentity` | Anything needing `AssumeRole` wants a general AWS emulator |
| Real S3 | The image source reference is recorded, not fetched |
| Billing | Not wire behaviour |

## Out of scope

The model watch lists these as accepted differences (`conformance/accepted-drift.json`), so they stay visible.

| Not emulated | Reason |
|--------------|-----|
| Lambda Core's 16 runtime operations (`CreateRuntime` through `UpdateRuntimeVersion`, including the alias and version calls) | No MicroVM consumer calls them, and m80's Lambda Core surface is the network connectors |
| The `WebFunction` compute resource type | Belongs to the runtime operations above |
| `AccessDeniedException`, `InternalServerException`, `ThrottlingException` and `ValidationException` on `ListTags`, `TagResource` and `UntagResource` | The model lists them. Nothing makes m80 raise the first two, and the tag calls' own validation answers as recorded. Throttles come from [`-throttle-operations`](using-it.md#flags) only on the MicroVM operations |
| HTTP 429 from a VM's endpoint | The endpoint has no rate to exceed, and the guide's 429 is a client back-off hint |
| Region checks | Any Region is accepted and keeps its own state |
| Base image states `EXPIRING` and `EXPIRED` | In the docs, not the model |

### Where the docs and the model disagree

m80 follows the model.

| Subject | Docs | Model |
|---------|------|-------|
| Environment variables on an image | 50 | 100 |
| `maxIdleDurationSeconds` maximum | 28,800 | none |
| Failure state name | `CREATION_FAILED` | `CREATE_FAILED` |
| `terminationMessage` | present | absent |
| Deactivating an image version | `--state INACTIVE` | the field is `status` |

## What the operator calls

KubeMicroVM uses four AWS SDK clients and no others:

| Client | For | m80 |
|---|---|---|
| `lambdamicrovms` | everything the CRs do | 24 operations |
| `lambdacore` | network connectors | 6 operations |
| `sts` | the startup connectivity gate | `-serve-sts` |
| `servicequotas` | `QuotaDiscovery`, off by default | not emulated |

It has no S3, IAM, EC2 or CloudFormation client. Role ARNs, S3 URIs and subnet ids are strings it passes to the MicroVMs API, so m80 accepts them as opaque. AWS handles them internally, out of any emulator's reach ([floci](floci.md#the-boundary-neither-emulator-crosses)).

## Calls outside the MicroVMs API

m80 answers a call to another AWS service only when all of these hold:

1. A consumer cannot proceed without it, as KubeMicroVM cannot report ready until `sts:GetCallerIdentity` answers.
2. The answer is constant, needing no state or evaluation. `GetCallerIdentity` returns m80's own account.
3. It is one action, and every other action on that service answers 501.
4. This page lists it.

Anything else belongs to a general AWS emulator, reached through `AWS_ENDPOINT_URL`.

`servicequotas:GetServiceQuota` fails the rule, because its six quotas are account configuration, and the operator's quota discovery is off by default and falls back to configured values.

## Where the answers come from

Wire shapes come from AWS's service models for Lambda Microvms and Lambda Core, as botocore publishes them, and behaviour from the AWS docs and recordings of the live service ([API surface](api-surface.md#sources-of-truth)). When neither decides, m80 omits, reuses or refuses before it invents ([when m80 has not seen it](unrecorded.md)).
