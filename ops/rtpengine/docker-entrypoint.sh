#!/bin/sh
# Start rtpengine as the edge media relay. It listens for Kamailio's ng control
# protocol on the sip network and relays RTP on the bounded port range.
#
# RTPENGINE_EXTERNAL_IP is the address advertised in SDP when it differs from
# the container address (production: the host's public IP). Empty keeps the
# container's own address, which is right for a single host/dev stack.
set -eu

: "${RTPENGINE_LISTEN_NG:=0.0.0.0:22222}"
: "${RTPENGINE_PORT_MIN:=30000}"
: "${RTPENGINE_PORT_MAX:=30100}"
: "${RTPENGINE_LOG_LEVEL:=6}"

if [ -n "${RTPENGINE_EXTERNAL_IP:-}" ]; then
    interface="eth0!${RTPENGINE_EXTERNAL_IP}"
else
    interface="eth0"
fi

# --table=-1 forces userspace forwarding: the kernel module cannot load in a
# container. --config-file=none ignores the packaged /etc/rtpengine config so
# the container settings are the only source of truth.
exec rtpengine \
    --foreground \
    --config-file=none \
    --interface="$interface" \
    --listen-ng="$RTPENGINE_LISTEN_NG" \
    --port-min="$RTPENGINE_PORT_MIN" \
    --port-max="$RTPENGINE_PORT_MAX" \
    --table=-1 \
    --log-stderr \
    --log-level="$RTPENGINE_LOG_LEVEL"
