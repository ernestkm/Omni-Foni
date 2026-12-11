#!/bin/sh
# Render the Kamailio config from the environment (DB URL, SIP domain), then
# run it. The template keeps secrets out of the committed file.
set -eu
: "${KAMAILIO_DB_URL:?KAMAILIO_DB_URL is required}"
: "${SIP_DOMAIN:=localhost}"
sed -e "s|__KAMAILIO_DB_URL__|${KAMAILIO_DB_URL}|g" \
    -e "s|__SIP_DOMAIN__|${SIP_DOMAIN}|g" \
    /etc/kamailio/kamailio.cfg > /tmp/kamailio.cfg
exec kamailio -DD -E -m "${SHM_MEMORY:-64}" -M "${PKG_MEMORY:-8}" -f /tmp/kamailio.cfg
