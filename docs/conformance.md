# Conformance

One HTTP-level suite holds m80 and floci's MicroVMs module to the same contract. It sends raw signed requests, with no SDK, so it checks the wire shapes every SDK generates from the model. Where the AWS docs are silent, it runs once against the real service and records the answer as a fixture, and the emulators implement to the fixture.

| Target | Purpose | Where it stands |
|--------|---------|-----------------|
| Real AWS | Records fixtures and checks the suite itself. Run by hand; needs an account and costs money | Recorded 2026-07-29, 07-30, 08-01 and 08-06 |
| m80 | The full suite: every operation, lifecycle path and error | 101 checks, 0 failures, 30/30 operations |
| floci module | The CloudFormation-sufficient subset | 26 checks at `-tier load-bearing` |

Each case records whether a behaviour is backed by a fixture or by the docs alone. Every run reports coverage against the operation inventory.

Every pull request runs the suite against a freshly built m80, so a divergence from a fixture fails the build.

[`conformance/README.md`](https://github.com/INTENTIUS/m80/blob/main/conformance/README.md) covers running it, recording fixtures, tiers and rejected fixtures. [`conformance/SUBSET-FLOCI.md`](https://github.com/INTENTIUS/m80/blob/main/conformance/SUBSET-FLOCI.md) covers the floci subset and why each case is in it.

KubeMicroVM's own UAT suite is a second check, through a real consumer. [Standing up KubeMicroVM](kubemicrovm.md#pass-matrix) has the harness and the pass matrix.
