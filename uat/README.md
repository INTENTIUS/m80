# KubeMicroVM UAT harness

Scripts that run KubeMicroVM's own Robot Framework UAT suite on k3d against m80, instead of against the live EKS cluster and real AWS account it was written for.

```sh
just uat-up                                    # k3d + cert-manager + m80 + operator
KUBEMICROVM=/path/to/KubeMicroVM just uat-run  # the suite
just uat-down
```

**The guide is [docs/kubemicrovm.md](../docs/kubemicrovm.md)** — prerequisites, what the stack is, every deviation from the upstream UAT and why, the pass matrix, and how to read a failure. It is on the docs site; this directory is just the scripts.

| File | What it is |
|---|---|
| `up.sh` | Brings the cluster and the whole stack up. Idempotent; re-running recreates the cluster |
| `run.sh` | Builds the runner image and runs the suite inside it |
| `Dockerfile` | The runner: Robot Framework, `kubectl`, the `microvm` CLI, the AWS CLI. The CLI is `uat/microvm-linux-<arch>` when that file exists, otherwise downloaded from the release `MICROVM_CLI_VERSION` names (default: the latest) |
| `matrix.py` | Turns a Robot `output.xml` into the pass matrix table |
| `test_interface.sh` | Checks the interface below, with no cluster |

Every default in `up.sh` and `run.sh` is an environment variable, listed at the top of each script.

## This directory is an interface

KubeMicroVM's release gate shallow-clones m80's `main` and runs these scripts with an m80 image it pins, v0.4.1 today. A change here reaches that gate when it merges, not when m80 releases. It relies on the following:

- `up.sh` takes no arguments and is configured by `M80_IMAGE`, `CHART_VERSION`, `REGION` and `MAX_ACCOUNT_MEMORY_MIB`.
- With `CHART_VERSION` unset, `up.sh` installs operator chart 1.0.12. Their Makefile unsets it on purpose, then replaces that install with the version under test.
- `up.sh` installs from the literal `oci://ghcr.io/codriverlabs/helm/kube-microvm-operator`, which their `helm` shim matches to substitute a local chart.
- `up.sh` names the cluster `m80-uat`, the namespace `kube-microvm` and the deployment `m80`.
- Every flag `up.sh` passes m80 by default is accepted by the oldest image they pin. m80 exits on a flag it does not know, so a newer flag is passed only when a variable that is off by default asks for it.
- `run.sh` passes extra arguments through to Robot Framework.
- `Dockerfile` builds with a `microvm-linux-<arch>` binary placed in `uat/`, and uses it in place of the download when it is there. Their patch script copies the binary in, then looks for the old `RUN curl` line to rewrite; finding none, it warns and leaves the Dockerfile alone, which is correct. It treats a Dockerfile that contains `COPY microvm-linux-` as already patched and then skips copying the binary, so the Dockerfile must not contain that text.

`./uat/test_interface.sh` checks each of these in a few seconds. It runs `up.sh` and `run.sh` against stubbed tools, and runs the default flags through the v0.4.1 image. It is part of `just check` and CI.
