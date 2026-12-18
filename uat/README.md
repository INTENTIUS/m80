# KubeMicroVM UAT harness

These scripts run KubeMicroVM's Robot Framework UAT suite on k3d against m80, instead of on EKS against a real AWS account.

```sh
just uat-up                                    # k3d + cert-manager + m80 + operator
KUBEMICROVM=/path/to/KubeMicroVM just uat-run  # the suite
just uat-down
```

`M80_INJECTION=1 ./uat/up.sh` then `just uat-drills` runs the failure drills instead.

The guide, with the pass matrix, is [docs/kubemicrovm.md](../docs/kubemicrovm.md).

| File | Role |
|---|---|
| `up.sh` | Brings up the cluster and the stack, and re-running it recreates the cluster |
| `drills.sh` | Failure drills. `break-it` asserts an injected build failure reaches `MicroVMImage` as `FAILED` and an injected connector failure puts its reason code on `MicroVMNetwork`. `quota-refusal` lowers m80's memory ceiling and asserts the operator marks the MicroVM that does not fit `Failed`, with a condition and a `Warning` event naming the 402 quota refusal. `just uat-drills` needs `M80_INJECTION=1 ./uat/up.sh` |
| `run.sh` | Builds the runner image and runs the suite in it |
| `Dockerfile` | The runner: Robot Framework, `kubectl`, the `microvm` CLI, the AWS CLI. The CLI is `uat/microvm-linux-<arch>` if present, otherwise downloaded from the release `MICROVM_CLI_VERSION` names (default: the latest) |
| `matrix.py` | Turns a Robot `output.xml` into the pass matrix table |
| `test_interface.sh` | Checks the interface below, with no cluster |

## This directory is an interface

KubeMicroVM's release gate shallow-clones m80's `main` and runs these scripts with a pinned m80 image, v0.4.1 at present. A change here reaches that gate when it merges, not when m80 releases. The gate relies on these:

- `up.sh` takes no arguments and is configured by `M80_IMAGE`, `CHART_VERSION`, `REGION` and `MAX_ACCOUNT_MEMORY_MIB`.
- With `CHART_VERSION` unset, `up.sh` installs operator chart 1.0.12. Their Makefile unsets it on purpose, then replaces that install with the version under test.
- `up.sh` installs from the literal `oci://ghcr.io/codriverlabs/helm/kube-microvm-operator`, which their `helm` shim matches to substitute a local chart.
- `up.sh` names the cluster `m80-uat`, the namespace `kube-microvm` and the deployment `m80`.
- The oldest image they pin accepts every flag `up.sh` passes m80 by default. m80 exits on a flag it does not know, so a newer flag is passed only when a variable that is off by default asks for it.
- `run.sh` passes extra arguments through to Robot Framework.
- `Dockerfile` builds with a `microvm-linux-<arch>` binary placed in `uat/` and uses it instead of the download. Their patch script copies the binary in and looks for the old `RUN curl` line to rewrite. If it finds none, it warns and leaves the Dockerfile alone. It treats a Dockerfile containing `COPY microvm-linux-` as already patched and then skips copying the binary, so the Dockerfile must not contain that text.

`./uat/test_interface.sh` checks each of these in seconds, running the scripts against stubbed tools and the default flags through the v0.4.1 image. `just check` runs it.
