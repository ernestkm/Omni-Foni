#!/bin/sh
# Render the small set of environment-driven FreeSWITCH settings, then hand
# over to the upstream image entrypoint (which starts freeswitch and traps
# SIGTERM). The image entrypoint only copies its vanilla config when
# /etc/freeswitch/freeswitch.xml is absent, so our rendered tree wins.
set -eu

CONF=/etc/freeswitch
TMPL=/etc/freeswitch-tmpl

xml_escape() {
  printf '%s' "$1" | sed -e 's/&/\&amp;/g' -e 's/</\&lt;/g' -e 's/>/\&gt;/g' -e 's/"/\&quot;/g'
}

: "${FREESWITCH_DOMAIN:=ofcf.hostedservices.cloud}"
: "${FREESWITCH_DEFAULT_PASSWORD:=change-me}"
: "${FREESWITCH_ESL_PASSWORD:=ClueCon}"
: "${FREESWITCH_EXTERNAL_IP:=auto}"
: "${FREESWITCH_CARRIER_HOST:=}"
: "${FREESWITCH_CARRIER_REALM:=}"
: "${FREESWITCH_CARRIER_USERNAME:=}"
: "${FREESWITCH_CARRIER_PASSWORD:=}"
: "${FREESWITCH_CARRIER_FROM_DOMAIN:=}"
: "${FREESWITCH_CARRIER_REGISTER:=false}"
: "${FREESWITCH_CODECS:=PCMU,PCMA,G722,OPUS}"
: "${FREESWITCH_CARRIER_CODECS:=}"
# Media capacity guardrail. One bridged call holds two SIP sessions (one per
# leg) and four RTP/RTCP ports; the default matches the 101-port range
# published in compose. Raising it without widening the port range lets
# FreeSWITCH accept calls it has no media ports for.
: "${FREESWITCH_MAX_SESSIONS:=100}"
: "${FREESWITCH_SESSIONS_PER_SECOND:=30}"

# The media image supports these; an unknown or empty list fails the boot
# instead of silently negotiating a codec nobody meant to allow.
valid_codecs() {
  [ -n "$1" ] || return 1
  _ifs=$IFS
  IFS=,
  for c in $1; do
    case "$c" in
      PCMU|PCMA|G722|G729|OPUS|GSM|iLBC|AMR|AMR-WB|SPEEX) ;;
      *) IFS=$_ifs; return 1 ;;
    esac
  done
  IFS=$_ifs
  return 0
}
if ! valid_codecs "$FREESWITCH_CODECS"; then
  echo "FREESWITCH_CODECS must be a comma list of PCMU,PCMA,G722,G729,OPUS,GSM,iLBC,AMR,AMR-WB,SPEEX" >&2
  exit 1
fi
if [ -n "$FREESWITCH_CARRIER_CODECS" ] && ! valid_codecs "$FREESWITCH_CARRIER_CODECS"; then
  echo "FREESWITCH_CARRIER_CODECS must be empty or a comma list of supported codecs" >&2
  exit 1
fi

case "$FREESWITCH_MAX_SESSIONS" in
  ''|*[!0-9]*) echo "FREESWITCH_MAX_SESSIONS must be a positive integer" >&2; exit 1 ;;
esac
[ "$FREESWITCH_MAX_SESSIONS" -gt 0 ] || { echo "FREESWITCH_MAX_SESSIONS must be a positive integer" >&2; exit 1; }
case "$FREESWITCH_SESSIONS_PER_SECOND" in
  ''|*[!0-9]*) echo "FREESWITCH_SESSIONS_PER_SECOND must be a positive integer" >&2; exit 1 ;;
esac
[ "$FREESWITCH_SESSIONS_PER_SECOND" -gt 0 ] || { echo "FREESWITCH_SESSIONS_PER_SECOND must be a positive integer" >&2; exit 1; }

case "$FREESWITCH_CARRIER_REGISTER" in
  true|false) ;;
  *) echo "FREESWITCH_CARRIER_REGISTER must be true or false" >&2; exit 1 ;;
esac

mkdir -p "$CONF" "$CONF/dialplan/public" /var/log/freeswitch /var/run/freeswitch
cp -a "$TMPL"/. "$CONF"/
# Apply the capacity guardrail to the switch core config.
sed -i -E "s/(name=\"max-sessions\" value=\")[0-9]+/\1$FREESWITCH_MAX_SESSIONS/; s/(name=\"sessions-per-second\" value=\")[0-9]+/\1$FREESWITCH_SESSIONS_PER_SECOND/" \
  "$CONF/autoload_configs/switch.conf.xml"

