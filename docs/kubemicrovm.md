# Standing up KubeMicroVM against m80

KubeMicroVM is a Kubernetes operator for AWS Lambda MicroVMs. Running it normally means an EKS cluster, Pod Identity, and a real AWS account that bills you. This page runs the same operator, unmodified, on a local k3d cluster against m80 instead.

Two things come out of that. You can check a MicroVM deployment reconciles the way you expect before any of it reaches AWS, which is the cheap half of finding out. And m80 gets tested through a real consumer's eyes rather than through its own fixtures.

What it will not tell you is whether your code runs. m80 emulates the control plane, so a MicroVM here is a record with a state machine; nothing fetches your artifact and nothing executes it. See [scope](scope.md).

## What you need first

| Tool | Why |
|---|---|
| docker | Everything runs in it, including the test runner |
| [k3d](https://k3d.io) | Creates the cluster |
| kubectl | The scripts drive the cluster with it |
| helm | cert-manager and the operator chart both install with it |
| node + npm | The cluster's shape is declared (`uat/cluster/cluster.ts`, a self-contained chant mini-project); the harness builds the k3d config from it. m80 itself stays a single Go binary — this is harness infrastructure, not m80's |
| A [KubeMicroVM](https://github.com/codriverlabs/KubeMicroVM) checkout | Only for running their UAT suite; not needed to bring the stack up |

The AWS CLI is not needed on the host. It ships inside the runner container.

Everything is pulled from public registries, so no AWS account and no credentials are involved at any point.

## Bring it up

```sh
git clone https://github.com/INTENTIUS/m80 && cd m80
just uat-up
```

That takes a few minutes, mostly cert-manager. It ends by printing the operator's connectivity line:

```
stack up. operator health:
  AWS connectivity confirmed: account=000000000000
```

Seeing that line means the operator has started, passed its startup gate, and is talking to the emulated stack. If it does not appear the script exits non-zero and tells you which log to read.

## Check it works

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

The bucket and key need not exist, because m80 records the reference without fetching it. Then run one:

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

To watch it from m80's side, `kubectl -n kube-microvm port-forward svc/m80 4291:4290` and point the AWS CLI at `http://localhost:4291`.

Note `source.s3Bucket` and `source.s3Key` as flat fields; a nested `source.s3.bucket` is rejected by the CRD's strict decoding.

From here `kubectl` works normally against the cluster. A MicroVM CR applied to the `default` namespace is reconciled by the operator, which calls m80, and `kubectl get microvm` shows it running.

## Run their UAT suite

The pass matrix below was recorded with the settings `.github/workflows/uat.yml` uses: KubeMicroVM checked out at v1.0.19, chart and CLI at v1.0.19, VM endpoints on, and `EMULATED=true`.

```sh
export CHART_VERSION=1.0.19 MICROVM_CLI_VERSION=v1.0.19 M80_VM_ENDPOINTS=1
./uat/up.sh
KUBEMICROVM=/path/to/KubeMicroVM ./uat/run.sh --variable EMULATED:true
just uat-down
```

`/path/to/KubeMicroVM` is a checkout at the `v1.0.19` tag. `just uat-up` and `just uat-run` run the same scripts, and the variables apply to them too. Add `M80_IMAGE=m80:candidate` to `up.sh` to test a local build.

With the plain defaults (`just uat-up`, then `KUBEMICROVM=/path/to/KubeMicroVM just uat-run`) the stack installs chart 1.0.12 and VM endpoints are off. Use the v1.0.12 suite with them. That run passes 52 of 63 cases: `INJ-08`, `AUTO-02`, `QS-07` and `MEM-07` fail because VM endpoints are not reachable without `M80_VM_ENDPOINTS=1`.

Results land in `uat-results/`, of which `report.html` is the readable one. `uat/matrix.py` turns `output.xml` into the table below.

The runner image takes the `microvm` CLI from `uat/microvm-linux-amd64` or `uat/microvm-linux-arm64` when the one for your architecture is there, so a CLI you built yourself is the one the suite runs. Otherwise it downloads the CLI from KubeMicroVM's latest release, or from the release `MICROVM_CLI_VERSION` names (`MICROVM_CLI_VERSION=v1.0.19 just uat-run`).

## Calling VM endpoints from the suite

Several cases call a MicroVM's own endpoint the way the service hands it out: `curl -sk https://<uuid>.lambda-microvm.<region>.on.aws/` with a token from `microvm token --direct`, expecting a body containing `"status":"ok"`. The call comes from the runner container, which sits on k3d's docker network and does not use cluster DNS, and the hostname resolves publicly to AWS. Run both scripts with `M80_VM_ENDPOINTS=1` to keep that call on m80:

```sh
M80_IMAGE=m80:candidate M80_VM_ENDPOINTS=1 ./uat/up.sh
M80_VM_ENDPOINTS=1 KUBEMICROVM=/path/to/KubeMicroVM ./uat/run.sh
```

- `up.sh` starts m80 with `-vm-tls-addr :8443`, exposed as NodePort 30443, and with `-vm-stub-body` pointing at a ConfigMap holding `{"status":"ok"}`.
- `run.sh` starts a helper container, `m80-uat-endpoints`, on the same network. It answers DNS for `lambda-microvm.<region>.on.aws` and every name under it with its own address and passes port 443 through to that NodePort. The runner uses it as its DNS server; docker's resolver still answers everything else. TLS ends at m80, which presents a self-signed certificate for the region's wildcard name, which the suite's curl accepts because it skips verification.
- `microvm token --direct` already reaches m80, because the runner's `AWS_ENDPOINT_URL` points at it.

The variable is off by default because `-vm-tls-addr` is newer than the m80 image KubeMicroVM's own gate pins, and m80 exits on a flag it does not know. m80's CI turns it on.

## What is running

| Piece | Why |
|---|---|
| k3d cluster | Stands in for EKS |
| m80 | Serves the MicroVMs API, and `sts:GetCallerIdentity` for the operator's startup gate |
| cert-manager | The operator's admission webhooks need it |
| KubeMicroVM operator | Installed from GHCR, unmodified |
| Runner container | Robot Framework, `kubectl`, the `microvm` CLI, the AWS CLI |

Two containers, m80 and the operator, plus cert-manager and k3d's own. m80 is 8 MiB.

m80 answers the one `sts:GetCallerIdentity` call the operator's startup gate makes directly, under `-serve-sts`, so the harness needs no separate AWS emulator. It is a shim rather than an emulation: every other STS action gets a 501 saying so.

The MicroVMs module in floci is not involved here either. It is a second implementation of the same API, for provisioning `AWS::Lambda::MicrovmImage` through CloudFormation, and the operator never takes the CloudFormation path.

Nor does this harness need the S3 bucket or the IAM build role to exist. m80 accepts both as opaque strings and fetches nothing, so every case here passes against a bucket that was never created. Validating the provisioning of those prerequisites is a real and separate job, and [docs/floci.md](floci.md) says which layer does it.

Every default is an environment variable — `NS`, `M80_IMAGE`, `CHART_VERSION`, `REGION`, `MAX_ACCOUNT_MEMORY_MIB`, `M80_VM_ENDPOINTS` — except the cluster itself, whose name and shape are declared in `uat/cluster/cluster.ts` and built into the config `k3d cluster create --config` consumes. Read the top of `uat/up.sh` for the current values.

To test a build of your own, `M80_IMAGE=m80:candidate ./uat/up.sh` — a locally built image is imported into the cluster rather than pulled.

## Deviations from the upstream UAT, and why

Each of these is a difference between this harness and the EKS run the suite was written for. They are worth reading before trusting a result, and several are worth fixing upstream.

**No Pod Identity.** Static `AWS_ACCESS_KEY_ID` and `AWS_SECRET_ACCESS_KEY` of `test`/`test` go on the operator instead. m80 reads the region out of the sigv4 credential scope and validates no signature, so the values are irrelevant as long as they exist. `AWS_EC2_METADATA_DISABLED=true` stops the SDK stalling on IMDS that is not there.

**The operator's startup gate calls STS.** `AwsConnectivityStartup` runs `sts:GetCallerIdentity` at boot, and `AWS_MICROVM_ENDPOINT` does not reach it. The operator now takes an endpoint for that client, so the harness sets `AWS_ENDPOINT_URL_STS` to m80, and m80 answers the one action under `-serve-sts`. Without an answer the health check reports `awsConnectivity: false` forever, readiness never passes, the webhook service gets no endpoints, and every CR create fails with `no endpoints available`.

**Credentials and the STS endpoint are set with `kubectl set env`.** Newer charts take extra variables through `extraEnvs`, but chart 1.0.12, which `up.sh` installs by default, templates only the keys it knows. `kubectl set env` after install works with both.

**cert-manager is a prerequisite** and nothing in the UAT README says so. The operator chart declares `Certificate` and `Issuer` resources, and the install fails outright without the CRDs.

**The namespace label is `lambda.aws.amazon.com/manage-microvms=true`.** Undocumented, and the admission webhook rejects CRs without it.

**The suite runs in a container, not on the host.** The `microvm` CLI is released for `linux/amd64` and `linux/arm64` only, so a macOS host cannot run the CLI-dependent cases at all. The runner container joins k3d's docker network and reaches the API server at its internal address.

**The runner cannot resolve cluster DNS.** It is a container on that network rather than a pod, so `*.svc.cluster.local` does not resolve for it. Anything the suite drives with the AWS CLI, which is how the drift cases terminate a MicroVM out of band, needs m80 at a docker-network address. That is what the `m80-node` NodePort and `AWS_ENDPOINT_URL` are for. Without them the CLI builds a correct URL and cannot connect, and the drift cases fail as "no drift detected" with nothing pointing at the cause.

**The account memory ceiling is raised.** m80 defaults to the 4096 MiB ceiling recorded from a fresh AWS account, which at the 2048 MiB default tier is two concurrent MicroVMs. The UAT runs more than two at once, and a real account used for UAT would have had its quota raised, so the harness raises it too.

**Do not restart m80 under a live operator.** m80 holds everything in memory, so a restart makes every MicroVM it knew about return `404`. The operator then retries cleanup on the orphaned CRs every ten seconds forever and never removes its finalizer, leaving objects that cannot be deleted without `kubectl patch`. Tear the cluster down and bring it back up instead.

**S3 sources are never fetched.** The image fixtures name a bucket and key; m80 records the reference without fetching, so they need not exist. `ACCOUNT_ID` is `000000000000`, m80's account, so ARNs match what the operator reads back.

## Pass matrix

<!-- matrix:start -->
Recorded 2026-12-16 against KubeMicroVM v1.0.19's suite and operator chart 1.0.19, with this harness's VM endpoints on (`M80_VM_ENDPOINTS=1`) and `EMULATED=true`, as their own gate passes it. CI runs the whole suite against every pull request's build (`.github/workflows/uat.yml`) and holds the run to this matrix in both directions: a new failure fails the build, and a listed failure that starts passing fails it too, until this page and `uat/expected-failures.txt` move with it.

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

### Why the three fail

None is m80 answering differently from real AWS.

**They need the internet from inside a VM (3).** `NET-01`, `NET-02` and `NET-04` ask the VM to fetch a public URL and expect `"status":200` back. m80 runs no guest code, so its endpoint answers the stub `{"status":"ok"}`. KubeMicroVM's own gate excludes these three against m80 for the same reason.

`Pod Identity Association Exists` is skipped: with `EMULATED=true` the suite knows there is no EKS cluster to ask.

### Cases that pass on some runs

Five cases are listed as flaky in `uat/expected-failures.txt`: `QS-07`, `MEM-07`, `RBAC-05`, `RBAC-06` and `Verify No Resources Remaining`. Either outcome is accepted, and the run reports which happened.

**The endpoint race.** `QS-07`, `MEM-07` and `RBAC-05` wait up to 60 seconds for the CR's `.status.endpointUrl`. The operator's run call builds its response record with the state and endpoint arguments swapped, so `endpointUrl` reads `PENDING` until the next reconcile, about 60 seconds later. A case wins or loses by a second or two. This happens against real AWS too. `RBAC-06` reuses the pod `RBAC-05` creates, so the two flip together, and `Verify No Resources Remaining` fails when a case that lost the race leaves its resources behind.

**VM endpoints.** `INJ-08`, `AUTO-02`, `QS-07` and `MEM-07` call `https://<uuid>.lambda-microvm.<region>.on.aws/` from the runner. With `M80_VM_ENDPOINTS=1`, m80 serves VM endpoints over HTTPS with a self-signed wildcard certificate (`-vm-tls-addr`), and a small DNS helper on the k3d network resolves those names to it, so the calls reach m80 rather than AWS. `INJ-08` and `AUTO-02` pass on every run; `QS-07` and `MEM-07` are flaky only because of the endpoint race above.

<!-- matrix:end -->

## Reading a failure

Two kinds, and they are not the same thing.

An m80 fidelity gap means m80 answered in a way real AWS would not. Those become issues against m80.

A UAT assumption about real AWS means the case needs something no emulator can provide, or reaches past the endpoint override. Those are noted here rather than filed, because m80 cannot fix them.

`microvm --direct` builds its own SDK client rather than going through the operator. It honours `AWS_ENDPOINT_URL`, which the runner sets, so it reaches m80 in this harness. Anywhere that variable is unset it talks to real AWS.
