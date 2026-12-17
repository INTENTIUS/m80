#!/usr/bin/env bash
# Checks the interface uat/README.md lists: what KubeMicroVM's release gate
# relies on when it runs this directory from m80's main. Needs no cluster.
#
# up.sh and run.sh run for real, with docker, k3d, kubectl, helm, npm and npx
# replaced by stubs that record how they were called. Then every flag up.sh
# passes m80 by default goes to the oldest m80 image KubeMicroVM pins, which
# parses them and exits on -version — or exits 2 on a flag it does not know.
#
#   ./uat/test_interface.sh
#
# OLDEST_IMAGE overrides the image (default ghcr.io/intentius/m80:v0.4.1).
# Without a docker daemon that check is skipped with a warning, except under
# CI, where it fails.
set -euo pipefail

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
OLDEST_IMAGE="${OLDEST_IMAGE:-ghcr.io/intentius/m80:v0.4.1}"

work="$(mktemp -d)"
trap 'rm -rf "${work}"' EXIT
stubs="${work}/bin"
mkdir -p "${stubs}"
log="${work}/calls.log"
applied="${work}/applied.yaml"

# Every stub logs its argv, one call per line, each argument in brackets.
for tool in k3d helm kubectl npm npx docker; do
    cat > "${stubs}/${tool}" <<STUB
#!/usr/bin/env bash
{ printf '%s' "${tool}"; printf ' [%s]' "\$@"; printf '\n'; } >> "${log}"
case "${tool} \$*" in
    "kubectl "*apply*) cat >> "${applied}" ;;
    "kubectl "*" logs "*) echo "INFO AWS connectivity confirmed" ;;
    "kubectl create namespace"*) echo "kind: Namespace" ;;
    "k3d kubeconfig get"*) echo "    server: https://0.0.0.0:6443" ;;
    "docker image inspect"*) exit 1 ;;
    "docker inspect"*) echo "172.30.0.9" ;;
esac
exit 0
STUB
    chmod +x "${stubs}/${tool}"
done

failures=0
pass() { printf 'ok    %s\n' "$1"; }
fail() { printf 'FAIL  %s\n' "$1" >&2; failures=$((failures + 1)); }
check() { # check <description> <command...>
    local what="$1"; shift
    if "$@" >/dev/null 2>&1; then pass "${what}"; else fail "${what}"; fi
}
logged() { grep -qF -- "$1" "${log}"; }

# A run of up.sh against the stubs, with only the given environment.
up() {
    : > "${log}"; : > "${applied}"
    env -i HOME="${HOME}" PATH="${stubs}:${PATH}" "$@" "${HERE}/up.sh" >"${work}/up.out" 2>&1
}

# ── up.sh, with no configuration at all ─────────────────────────────────────
if up; then pass "up.sh runs with every variable unset"; else
    fail "up.sh runs with every variable unset"; cat "${work}/up.out" >&2
fi
check "the cluster is m80-uat" logged "k3d [cluster] [delete] [m80-uat]"
check "the declared cluster is m80-uat" grep -q 'name: "m80-uat"' "${HERE}/cluster/cluster.ts"
check "chart 1.0.12 by default, from the literal OCI ref" \
    logged "helm [install] [kube-microvm-operator] [oci://ghcr.io/codriverlabs/helm/kube-microvm-operator] [--version] [1.0.12] [-n] [kube-microvm]"
check "the namespace is kube-microvm" grep -q 'name: m80, namespace: kube-microvm' "${applied}"
check "the deployment is m80" logged "kubectl [-n] [kube-microvm] [rollout] [status] [deploy/m80]"
default_args="$(sed -n 's/^ *args: //p' "${applied}" | head -1)"
check "m80's args are a list" test -n "${default_args}"

# ── up.sh, configured the way KubeMicroVM configures it ─────────────────────
up M80_IMAGE=example.test/m80:pinned REGION=eu-west-1 MAX_ACCOUNT_MEMORY_MIB=12345 CHART_VERSION=9.9.9 \
    || { fail "up.sh runs with its variables set"; cat "${work}/up.out" >&2; }
check "M80_IMAGE is the image" grep -q 'image: example.test/m80:pinned' "${applied}"
check "REGION reaches the operator" logged "[app.envs.AWS_REGION=eu-west-1]"
check "MAX_ACCOUNT_MEMORY_MIB reaches m80" grep -q '"-max-account-memory-mib", "12345"' "${applied}"
check "CHART_VERSION is the chart" logged "[--version] [9.9.9]"

if env -i PATH="${stubs}:${PATH}" "${HERE}/up.sh" unexpected >/dev/null 2>&1; then
    fail "up.sh refuses an argument"
else
    pass "up.sh refuses an argument"
fi

# ── the opt-in for VM endpoints stays opt-in ────────────────────────────────
# shellcheck disable=SC2016
check "no -vm-tls-addr unless M80_VM_ENDPOINTS=1" bash -c '! grep -q vm-tls-addr "$1"' _ "${applied}"
up M80_VM_ENDPOINTS=1 || { fail "up.sh runs with M80_VM_ENDPOINTS=1"; cat "${work}/up.out" >&2; }
endpoint_args="$(sed -n 's/^ *args: //p' "${applied}" | head -1)"
check "M80_VM_ENDPOINTS=1 passes -vm-tls-addr" grep -q '"-vm-tls-addr", ":8443"' <<<"${endpoint_args}"
check "M80_VM_ENDPOINTS=1 publishes the HTTPS NodePort" grep -q 'nodePort: 30443' "${applied}"
check "M80_VM_ENDPOINTS=1 stubs {\"status\":\"ok\"}" logged 'stub-body.json={"status":"ok"}]'

