#!/bin/sh
# entrypoint.sh <region> <m80 HTTPS host:port>
set -eu
region="$1"
target="$2"
self="$(hostname -i | awk '{print $1}')"
dnsmasq --keep-in-foreground --log-facility=- \
    "--address=/lambda-microvm.${region}.on.aws/${self}" &
exec socat TCP-LISTEN:443,fork,reuseaddr "TCP:${target}"
