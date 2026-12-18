#!/usr/bin/env bash
# Failure drills: cause failures in m80 on purpose and check the KubeMicroVM
# operator surfaces each one instead of hanging. KubeMicroVM's own UAT suite
# tests the operator against an API that works; these test it against one
# that does not.
#
#   ./uat/drills.sh [break-it|quota-refusal|all]     (default: all)
#
#   break-it        arms POST /_m80/inject, then asserts a failed image build
#                   reaches the MicroVMImage as FAILED, and a failed connector
#                   reaches the MicroVMNetwork with its reason code. Needs m80
#                   started with -enable-injection: M80_INJECTION=1 ./uat/up.sh
#   quota-refusal   lowers m80's -max-account-memory-mib so a second MicroVM
#                   does not fit, then asserts the operator marks that MicroVM
#                   Failed, with a Ready=False condition and a Warning event
#                   that carry the service's 402 quota refusal. m80's own log
#                   does not count. Restarts m80, so it deletes its own
#                   resources first.
#
# Overridable by environment variable: NS (the operator's namespace),
# DRILL_NS, TIMEOUT (seconds a drill waits for the operator), CEILING_MIB,
# REASON_CODE, PF_PORT. Runs against the cluster up.sh makes (context
# k3d-m80-uat). Needs kubectl, curl and python3. Uses no AWS account.
# Guide: docs/kubemicrovm.md
set -uo pipefail

NS="${NS:-kube-microvm}"
DRILL_NS="${DRILL_NS:-m80-drills}"
TIMEOUT="${TIMEOUT:-240}"
CEILING_MIB="${CEILING_MIB:-4096}"
REASON_CODE="${REASON_CODE:-SubnetOutOfIPAddresses}"
PF_PORT="${PF_PORT:-14291}"
REGION="${REGION:-us-east-1}"
export KUBECONFIG="${KUBECONFIG:-${HOME}/.kube/config}"
CTX="k3d-m80-uat"
k() { kubectl --context "${CTX}" "$@"; }

case "${1:-all}" in
    -h|--help)
        sed -n '2,/^set -uo/p' "$0" | sed 's/^# \{0,1\}//;$d'
        exit 0 ;;
    break-it|quota-refusal|all) DRILL="${1:-all}" ;;
    *) echo "unknown drill '$1' (expected break-it, quota-refusal or all)" >&2; exit 2 ;;
esac

PF_PID=""
ORIG_ARGS=""
cleanup() {
    [ -n "${PF_PID}" ] && kill "${PF_PID}" >/dev/null 2>&1
    # A drill that stopped between lowering the ceiling and restoring it
    # must not leave m80 capped.
    # Its resources go first: a restart would leave the operator holding
    # names m80 no longer knows.
    if [ -n "${ORIG_ARGS}" ]; then
        k -n "${DRILL_NS}" delete microvm,microvmimage --all --timeout=60s >/dev/null 2>&1
        set_m80_args "${ORIG_ARGS}" >/dev/null 2>&1; fi
}
trap cleanup EXIT

fail() {
    echo "" >&2
    echo "drill failed: $1" >&2
    echo "" >&2
    k -n "${DRILL_NS}" get microvmimages,microvmnetworks,microvms -o wide >&2 2>/dev/null
    for kind in microvmimage microvmnetwork microvm; do
        k -n "${DRILL_NS}" get "${kind}" \
            -o "jsonpath={range .items[*]}${kind}/{.metadata.name}: {.status}{\"\n\"}{end}" >&2 2>/dev/null
    done
    k -n "${NS}" logs deploy/kube-microvm-operator --tail=40 >&2 2>/dev/null
    exit 1
}

k -n "${NS}" get deploy/m80 >/dev/null 2>&1 || fail "no m80 in ${NS}: ./uat/up.sh first"
ORIG="$(k -n "${NS}" get deploy/m80 -o jsonpath='{.spec.template.spec.containers[0].args}')"

# The drills' namespace. The operator manages only namespaces carrying this
# label, which up.sh puts on default.
k create namespace "${DRILL_NS}" --dry-run=client -o yaml | k apply -f - >/dev/null
k label namespace "${DRILL_NS}" lambda.aws.amazon.com/manage-microvms=true --overwrite >/dev/null

# Poll a jsonpath on a resource until it contains the wanted text.
wait_for() { # wait_for <what> <want> <kubectl get args...>
    local what="$1" want="$2"; shift 2
    local deadline=$((SECONDS + TIMEOUT)) seen=""
    while [ "${SECONDS}" -lt "${deadline}" ]; do
        seen="$(k -n "${DRILL_NS}" get "$@" 2>/dev/null)"
        case "${seen}" in *"${want}"*) echo "    ${what}: ${want}"; return 0 ;; esac
        sleep 3
    done
    fail "${what} never reached ${want} within ${TIMEOUT}s (last: '${seen}')"
}

