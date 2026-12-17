# Using it

## Start it

```sh
docker run --rm -p 4290:4290 ghcr.io/intentius/m80

curl -s localhost:4290/_m80/health | jq '.coverage.implemented, .coverage.total'
```

Point any AWS SDK at it with an endpoint override. Any credentials work. m80 takes the region from the sigv4 credential scope, so one instance serves every region.

```sh
aws configure set aws_access_key_id test
aws configure set aws_secret_access_key test

aws --endpoint-url http://localhost:4290 --region us-east-2 \
    lambda-microvms list-microvm-images
```

```go
cfg, _ := config.LoadDefaultConfig(ctx,
    config.WithRegion("us-east-2"),
    config.WithBaseEndpoint("http://localhost:4290"))
```

## Give this to your agent

```
An AWS Lambda MicroVMs emulator runs at http://localhost:4290
(docker run --rm -p 4290:4290 ghcr.io/intentius/m80). Use any AWS SDK or the
AWS CLI with an endpoint override and any credentials; the region comes from
the request signature.

  aws --endpoint-url http://localhost:4290 --region us-east-2 lambda-microvms list-microvm-images

It emulates the control plane only and never runs your artifact. Terminated
VMs stay listed, and an image with a live VM cannot be deleted, as on AWS.
What it emulates: https://intentius.github.io/m80/scope/
Where it answers without a recording: https://intentius.github.io/m80/unrecorded/
```

## Flags

None is required.

| Flag | Default | Effect |
|------|---------|--------------|
| `-addr` | `:4290` | Listen address |
| `-log-level` | `info` | `debug`, `info`, `warn` or `error` |
| `-version` | | Print the version and exit |
| `-build-delay` | `1s` | Time one build state transition takes on the injected clock |
| `-vm-stub-body` | | File whose contents a VM's endpoint returns, instead of m80's default |
| `-vm-tls-addr` | off | Also serve HTTPS on this address, with a self-signed certificate for `*.lambda-microvm.<region>.on.aws`, so a VM's endpoint answers at `https://<endpoint>/` once the name resolves to m80 |
| `-vm-upstream` | off | `<image-name>[:<port>]=<host:port>`, repeatable. A VM run from that image has its endpoint traffic for that port, 8080 if none is given, proxied there once the token and port checks pass |
| `-serve-sts` | off | Answer `sts:GetCallerIdentity`, for a consumer whose startup gate calls it. Every other STS action gets 501 |
| `-enable-injection` | off | Expose the failure-injection levers at `POST /_m80/inject` |
| `-max-account-memory-mib` | `4096` | Account allocated-memory ceiling across running VMs, and `0` uncaps it |
| `-max-microvms` | uncapped | Cap on non-terminal VMs |
| `-max-concurrent-snapshot-creates` | uncapped | Cap on in-flight image builds, answered with a `429` throttle |
| `-max-arm64-memory-mib` | uncapped | `ARM_64` memory pool across running VMs (`L-CD1C0CC4`). The account ceiling still applies |
| `-max-x86-64-memory-mib` | uncapped | `X86_64` memory pool across running VMs (`L-20EE1DBE`) |
| `-max-images` | uncapped | Images per Region, where AWS's default is 100 |
| `-max-image-versions` | uncapped | Versions per image, where AWS's default is 50 |
| `-max-concurrent-image-builds` | uncapped | In-flight image builds, answered `402`, where AWS's default is 5, or 10 in some Regions |
| `-max-network-connectors` | uncapped | Network connectors per Region, where AWS's limit is 1,000 |
| `-throttle-requests-per-interval` | off | Requests allowed per interval before throttling |
| `-throttle-interval-seconds` | `1` | Length of the throttle interval |
| `-throttle-operations` | off | `Operation=N,...`: N requests per `-throttle-interval-seconds` for single operations, such as `RunMicrovm=5,SuspendMicrovm=2`. That is per second only at the default interval. A name m80 does not serve stops it at startup |
| `-throttle-aws-defaults` | off | Apply AWS's documented default rate to each MicroVM operation (`RunMicrovm` 5, `GetMicrovm` 100, and so on). AWS's rates are per second, and m80 applies them per `-throttle-interval-seconds`, so they match AWS only at the default interval. `-throttle-operations` overrides single entries |
| `-throttle-reason` | | `ThrottleReason` on throttles for the connector and tags families |
| `-throttle-retry-after-seconds` | | `Retry-After` on throttles. `0` omits it |

## A VM from nothing

Images take `--image-identifier` and VMs take `--microvm-identifier`. The service names them that way.

```sh
export AWS_ACCESS_KEY_ID=test AWS_SECRET_ACCESS_KEY=test
export AWS_ENDPOINT_URL=http://localhost:4290 AWS_REGION=us-east-2
alias mv='aws lambda-microvms'

# Build an image. Nothing is fetched, so the S3 uri and the role need not exist.
mv create-microvm-image --name demo \
    --base-image-arn arn:aws:lambda:us-east-2:aws:microvm-image:al2023-1 \
    --build-role-arn arn:aws:iam::000000000000:role/demo \
    --code-artifact uri=s3://demo/code.zip

mv get-microvm-image-version --image-identifier demo --image-version 1.0 \
    --query state          # CREATING, then SUCCESSFUL after -build-delay

# Run one, and wait for it.
VM=$(mv run-microvm --image-identifier demo --query microvmId --output text)
mv get-microvm --microvm-identifier "$VM" --query '[state,endpoint]'

# Suspend it, resume it, terminate it.
mv suspend-microvm --microvm-identifier "$VM"
mv resume-microvm  --microvm-identifier "$VM"
mv terminate-microvm --microvm-identifier "$VM"
```

