# Division of labor with floci

[floci](https://github.com/floci-io/floci) is a general AWS emulator. Its MicroVMs module is a second implementation of the API, so CloudFormation can provision `AWS::Lambda::MicrovmImage` and `AWS::Lambda::NetworkConnector`.

| Concern | Home | Reason |
|---------|------|-----|
| Full-fidelity service emulation | m80 | A small standalone container, released on its own schedule |
| Those two resource types through CloudFormation | floci | CloudFormation emulation has to live with the CloudFormation engine. chant's `MicrovmApp` and the kit's image stack deploy through it |
| The conformance contract | shared suite | See [conformance](conformance.md) |

m80 needs nothing from floci, and emulates no S3, IAM or EC2: the operator calls only the MicroVMs, Lambda Core, STS and Service Quotas APIs. Role ARNs, S3 URIs and subnet ids are strings m80 stores without fetching. The adoption kit declares the prerequisites (S3 objects, IAM roles, subnets) in chant and validates them against floci. Both emulators use account `000000000000`, so ARNs from floci work in m80 unchanged.

## The boundary neither emulator crosses

The real service assumes the build role and fetches the S3 object itself, and assumes the connector operator role to have EC2 create ENIs. This happens inside AWS, with no request to intercept, so local validation stops there.

## What the floci module implements

The module covers what CloudFormation provisioning needs. The module provides image create, get and delete, enough build lifecycle for stacks to converge, and the connectors `MicrovmApp` emits for VPC egress. m80's suite exports a [`subset:floci`](https://github.com/INTENTIUS/m80/blob/main/conformance/SUBSET-FLOCI.md) tag for it, three scenarios and 26 steps run with `-tier load-bearing`, each needed by a CloudFormation behaviour.

The subset checks response members as well as status codes. KubeMicroVM detects drift by reading back what it wrote, so a service that does not echo `codeArtifact`, `buildRoleArn`, `baseImageArn`, `description` and `tags` makes it rewrite forever. A `latestActiveImageVersion` on an image still `CREATING` makes it launch a VM from a version that does not exist.

## Status

The MicroVMs module ships in the `floci/floci` image. On 2026-12-16, `floci/floci:2.7.0` passed the images and VMs scenarios of `subset:floci`. Four connector steps differed from their recorded fixtures. Notes for contributors to the module are in [`conformance/SUBSET-FLOCI.md`](https://github.com/INTENTIUS/m80/blob/main/conformance/SUBSET-FLOCI.md#building-the-floci-module).