gone() { # gone <kind> <name>
    local deadline=$((SECONDS + 120))
    k -n "${DRILL_NS}" delete "$1" "$2" --ignore-not-found --timeout=120s >/dev/null 2>&1
    while [ "${SECONDS}" -lt "${deadline}" ]; do
        k -n "${DRILL_NS}" get "$1" "$2" >/dev/null 2>&1 || return 0
        sleep 2
    done
    fail "$1/$2 would not delete"
}

image() { # image <name> <memoryMiB>
    k -n "${DRILL_NS}" apply -f - >/dev/null <<YAML
apiVersion: lambda.aws.amazon.com/v1alpha1
kind: MicroVMImage
metadata: { name: $1, namespace: ${DRILL_NS} }
spec:
  region: ${REGION}
  baseImageArn: arn:aws:lambda:${REGION}:aws:microvm-image:al2023-1
  buildRoleArn: arn:aws:iam::000000000000:role/drill
  memorySizeMiB: $2
  source: { s3Bucket: drill, s3Key: code.zip }
YAML
}

# m80's args are replaced whole, as a JSON list, so the flags up.sh chose stay.
set_m80_args() {
    k -n "${NS}" patch deploy/m80 --type=json -p \
        "[{\"op\":\"replace\",\"path\":\"/spec/template/spec/containers/0/args\",\"value\":$1}]" >/dev/null &&
        k -n "${NS}" rollout status deploy/m80 --timeout=180s >/dev/null
}

start_forward() {
    [ -n "${PF_PID}" ] && kill "${PF_PID}" >/dev/null 2>&1
    k -n "${NS}" port-forward deploy/m80 "${PF_PORT}:4290" >/dev/null 2>&1 &
    PF_PID=$!
    for _ in $(seq 1 30); do
        curl -sf "http://localhost:${PF_PORT}/_m80/health" >/dev/null 2>&1 && return 0
        sleep 0.5
    done
    fail "could not reach m80 through a port-forward on ${PF_PORT}"
}

# Arm a lever and insist m80 says it did. A 404 is the -enable-injection flag
# missing, which is a different problem from the operator misbehaving.
arm() {
    local out
    out="$(curl -s -X POST "http://localhost:${PF_PORT}/_m80/inject" -d "$1")"
    case "${out}" in
        *'"injected":true'*) echo "    armed: $1" ;;
        *-enable-injection*) fail "m80 has no failure injection. Bring the stack up with it:
        M80_INJECTION=1 ./uat/up.sh   (needs an m80 image that has -enable-injection)" ;;
        *) fail "m80 would not arm $1: ${out}" ;;
    esac
}

break_it() {
    echo "==> break-it: the operator reports a failed build and a failed connector"
    start_forward

    # A build that fails. The lever is keyed by the name the operator hands
    # m80, which is the CR's name, and arms before the resource exists.
    echo "  a build that fails"
    arm '{"target":"build","name":"drill-build-fail"}'
    image drill-build-fail 2048
    # FAILED rather than a timeout is the assertion: the operator has to
    # surface the service's answer, not sit on it.
    wait_for "the image build" FAILED microvmimage drill-build-fail -o jsonpath='{.status.latestVersionState}'
    reason="$(k -n "${DRILL_NS}" get microvmimage drill-build-fail -o jsonpath='{.status.latestVersionStateReason}')"
    if [ -n "${reason}" ]; then echo "    reason surfaced: ${reason}"
    else echo "    note: latestVersionStateReason is empty; the state is there, the why is not"; fi

    # A control: the lever is keyed by name, so another image still builds.
    image drill-build-ok 2048
    wait_for "an unarmed image" CREATED microvmimage drill-build-ok -o jsonpath='{.status.imageState}'

    # A connector that cannot be created. This lever is keyed by the
    # connector's name, which the operator takes from spec.connectorName.
    echo "  a connector that fails ($REASON_CODE)"
    arm "{\"target\":\"connector\",\"name\":\"drill-net-fail\",\"reasonCode\":\"${REASON_CODE}\"}"
    k -n "${DRILL_NS}" apply -f - >/dev/null <<YAML
apiVersion: lambda.aws.amazon.com/v1alpha1
kind: MicroVMNetwork
metadata: { name: drill-net-fail, namespace: ${DRILL_NS} }
spec:
  region: ${REGION}
  connectorName: drill-net-fail
  subnetIds: [subnet-0a1b2c3d4e5f60001, subnet-0a1b2c3d4e5f60002]
  securityGroupIds: [sg-0a1b2c3d4e5f60001]
  operatorRoleArn: arn:aws:iam::000000000000:role/drill
YAML
    wait_for "the connector" "${REASON_CODE}" microvmnetwork drill-net-fail -o jsonpath='{.status.stateReasonCode}'

    gone microvmnetwork drill-net-fail
    gone microvmimage drill-build-fail
    gone microvmimage drill-build-ok
    echo "==> break-it: the operator reported every injected failure"
}