State lives in memory, and a restart gives a clean account. As on AWS, image names stay reserved while a delete drains. Restart between suite runs, or the second run fails on `already exists`.

Builds move on an injected clock. `-build-delay 300ms` suits tests. A longer delay lets a demo show each state.

## Making things fail on purpose

Real AWS will not fail a build or a connector on request. m80 does when started with `-enable-injection`.

```sh
docker run --rm -p 4290:4290 ghcr.io/intentius/m80 -enable-injection

# the next build of this image settles FAILED
curl -X POST localhost:4290/_m80/inject -d '{"target":"build","name":"doomed"}'

# the next connector of this name settles FAILED with a real reason code
curl -X POST localhost:4290/_m80/inject \
     -d '{"target":"connector","name":"egress","reasonCode":"SubnetOutOfIPAddresses"}'

# the next RunMicrovm fails with InsufficientCapacityException (500)
curl -X POST localhost:4290/_m80/inject -d '{"target":"capacity"}'

# the next 2 shell-token requests fail with ConflictException (409); the
# default operation is CreateMicrovmAuthToken, the default count is 1
curl -X POST localhost:4290/_m80/inject \
     -d '{"target":"token-conflict","operation":"CreateMicrovmShellAuthToken","count":2}'
```

The last two are keyed by operation, not name. m80 raises neither on its own.

[Lifecycle](lifecycle.md#drift-levers) has the details.

## Calling a VM's endpoint

m80 answers each VM's endpoint hostname itself. Issue a token and send it as `X-aws-proxy-auth`. Requests go to port 8080 inside the VM unless `X-aws-proxy-port` names another, and the token must grant that port.

```sh
TOK=$(curl -s -X POST "$M80/2025-09-09/microvms/$VM/auth-token" \
  -d '{"expirationInMinutes":60,"allowedPorts":[{"allPorts":{}}]}' \
  | jq -r '.authToken["X-aws-proxy-auth"]')

# by the hostname the control plane handed out
curl "$M80/" -H "Host: $(curl -s "$M80/2025-09-09/microvms/$VM" | jq -r .endpoint)" \
  -H "X-aws-proxy-auth: $TOK"

# or by path, when setting a Host header is awkward
curl "$M80/_m80/vm/$VM/" -H "X-aws-proxy-auth: $TOK"
```

For HTTPS, as the service hands the endpoint out, start m80 with `-vm-tls-addr :8443`. Its certificate is self-signed, so skip verification.

```sh
EP=$(curl -s "$M80/2025-09-09/microvms/$VM" | jq -r .endpoint)
curl -k --connect-to "$EP:443:localhost:8443" "https://$EP/" -H "X-aws-proxy-auth: $TOK"
```

For plain `curl -k https://$EP/`, resolve `lambda-microvm.<region>.on.aws` and its subdomains to m80 and forward port 443 to the HTTPS port. The [KubeMicroVM harness](kubemicrovm.md#vm-endpoints-in-the-suite) does this. The HTTPS listener also serves the whole API.

The body is m80's stub, or the file `-vm-stub-body` names. On AWS it is your image's app. An `X-M80-State-Marker` header carries a counter that survives suspend and resume. [API surface](api-surface.md#the-vm-endpoint) lists the recorded status codes.

To put your own app behind the endpoint, map its image to a local address. `my-app=localhost:3000` maps port 8080 inside the VM, and `my-app:9000=localhost:9000` maps port 9000. A port with no mapping gets a `502`. When the VM leaves `RUNNING` or the token expires, open connections close, WebSockets too. m80 removes the token and port headers and subprotocols before forwarding. An app that cannot be reached gets a `502`.

```sh
docker run -d -p 3000:3000 my-app
m80 -vm-upstream my-app=localhost:3000
curl "$M80/_m80/vm/$VM/" -H "X-aws-proxy-auth: $TOK"   # answered by my-app
```

## Quotas and throttles

The account memory ceiling defaults to 4096 MiB, as recorded on a fresh account. Two VMs fit at the 2048 MiB default tier. A third gets `402 ServiceQuotaExceededException`. Accounts vary. Yours is the Service Quotas entry "Max allocated MicroVM memory" (lambda, `L-CD1C0CC4`). The 402 body names no number, so m80 logs one:

```
WARN run rejected: account memory ceiling reached allocatedMiB=4096 requestedMiB=2048
     ceilingMiB=4096 hint="raise -max-account-memory-mib, or 0 to uncap"
```

Raise it when more than two VMs run at once. KubeMicroVM reports this rejection as a timeout. Throttling is off by default, because the real service never throttled before the memory ceiling fired.

```sh
m80 -max-account-memory-mib 8192          # raise the ceiling
m80 -max-microvms 3                       # cap by count instead
m80 -max-concurrent-snapshot-creates 1    # cap in-flight image builds
m80 -throttle-requests-per-interval 10 -throttle-interval-seconds 1 \
    -throttle-reason CallerRateLimitExceeded -throttle-retry-after-seconds 5
```

`-throttle-reason` appears only on connector and tags operations. See [API surface](api-surface.md#errors-throttles-and-quotas).

AWS's other quotas are off unless set. Going over a memory pool or an image count gets `402 ServiceQuotaExceededException`. Going over the connector count gets the model's `400 NetworkConnectorLimitExceededException`.

[Standing up KubeMicroVM](kubemicrovm.md) points the operator at m80.
