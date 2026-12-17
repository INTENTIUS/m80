# justfile is the primary task runner for m80 (the intentius org uses just).

binary  := "m80"
pkg     := "./..."
image   := "ghcr.io/intentius/m80"
version := `git describe --tags --always --dirty 2>/dev/null || echo dev`
ldflags := "-s -w -X github.com/intentius/m80.Version=" + version

# List available recipes.
default:
    @just --list

# Compile all packages, including the cmd/m80 binary.
build:
    go build -ldflags "{{ldflags}}" {{pkg}}

# The local gate: what CI checks, in one command. Run it before every push.
check: build vet fmt-check race docs-consistency docs-build conformance-local uat-interface

# go vet, as CI runs it.
vet:
    go vet {{pkg}}

# Every flag and count the docs quote agrees with the binary.
docs-consistency:
    ./scripts/docs-consistency.sh

# Build the documentation site with strict checking, as CI does.
docs-build:
    mkdocs build --strict

# Conformance against a local binary on a spare port, as CI's job runs it.
conformance-local port="4291":
    #!/usr/bin/env bash
    set -euo pipefail
    tmp="$(mktemp -d)"
    go build -o "$tmp/m80" ./cmd/m80
    "$tmp/m80" -addr ":{{port}}" -build-delay 300ms >"$tmp/m80.log" 2>&1 &
    pid=$!
    trap 'kill $pid 2>/dev/null || true' EXIT
    for _ in $(seq 1 50); do
        curl -sf http://localhost:{{port}}/_m80/health >/dev/null && break
        sleep 0.2
    done
    go run ./conformance/cmd/conformance -endpoint http://localhost:{{port}} \
        -poll-timeout 20 -vm-endpoint-rewrite http://localhost:{{port}}
    curl -s http://localhost:{{port}}/_m80/health | python3 -c '
    import json, sys
    cov = json.load(sys.stdin)["coverage"]
    if cov["notImplementedYet"]:
        sys.exit("still pending: " + ", ".join(cov["notImplementedYet"]))
    print(cov["implemented"], "of", len(cov["operations"]), "operations implemented")'

# Start a release on main: `just release` (label auto) or `just release 0.5.0`.
release label="auto":
    gh workflow run publish.yml --repo INTENTIUS/m80 --ref main -f label={{label}}

# Run the test suite.
test:
    go test {{pkg}}

# Run the test suite with the race detector.
race:
    go test -race {{pkg}}

# Lint with golangci-lint. Not part of `check`.
lint:
    golangci-lint run {{pkg}}

# Check the operation inventory against the upstream service models.
model-watch:
    d=$(mktemp -d) && go build -o "$d/modelwatch" ./conformance/cmd/modelwatch && "$d/modelwatch"

# gofmt check, as CI runs it.
fmt-check:
    @out=$(gofmt -l .); if [ -n "$out" ]; then echo "not gofmt-clean:"; echo "$out"; exit 1; fi

# Build the distroless image, stamped with the current version.
image:
    docker build --build-arg VERSION={{version}} -t {{image}}:{{version}} -t m80:candidate .

# The release gate, locally: build the image, run the suite against the
# container, tear it down. This is what CI does before it publishes anything.
image-check port="4290": image
    #!/usr/bin/env bash
    set -euo pipefail
    docker rm -f m80-check >/dev/null 2>&1 || true
    docker run -d --name m80-check -p {{port}}:4290 m80:candidate -build-delay 300ms >/dev/null
    trap 'docker rm -f m80-check >/dev/null 2>&1 || true' EXIT
    for _ in $(seq 1 60); do
        curl -sf http://localhost:{{port}}/_m80/health >/dev/null && break
        sleep 0.5
    done
    go run ./conformance/cmd/conformance -endpoint http://localhost:{{port}} \
        -poll-timeout 20 -vm-endpoint-rewrite http://localhost:{{port}}

# Run the conformance suite against an already-running target.
conformance endpoint="http://localhost:4290":
    go run ./conformance/cmd/conformance -endpoint {{endpoint}} -poll-timeout 20 \
        -vm-endpoint-rewrite {{endpoint}}

# Cross-compile the release binaries and checksum them.
dist:
    #!/usr/bin/env bash
    set -euo pipefail
    rm -rf dist && mkdir -p dist
    for target in linux/amd64 linux/arm64 darwin/amd64 darwin/arm64; do
        os="${target%/*}"; arch="${target#*/}"
        CGO_ENABLED=0 GOOS="$os" GOARCH="$arch" go build -trimpath \
            -ldflags "{{ldflags}}" -o "dist/m80_${os}_${arch}" ./cmd/m80
    done
    cd dist && shasum -a 256 m80_* > checksums.txt && cat checksums.txt

# Run the floci subset against any endpoint — the CFN-sufficient acceptance
# gate, documented in conformance/SUBSET-FLOCI.md. Exit status is the result.
subset-floci endpoint="http://localhost:4566":
    go run ./conformance/cmd/conformance -endpoint {{endpoint}} \
        -tags subset:floci -tier load-bearing -poll-timeout 20

# What KubeMicroVM's release gate relies on in uat/, checked with no cluster.
uat-interface:
    ./uat/test_interface.sh

# Bring up the k3d + m80 + operator stack for the UAT harness.
uat-up:
    ./uat/up.sh

# Run KubeMicroVM's UAT suite against it. KUBEMICROVM must point at a checkout.
uat-run:
    ./uat/run.sh

# Failure drills against the operator. Needs the stack up with
# M80_INJECTION=1 ./uat/up.sh. Pass break-it or quota-refusal for one.
uat-drills *drills:
    ./uat/drills.sh {{drills}}

# Tear the cluster down.
uat-down:
    k3d cluster delete m80-uat
