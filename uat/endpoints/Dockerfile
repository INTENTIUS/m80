# Makes VM endpoints reachable from the Robot runner, for run.sh under
# M80_VM_ENDPOINTS=1. The runner is a container on k3d's docker network, so
# it never sees cluster DNS, and the hostnames the service hands out,
# https://<uuid>.lambda-microvm.<region>.on.aws/, resolve to real AWS.
#
# This container answers DNS for lambda-microvm.<region>.on.aws and every name
# under it with its own address, forwards every other query to docker's
# resolver, and passes TCP 443 through to m80's HTTPS listener. TLS ends at
# m80, so the Host header and the SNI arrive as the client sent them.
FROM alpine:3.22
RUN apk add --no-cache dnsmasq socat >/dev/null
COPY entrypoint.sh /entrypoint.sh
ENTRYPOINT ["/entrypoint.sh"]
