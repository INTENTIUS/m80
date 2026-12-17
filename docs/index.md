# m80

Check a KubeMicroVM deployment before it costs you anything.

The [KubeMicroVM](https://github.com/codriverlabs/KubeMicroVM) operator normally needs an EKS cluster and an AWS account that bills you. m80 is a local emulator of the AWS Lambda MicroVMs API, so the same operator, unmodified, runs on k3d on your laptop.

```sh
docker run --rm -p 4290:4290 ghcr.io/intentius/m80
```

It is one 8 MiB container. Point any AWS SDK at it with an endpoint override. The credentials need not be real.

Only the control plane is emulated. A MicroVM is a record with a state machine and a clock. Nothing fetches your artifact or runs it.

## Status

m80 serves all 30 operations of the API. Every pull request runs the [conformance suite](conformance.md) against recordings from live AWS and runs [KubeMicroVM's own UAT suite](kubemicrovm.md#pass-matrix) against a fresh build.

## Pages

Start with [Using it](using-it.md), which has the flags and a prompt for your agent, or [Standing up KubeMicroVM](kubemicrovm.md). [Scope](scope.md) and [when m80 has not seen it](unrecorded.md) say what to trust. [API surface](api-surface.md) and [lifecycle](lifecycle.md) are the reference, and [floci](floci.md) covers CloudFormation.
