# Standing up KubeMicroVM against m80

KubeMicroVM is a Kubernetes operator for AWS Lambda MicroVMs, normally run on EKS with Pod Identity against an account that bills you. This page runs the same operator, unmodified, on a local k3d cluster against m80. You see whether your MicroVM resources reconcile as you expect before they reach AWS, though not whether your code runs, because m80 runs nothing ([scope](scope.md)).

You need docker, [k3d](https://k3d.io), kubectl, helm, and node with npm, which builds the k3d config from `uat/cluster/cluster.ts`. Running their UAT suite also needs a [KubeMicroVM](https://github.com/codriverlabs/KubeMicroVM) checkout. No AWS account or credentials are involved.

## Bring it up

```sh
git clone https://github.com/INTENTIUS/m80 && cd m80
just uat-up
```

This takes a few minutes, mostly for cert-manager. It ends with the operator's connectivity line:

```
stack up. operator health:
  AWS connectivity confirmed: account=000000000000
```

The operator has passed its startup gate and is talking to m80 when that line appears. Otherwise the script names the log to read.

The stack is k3d, m80, cert-manager, the unmodified operator from GHCR, and a runner container with Robot Framework, `kubectl`, the `microvm` CLI and the AWS CLI. `NS`, `M80_IMAGE`, `CHART_VERSION`, `REGION`, `MAX_ACCOUNT_MEMORY_MIB`, `M80_VM_ENDPOINTS` and `M80_INJECTION` override the defaults at the top of `uat/up.sh`.

## Try it

```sh
kubectl apply -f - <<'YAML'
apiVersion: lambda.aws.amazon.com/v1alpha1
kind: MicroVMImage
metadata: { name: hello, namespace: default }
spec:
  region: us-east-1
  baseImageArn: arn:aws:lambda:us-east-1:aws:microvm-image:al2023-1
  buildRoleArn: arn:aws:iam::000000000000:role/demo
  memorySizeMiB: 2048
  source: { s3Bucket: demo, s3Key: code.zip }
YAML

kubectl get microvmimage hello -o jsonpath='{.status.activeVersion}'   # 1.0
```

The bucket and key need not exist. They are flat fields. The CRD's strict decoding rejects a nested `source.s3.bucket`. Run a VM from the image.

```sh
kubectl apply -f - <<'YAML'
apiVersion: lambda.aws.amazon.com/v1alpha1
kind: MicroVM
metadata: { name: hello-vm, namespace: default }
spec:
  region: us-east-1
  imageRef: hello
  desiredState: Running
  autoResumeEnabled: true
  maxIdleDurationSeconds: 900
  suspendedDurationSeconds: 1800
YAML

kubectl get microvm hello-vm -o jsonpath='{.status.state}'      # Running
kubectl patch microvm hello-vm --type merge -p '{"spec":{"desiredState":"Suspended"}}'
```

`kubectl -n kube-microvm port-forward svc/m80 4291:4290` lets the AWS CLI see the same VM at `http://localhost:4291`.

Do not restart m80 under a live operator. m80 keeps state in memory, so after a restart every VM the operator knows returns `404`. The operator then never removes its finalizers, and the CRs need `kubectl patch` to delete. Recreate the cluster instead.

## Run their UAT suite

The pass matrix below uses the settings in `.github/workflows/uat.yml`: KubeMicroVM, its chart and its CLI at v1.0.19, VM endpoints on, and `EMULATED=true`.

```sh
export CHART_VERSION=1.0.19 MICROVM_CLI_VERSION=v1.0.19 M80_VM_ENDPOINTS=1
./uat/up.sh
KUBEMICROVM=/path/to/KubeMicroVM ./uat/run.sh --variable EMULATED:true
just uat-down
```

`/path/to/KubeMicroVM` is a checkout at the `v1.0.19` tag. `just uat-up` and `just uat-run` run the same scripts with the same variables. Add `M80_IMAGE=m80:candidate` to `up.sh` to test a local build, and it is imported into the cluster rather than pulled.

With no variables set, `up.sh` installs chart 1.0.12 with VM endpoints off. Run the v1.0.12 suite against it. It passes 52 of 63 cases. `INJ-08`, `AUTO-02`, `QS-07` and `MEM-07` fail there because they need VM endpoints.

Results land in `uat-results/`. `report.html` is the readable one and `uat/matrix.py` turns `output.xml` into the table below.

### VM endpoints in the suite

Some cases call `https://<uuid>.lambda-microvm.<region>.on.aws/` with a token from `microvm token --direct` and expect `"status":"ok"`. The name resolves publicly to AWS. Setting `M80_VM_ENDPOINTS=1` on both scripts keeps the call on m80. `up.sh` then starts m80 with `-vm-tls-addr :8443` on NodePort 30443, and with `-vm-stub-body` pointing at a ConfigMap holding `{"status":"ok"}`. `run.sh` starts a helper container, `m80-uat-endpoints`, on the k3d network. It answers DNS for those names with its own address and passes port 443 through to the NodePort. TLS ends at m80's self-signed certificate, which the suite's curl does not verify.

The variable is off by default because KubeMicroVM's own gate pins an m80 image older than `-vm-tls-addr`, and m80 exits on a flag it does not know. m80's CI turns it on.

## Failure drills

The suite tests the operator against an API that works. The drills test it against one that does not, using plain `MicroVMImage`, `MicroVMNetwork` and `MicroVM` resources in their own namespace.

```sh
M80_INJECTION=1 ./uat/up.sh     # starts m80 with -enable-injection
just uat-drills                 # or: just uat-drills break-it
```

| Drill | Asserts |
|---|---|
| `break-it` | A build armed through `/_m80/inject` reaches `MicroVMImage` `FAILED`, an unarmed image still builds, and a failed connector puts its reason code on `MicroVMNetwork` |
| `quota-refusal` | With `-max-account-memory-mib 4096`, a second 4096 MiB MicroVM is refused, and the operator's or m80's log names `ServiceQuotaExceeded` or the memory ceiling |

`quota-refusal` restarts m80, so it refuses to run while other KubeMicroVM resources exist. Run it on a fresh `up.sh`. It restores m80's flags afterwards. These drills came from `kubemicrovm-ops`, where they ran against its tier estates.

## What the harness sets up, and why

An operator installed some other way needs the same settings to run against m80.

| Setting | Reason |
|---|---|
| `AWS_MICROVM_ENDPOINT` points at m80 | All three of the operator's SDK clients honour it |
| `AWS_ENDPOINT_URL_STS` points at m80, started with `-serve-sts` | The operator's startup gate calls `sts:GetCallerIdentity`, which `AWS_MICROVM_ENDPOINT` does not reach. Without an answer, readiness never passes and every CR create fails with `no endpoints available` |
| Static `test`/`test` credentials and `AWS_EC2_METADATA_DISABLED=true`, instead of Pod Identity | m80 validates no signature, and the SDK would otherwise wait on IMDS |
| These variables are set with `kubectl set env` after install | Chart 1.0.12 templates only the variables it knows. Newer charts take `extraEnvs` |
| The account memory ceiling is raised | The suite runs more than two VMs at once, as [quotas](using-it.md#quotas-and-throttles) |
| cert-manager is installed first | The chart declares `Certificate` and `Issuer` resources and fails without their CRDs. The upstream UAT README does not mention it |
| The namespace carries `lambda.aws.amazon.com/manage-microvms=true` | The admission webhook rejects CRs without it. It is undocumented upstream |
| The suite runs in a container | The `microvm` CLI is released for `linux/amd64` and `linux/arm64` only |
| m80 is also the `m80-node` NodePort, and the runner's `AWS_ENDPOINT_URL` points there | The runner is a container, not a pod, so it cannot resolve cluster DNS. Without this, the drift cases cannot terminate a VM out of band and fail as "no drift detected". `microvm --direct` also follows `AWS_ENDPOINT_URL`, and talks to real AWS where it is unset |
| `ACCOUNT_ID` is `000000000000` | m80's account, so ARNs match what the operator reads back |

## Pass matrix

<!-- matrix:start -->
Recorded 2026-12-16 against KubeMicroVM v1.0.19's suite and operator chart 1.0.19, with VM endpoints on (`M80_VM_ENDPOINTS=1`) and `EMULATED=true`, as their own gate runs it. CI runs the suite against every pull request (`.github/workflows/uat.yml`) and fails the build if the result moves in either direction from this matrix and `uat/expected-failures.txt`.

**68 of 72 cases pass.** Three fail and one is skipped.

| | Suite | Passed |
|---|---|---|
| ⚠️ | 00 Cluster Setup | 6/7, 1 skipped |
| ✅ | 01 Quick Start | 9/9 |
| ✅ | 02 Rbac | 8/8 |
| ⚠️ | 03 Networking | 2/5 |
| ✅ | 04 Pod Token Injection | 9/9 |
| ✅ | 05 Replicaset | 6/6 |
| ✅ | 06 Microvm Class | 6/6 |
| ✅ | 07 Drift Autosuspend | 5/5 |
| ✅ | 08 Memory Sizing | 6/6 |
| ✅ | 11 Admission And Failed State | 9/9 |
| ✅ | 99 Final Cleanup | 2/2 |

### Why three fail

`NET-01`, `NET-02` and `NET-04` ask the VM to fetch a public URL and expect `"status":200`. m80 runs no guest code, so its endpoint returns the stub `{"status":"ok"}`. KubeMicroVM's own gate excludes these three against m80. None of the three is m80 answering differently from AWS.

`Pod Identity Association Exists` is skipped, because with `EMULATED=true` the suite knows there is no EKS cluster.

### Cases that pass on some runs

`uat/expected-failures.txt` lists five as flaky, and either outcome is accepted: `QS-07`, `MEM-07`, `RBAC-05`, `RBAC-06` and `Verify No Resources Remaining`.

`QS-07`, `MEM-07` and `RBAC-05` wait up to 60 seconds for the CR's `.status.endpointUrl`. The operator swaps the state and endpoint arguments when it records a run, so `endpointUrl` reads `PENDING` until the next reconcile about 60 seconds later. The case wins or loses by a second or two, against AWS too. `RBAC-06` reuses the pod from `RBAC-05`, and `Verify No Resources Remaining` fails when a case that lost the race leaves resources behind.

`INJ-08` and `AUTO-02` call VM endpoints and pass on every run with `M80_VM_ENDPOINTS=1`. `QS-07` and `MEM-07` call them too, and are flaky only because of the race.

<!-- matrix:end -->

## Reading a failure

If m80 answered differently from real AWS, file an m80 issue. If the case needs something no emulator can provide, such as internet access from inside a VM, it belongs in the matrix notes above.