# ── the opt-in for failure injection stays opt-in ───────────────────────────
check "no -enable-injection by default" bash -c '! grep -q enable-injection "$1"' _ "${applied}"
up M80_INJECTION=1 || { fail "up.sh runs with M80_INJECTION=1"; cat "${work}/up.out" >&2; }
injection_args="$(sed -n 's/^ *args: //p' "${applied}" | head -1)"
check "M80_INJECTION=1 passes -enable-injection" grep -q '"-enable-injection"' <<<"${injection_args}"
check "M80_INJECTION=1 adds only that flag" \
    test "${injection_args}" = "${default_args%]}, \"-enable-injection\"]"
check "drills.sh is valid bash" bash -n "${HERE}/drills.sh"
check "drills.sh names an unknown drill" bash -c '! "$1" nonesuch' _ "${HERE}/drills.sh"

# ── run.sh passes extra arguments through to Robot Framework ────────────────
: > "${log}"
env -i HOME="${HOME}" PATH="${stubs}:${PATH}" KUBEMICROVM="${work}" RESULTS="${work}/results" \
    "${HERE}/run.sh" --exclude m80-endpoint-auth --test "QS-07 Curl Endpoint Returns OK" >/dev/null 2>&1 \
    || fail "run.sh runs"
runner_call="$(grep '^docker \[run\]' "${log}" | tail -1)"
check "run.sh passes extra arguments to robot, before tests/" \
    grep -qF -- "[--exclude] [m80-endpoint-auth] [--test] [QS-07 Curl Endpoint Returns OK] [tests/]" <<<"${runner_call}"

: > "${log}"
env -i HOME="${HOME}" PATH="${stubs}:${PATH}" KUBEMICROVM="${work}" RESULTS="${work}/results" \
    M80_VM_ENDPOINTS=1 "${HERE}/run.sh" >/dev/null 2>&1 || fail "run.sh runs with M80_VM_ENDPOINTS=1"
check "M80_VM_ENDPOINTS=1 gives the runner the endpoints DNS" \
    grep -qF -- "[--dns] [172.30.0.9]" <<<"$(grep '^docker \[run\] \[--rm\]' "${log}" | tail -1)"

# ── the Dockerfile's CLI ────────────────────────────────────────────────────
# KubeMicroVM's patch script treats a Dockerfile containing "COPY microvm-linux-"
# as already patched and then skips copying its CLI into uat/. Saying it here
# would cost them the binary they built.
# shellcheck disable=SC2016 # literal text, not an expansion
check "the Dockerfile prefers uat/microvm-linux-<arch>" \
    grep -qF '/tmp/cli/microvm-linux-${TARGETARCH}' "${HERE}/Dockerfile"
check "the Dockerfile's CLI download can be pinned" grep -q '^ARG MICROVM_CLI_VERSION' "${HERE}/Dockerfile"
# shellcheck disable=SC2016
check ".dockerignore keeps microvm-linux-<arch> in the context" \
    bash -c '! grep -q "microvm" "$1"' _ "${HERE}/.dockerignore"
if grep -q 'COPY microvm-linux-' "${HERE}/Dockerfile"; then
    fail "the Dockerfile does not look already patched to KubeMicroVM's script"
else
    pass "the Dockerfile does not look already patched to KubeMicroVM's script"
fi

# ── every default flag, against the oldest supported image ─────────────────
flags=()
while IFS= read -r f; do flags+=("${f}"); done \
    < <(python3 -c 'import json,sys; print("\n".join(json.loads(sys.argv[1])))' "${default_args}")
if docker info >/dev/null 2>&1; then
    if out="$(docker run --rm "${OLDEST_IMAGE}" "${flags[@]}" -version 2>&1)"; then
        pass "${OLDEST_IMAGE} accepts ${flags[*]}"
    else
        fail "${OLDEST_IMAGE} accepts ${flags[*]}"
        printf '%s\n' "${out}" >&2
    fi
elif [ -n "${CI:-}" ]; then
    fail "a docker daemon, to run ${OLDEST_IMAGE}"
else
    echo "skip  no docker daemon: the flags were not tried against ${OLDEST_IMAGE}" >&2
fi

# ── the opt-in flags, against this source ───────────────────────────────────
# They are not the old image's to accept; this checks they are m80's.
for opt_args in "${endpoint_args}" "${injection_args}"; do
    flags=()
    while IFS= read -r f; do flags+=("${f}"); done \
        < <(python3 -c 'import json,sys; print("\n".join(json.loads(sys.argv[1])))' "${opt_args}")
    if command -v go >/dev/null 2>&1; then
        if out="$(cd "${HERE}/.." && go run ./cmd/m80 "${flags[@]}" -version 2>&1)"; then
            pass "this source accepts ${flags[*]}"
        else
            fail "this source accepts ${flags[*]}"
            printf '%s\n' "${out}" >&2
        fi
    else
        echo "skip  no go toolchain: the opt-in flags were not tried against this source" >&2
        break
    fi
done

if [ "${failures}" -gt 0 ]; then
    echo "uat interface: ${failures} check(s) failed" >&2
    exit 1
fi
echo "uat interface: holds"
