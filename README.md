# m80

Check a KubeMicroVM deployment before it costs you anything.

The [KubeMicroVM](https://github.com/codriverlabs/KubeMicroVM) operator normally needs an EKS cluster and an AWS account that bills you. m80 is a local emulator of the AWS Lambda MicroVMs API, so the same operator, unmodified, runs on k3d on your laptop.

```sh
docker run --rm -p 4290:4290 ghcr.io/intentius/m80
```

It is one 8 MiB container. Point any AWS SDK at it with an endpoint override. The credentials need not be real.

Only the control plane is emulated. A MicroVM is a record with a state machine and a clock. Nothing fetches your artifact or runs it.

## Documentation

Read it at [intentius.github.io/m80](https://intentius.github.io/m80/), starting with [Using it](docs/using-it.md) or [Standing up KubeMicroVM](docs/kubemicrovm.md). Reference pages:

- [Scope](docs/scope.md)
- [When m80 has not seen it](docs/unrecorded.md)
- [API surface](docs/api-surface.md)
- [Lifecycle](docs/lifecycle.md)
- [Conformance](docs/conformance.md)
- [floci](docs/floci.md)

## Development

The build uses Go 1.27 and [just](https://github.com/casey/just), and `just check` runs what CI checks.

```sh
just image-check     # build the image, run the conformance suite against it
./scripts/smoke.sh   # walk the quick start against the container
```

CI runs both on every pull request.