{
  printf '<include>\n'
  printf '  <X-PRE-PROCESS cmd="set" data="default_password=%s"/>\n' "$(xml_escape "$FREESWITCH_DEFAULT_PASSWORD")"
  printf '  <X-PRE-PROCESS cmd="set" data="esl_password=%s"/>\n' "$(xml_escape "$FREESWITCH_ESL_PASSWORD")"
  printf '  <X-PRE-PROCESS cmd="set" data="disable_system_api_commands=true"/>\n'
  printf '  <X-PRE-PROCESS cmd="set" data="domain=%s"/>\n' "$(xml_escape "$FREESWITCH_DOMAIN")"
  printf '  <X-PRE-PROCESS cmd="set" data="domain_name=$${domain}"/>\n'
  printf '  <X-PRE-PROCESS cmd="set" data="global_codec_prefs=%s"/>\n' "$(xml_escape "$FREESWITCH_CODECS")"
  printf '  <X-PRE-PROCESS cmd="set" data="outbound_codec_prefs=%s"/>\n' "$(xml_escape "$FREESWITCH_CODECS")"
  printf '  <X-PRE-PROCESS cmd="set" data="internal_auth_calls=false"/>\n'
  printf '  <X-PRE-PROCESS cmd="set" data="internal_sip_port=5080"/>\n'
  printf '  <X-PRE-PROCESS cmd="set" data="internal_tls_port=5081"/>\n'
  printf '  <X-PRE-PROCESS cmd="set" data="internal_ssl_enable=false"/>\n'
  printf '  <X-PRE-PROCESS cmd="set" data="external_rtp_ip=%s"/>\n' "$(xml_escape "$FREESWITCH_EXTERNAL_IP")"
  printf '  <X-PRE-PROCESS cmd="set" data="external_sip_ip=%s"/>\n' "$(xml_escape "$FREESWITCH_EXTERNAL_IP")"
  printf '  <X-PRE-PROCESS cmd="set" data="hold_music=silence_stream://-1"/>\n'
  printf '  <X-PRE-PROCESS cmd="set" data="sip_tls_version=tlsv1.2"/>\n'
  printf '  <X-PRE-PROCESS cmd="set" data="sip_tls_ciphers=ECDHE+AESGCM:ECDHE+CHACHA20:DHE+AESGCM:!aNULL:!MD5"/>\n'
  printf '</include>\n'
} > "$CONF/vars.xml"

if [ -n "$FREESWITCH_CARRIER_HOST" ]; then
  : "${FREESWITCH_CARRIER_REALM:=$FREESWITCH_CARRIER_HOST}"
  : "${FREESWITCH_CARRIER_FROM_DOMAIN:=$FREESWITCH_CARRIER_REALM}"

  {
    printf '<gateway name="carrier">\n'
    printf '  <param name="proxy" value="%s"/>\n' "$(xml_escape "$FREESWITCH_CARRIER_HOST")"
    printf '  <param name="realm" value="%s"/>\n' "$(xml_escape "$FREESWITCH_CARRIER_REALM")"
    printf '  <param name="username" value="%s"/>\n' "$(xml_escape "$FREESWITCH_CARRIER_USERNAME")"
    printf '  <param name="password" value="%s"/>\n' "$(xml_escape "$FREESWITCH_CARRIER_PASSWORD")"
    printf '  <param name="from-user" value="%s"/>\n' "$(xml_escape "$FREESWITCH_CARRIER_USERNAME")"
    printf '  <param name="from-domain" value="%s"/>\n' "$(xml_escape "$FREESWITCH_CARRIER_FROM_DOMAIN")"
    printf '  <param name="register" value="%s"/>\n' "$FREESWITCH_CARRIER_REGISTER"
    printf '  <param name="expire-seconds" value="60"/>\n'
    printf '  <param name="retry-seconds" value="30"/>\n'
    printf '</gateway>\n'
  } > "$CONF/sip_profiles/carrier_gateway.xml"

  {
    printf '<include>\n'
    printf '  <extension name="carrier-out">\n'
    printf '    <condition field="destination_number" expression="^(\\+?[0-9]{3,20})$">\n'
    printf '      <action application="set" data="hangup_after_bridge=true"/>\n'
    printf '      <action application="set" data="continue_on_fail=false"/>\n'
    if [ -n "$FREESWITCH_CARRIER_CODECS" ]; then
      printf '      <action application="export" data="absolute_codec_string=%s"/>\n' "$(xml_escape "$FREESWITCH_CARRIER_CODECS")"
    fi
    printf '      <action application="bridge" data="sofia/gateway/carrier/$1"/>\n'
    printf '    </condition>\n'
    printf '  </extension>\n'
    printf '</include>\n'
  } > "$CONF/dialplan/public/00_carrier.xml"
else
  printf '<!-- FREESWITCH_CARRIER_HOST is unset: no carrier gateway -->\n' > "$CONF/sip_profiles/carrier_gateway.xml"
  printf '<!-- FREESWITCH_CARRIER_HOST is unset: no carrier route -->\n' > "$CONF/dialplan/public/00_carrier.xml"
fi

exec /entrypoint.sh