quota_refusal() {
    echo "==> quota-refusal: the operator surfaces a MicroVM refused for quota (ceiling ${CEILING_MIB} MiB)"
    local vm_mib="${CEILING_MIB}"

    # m80 keeps its state in memory, so the restart below wipes it. Anything
    # the operator still holds would then name things m80 has never heard of
    # and never finish deleting. So this drill is the only thing in the
    # cluster when it runs, and it empties its own namespace first.
    others="$(k get microvmimages,microvmnetworks,microvms,microvmreplicasets -A --no-headers 2>/dev/null |
        awk -v ns="${DRILL_NS}" '$1 != ns' | wc -l | tr -d ' ')"
    [ "${others}" = 0 ] || fail "${others} KubeMicroVM resources exist outside ${DRILL_NS}, and restarting m80 would orphan them.
        This drill needs a stack with nothing else on it: ./uat/up.sh recreates it."
    k -n "${DRILL_NS}" delete microvm,microvmimage --all --timeout=120s >/dev/null 2>&1

    # Lower the ceiling: replace the value after -max-account-memory-mib.
    local lowered
    lowered="$(python3 -c '
import json, sys
a = json.loads(sys.argv[1]); i = a.index("-max-account-memory-mib")
a[i + 1] = sys.argv[2]; print(json.dumps(a))' "${ORIG}" "${CEILING_MIB}")" || fail "m80's args have no -max-account-memory-mib"
    ORIG_ARGS="${ORIG}"
    set_m80_args "${lowered}" || fail "m80 did not come back at the lower ceiling"
    echo "    m80 restarted at -max-account-memory-mib ${CEILING_MIB}"

    # One VM takes the whole ceiling, so the second cannot fit.
    image drill-quota-image "${vm_mib}"
    wait_for "the image build" CREATED microvmimage drill-quota-image -o jsonpath='{.status.imageState}'
    for n in 1 2; do
        k -n "${DRILL_NS}" apply -f - >/dev/null <<YAML
apiVersion: lambda.aws.amazon.com/v1alpha1
kind: MicroVM
metadata: { name: drill-quota-vm-${n}, namespace: ${DRILL_NS} }
spec:
  region: ${REGION}
  imageRef: drill-quota-image
  desiredState: Running
  maxIdleDurationSeconds: 900
  suspendedDurationSeconds: 1800
YAML
        [ "${n}" = 1 ] && wait_for "the first MicroVM, which fits" Running microvm drill-quota-vm-1 -o jsonpath='{.status.state}'
    done

    # The operator has to put the refusal on the MicroVM: state Failed, a
    # Ready=False condition and a Warning event, each carrying the service's
    # 402 and its quota message. m80's own log is not evidence, since it
    # shows m80 refused the run, not that the operator surfaced it.
    local quota_msg='maximum allocated memory limit has been reached'
    local deadline=$((SECONDS + TIMEOUT)) state="" cond="" event=""
    while [ "${SECONDS}" -lt "${deadline}" ]; do
        state="$(k -n "${DRILL_NS}" get microvm drill-quota-vm-2 -o jsonpath='{.status.state}' 2>/dev/null)"
        case "${state}" in Failed|Running) break ;; esac
        sleep 3
    done
    [ "${state}" = Running ] && fail "the second MicroVM reached Running, so the ceiling did not bind"
    [ "${state}" = Failed ] || fail "the second MicroVM is '${state:-without a state}' after ${TIMEOUT}s, not Failed.
        The operator did not surface the quota refusal on the resource."
    echo "    the second MicroVM is Failed"
    cond="$(k -n "${DRILL_NS}" get microvm drill-quota-vm-2 \
        -o jsonpath='{range .status.conditions[?(@.type=="Ready")]}{.status} {.reason}: {.message}{end}' 2>/dev/null)"
    case "${cond}" in
        False*"Status Code: 402"*|False*"${quota_msg}"*) echo "    its Ready condition names the quota:"
            printf '        %s\n' "${cond}" ;;
        *) fail "the second MicroVM's Ready condition does not name the quota (got '${cond}')" ;;
    esac
    event="$(k -n "${DRILL_NS}" get events --field-selector involvedObject.kind=MicroVM,involvedObject.name=drill-quota-vm-2,type=Warning \
        -o jsonpath='{range .items[*]}{.reason}: {.message}{"\n"}{end}' 2>/dev/null | grep -m1 -e "${quota_msg}" -e 'Status Code: 402')"
    [ -n "${event}" ] || fail "no Warning event on the second MicroVM names the quota"
    echo "    a Warning event names it:"
    printf '        %s\n' "${event}"

    gone microvm drill-quota-vm-2
    gone microvm drill-quota-vm-1
    gone microvmimage drill-quota-image
    set_m80_args "${ORIG}" || fail "m80 did not come back at its own ceiling"
    ORIG_ARGS=""
    echo "    m80 restored to its own flags"
    echo "==> quota-refusal: the operator surfaced the quota refusal on the MicroVM"
}

# quota-refusal restarts m80, which ends this script's port-forward; it runs
# last for that reason.
case "${DRILL}" in
    break-it) break_it ;;
    quota-refusal) quota_refusal ;;
    all) break_it; quota_refusal ;;
esac
