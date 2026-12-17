#!/usr/bin/env bash
# Runs KubeMicroVM's Robot Framework UAT against the stack up.sh built.
#
# The suite runs inside a container, not on the host: the microvm CLI ships
# linux/amd64 and linux/arm64 only, so a macOS host cannot run it at all. The
# container joins k3d's docker network and talks to the cluster by its
# internal address.
set -euo pipefail

if [ "${1:-}" = "-h" ] || [ "${1:-}" = "--help" ]; then
    cat <<'USAGE'
  KUBEMICROVM=/path/to/KubeMicroVM ./uat/run.sh [robot args...]

Runs KubeMicroVM's UAT suite against the stack up.sh built. Extra arguments
are passed through to Robot Framework, so a single suite can be selected with
--suite, or a case with --test.

Overridable by environment variable: CLUSTER, NS, REGION, ACCOUNT_ID,
CHART_VERSION, RESULTS, MICROVM_CLI_VERSION. M80_VM_ENDPOINTS=1, after an
up.sh under the same variable, makes VM endpoints reachable from the runner.

Guide: docs/kubemicrovm.md
USAGE
    exit 0
fi

CLUSTER="${CLUSTER:-m80-uat}"
NS="${NS:-kube-microvm}"
REGION="${REGION:-us-east-1}"
ACCOUNT_ID="${ACCOUNT_ID:-000000000000}"
CHART_VERSION="${CHART_VERSION:-1.0.12}"
KUBEMICROVM="${KUBEMICROVM:?set KUBEMICROVM to a KubeMicroVM checkout}"
RESULTS="${RESULTS:-$(pwd)/uat-results}"
HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"

# The microvm CLI comes from uat/microvm-linux-<arch> when that file exists,
# otherwise from the release MICROVM_CLI_VERSION names (default: the latest).
docker build -q --build-arg "MICROVM_CLI_VERSION=${MICROVM_CLI_VERSION:-latest}" \
  -t m80-uat-runner "${HERE}" >/dev/null

work="$(mktemp -d)"
endpoints="m80-uat-endpoints"
cleanup() {
    rm -rf "${work}"
    if [ "${M80_VM_ENDPOINTS:-0}" = 1 ]; then docker rm -f "${endpoints}" >/dev/null 2>&1 || true; fi
}
trap cleanup EXIT
k3d kubeconfig get "${CLUSTER}" > "${work}/kubeconfig.yaml"
# The host kubeconfig points at 0.0.0.0:<mapped>; from inside the k3d network
# the API server is the server container on 6443.
sed -i.bak -E "s#server: https://0\.0\.0\.0:[0-9]+#server: https://k3d-${CLUSTER}-server-0:6443#" \
  "${work}/kubeconfig.yaml"

# The suite curls https://<uuid>.lambda-microvm.<region>.on.aws/ from the
# runner, a name that resolves to real AWS. Under M80_VM_ENDPOINTS=1 a helper
# container on the same network answers DNS for those names with its own
# address and passes 443 through to m80's HTTPS NodePort; the runner uses it
# as its DNS server. Docker's own resolver still answers container names.
dns=()
if [ "${M80_VM_ENDPOINTS:-0}" = 1 ]; then
    docker build -q -t m80-uat-endpoints "${HERE}/endpoints" >/dev/null
    docker rm -f "${endpoints}" >/dev/null 2>&1 || true
    docker run -d --name "${endpoints}" --network "k3d-${CLUSTER}" m80-uat-endpoints \
      "${REGION}" "k3d-${CLUSTER}-server-0:30443" >/dev/null
    ip="$(docker inspect -f "{{(index .NetworkSettings.Networks \"k3d-${CLUSTER}\").IPAddress}}" "${endpoints}")"
    dns=(--dns "${ip}")
fi

mkdir -p "${RESULTS}"
docker run --rm --network "k3d-${CLUSTER}" ${dns[@]+"${dns[@]}"} \
  -v "${work}/kubeconfig.yaml:/kc:ro" -e KUBECONFIG=/kc \
  -e "AWS_MICROVM_ENDPOINT=http://m80.${NS}.svc.cluster.local:4290" \
  -e "AWS_ENDPOINT_URL=http://k3d-${CLUSTER}-server-0:30429" \
  -e "AWS_REGION=${REGION}" -e AWS_ACCESS_KEY_ID=test -e AWS_SECRET_ACCESS_KEY=test \
  -v "${KUBEMICROVM}/uat:/uat" -v "${RESULTS}:/results" \
  m80-uat-runner --outputdir /results --exclude performance \
  --variable "REGION:${REGION}" --variable "ACCOUNT_ID:${ACCOUNT_ID}" \
  --variable CODEBASE_PATH:/uat --variable "CHART_VERSION:${CHART_VERSION}" \
  "$@" tests/
