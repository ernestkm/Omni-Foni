#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."

fail() { echo "FAIL: $1" >&2; exit 1; }

# Host port of the reports HTTP facade (the dev stack may remap it when the
# production project owns 50062).
reports_http="${REPORTS_HTTP:-http://localhost:50062}"

for c in postgres valkey kafka clickhouse jaeger; do
  h=$(docker inspect --format '{{.State.Health.Status}}' "omni-fon-$c-1" 2>/dev/null || echo missing)
  [ "$h" = "healthy" ] || fail "$c not healthy ($h)"
  echo "ok: $c healthy"
done

docker exec omni-fon-postgres-1 psql -U postgres -At -c "SELECT 1 FROM pg_database WHERE datname='charging'" | grep -q 1 || fail "charging DB missing"

docker exec omni-fon-postgres-1 psql -U postgres -At -c "SELECT 1 FROM pg_database WHERE datname='notifications'" | grep -q 1 || docker exec omni-fon-postgres-1 createdb -U postgres notifications

dbs=$(docker exec omni-fon-postgres-1 psql -U postgres -At -c "SELECT count(*) FROM pg_database WHERE datistemplate=false AND datname IN ('identity','catalogue','charging','billing','payments','routing','sbc','fraud','mediation','reports_sched','notifications','mnogateway')")
[ "$dbs" = "12" ] || fail "expected 12 context databases, got $dbs"

docker exec omni-fon-valkey-1 valkey-cli ping | grep -q PONG || fail "valkey"
curl -fsS http://localhost:8123/ping >/dev/null || fail "clickhouse"
docker exec omni-fon-kafka-1 /opt/kafka/bin/kafka-topics.sh --bootstrap-server localhost:9092 --list >/dev/null 2>&1 || fail "kafka"

for s in charging switching mediation billing payments identity routing sbc fraud reconciliation reports notifications mnogateway mailpit kamailio rtpengine rtpengine-2 sipedge sipuas; do
  st=$(docker inspect --format '{{.State.Status}}' "omni-fon-$s-1" 2>/dev/null || echo missing)
  [ "$st" = "running" ] || fail "$s not running ($st)"
  echo "ok: $s running"
done

tid=$(docker exec omni-fon-postgres-1 psql -U postgres -d identity -qAt -c "SELECT tenant_id FROM tenants WHERE name='smoke' LIMIT 1")
if [ -z "$tid" ]; then
  tid=$(docker exec omni-fon-postgres-1 psql -U postgres -d identity -qAt -c "INSERT INTO tenants(name) VALUES ('smoke') RETURNING tenant_id")
fi
uid=$(docker exec omni-fon-postgres-1 psql -U postgres -d identity -qAt -c "INSERT INTO users(tenant_id,email,password_hash,role) VALUES ('$tid','smoke@local','x','admin') ON CONFLICT (email) DO UPDATE SET tenant_id=EXCLUDED.tenant_id RETURNING user_id")
docker exec omni-fon-postgres-1 psql -U postgres -d identity -qAt -c "INSERT INTO sessions(token,user_id,expires_at) VALUES ('tok-smoke','$uid',now()+interval '1 hour') ON CONFLICT (token) DO UPDATE SET expires_at=now()+interval '1 hour'" >/dev/null
docker exec omni-fon-postgres-1 psql -U postgres -d catalogue -qAt -c "INSERT INTO rates(prefix,rate_per_sec) VALUES ('2782',0.010000) ON CONFLICT (prefix) DO UPDATE SET rate_per_sec=EXCLUDED.rate_per_sec" >/dev/null
docker exec omni-fon-postgres-1 psql -U postgres -d catalogue -qAt -c "INSERT INTO rates(prefix,rate_per_sec) VALUES ('2788',5.000000) ON CONFLICT (prefix) DO UPDATE SET rate_per_sec=EXCLUDED.rate_per_sec" >/dev/null
docker exec omni-fon-postgres-1 psql -U postgres -d charging -qAt -c "INSERT INTO accounts(account_id,kind,balance,credit_limit) VALUES ('acc-smoke-live','prepaid',100000,0) ON CONFLICT (account_id) DO UPDATE SET balance=EXCLUDED.balance, kind='prepaid', credit_limit=0" >/dev/null
docker exec omni-fon-postgres-1 psql -U postgres -d charging -qAt -c "INSERT INTO accounts(account_id,kind,balance,credit_limit) VALUES ('acc-sip-smoke','prepaid',100000,0) ON CONFLICT (account_id) DO UPDATE SET balance=EXCLUDED.balance, kind='prepaid', credit_limit=0" >/dev/null
docker exec omni-fon-postgres-1 psql -U postgres -d routing -qAt -c "INSERT INTO trunks(trunk_id,enabled,target_uri) VALUES ('trunk-sip',true,'sip:sipuas:5060') ON CONFLICT (trunk_id) DO UPDATE SET enabled=true, target_uri=EXCLUDED.target_uri" >/dev/null
docker exec omni-fon-postgres-1 psql -U postgres -d routing -qAt -c "INSERT INTO lcr_routes(prefix,trunk_id,cost_per_sec) VALUES ('2782','trunk-sip',1) ON CONFLICT (prefix,trunk_id) DO UPDATE SET cost_per_sec=EXCLUDED.cost_per_sec" >/dev/null
docker exec omni-fon-postgres-1 psql -U postgres -d routing -qAt -c "INSERT INTO lcr_routes(prefix,trunk_id,cost_per_sec) VALUES ('2788','trunk-sip',1) ON CONFLICT (prefix,trunk_id) DO UPDATE SET cost_per_sec=EXCLUDED.cost_per_sec" >/dev/null
docker exec omni-fon-postgres-1 psql -U postgres -d routing -qAt -c "INSERT INTO trunks(trunk_id,enabled) VALUES ('trunk-smoke',true) ON CONFLICT (trunk_id) DO UPDATE SET enabled=true" >/dev/null
docker exec omni-fon-postgres-1 psql -U postgres -d routing -qAt -c "INSERT INTO lcr_routes(prefix,trunk_id,cost_per_sec) VALUES ('2782','trunk-smoke',1) ON CONFLICT (prefix,trunk_id) DO UPDATE SET cost_per_sec=EXCLUDED.cost_per_sec" >/dev/null
docker exec omni-fon-postgres-1 psql -U postgres -d sbc -qAt -c "INSERT INTO barring_rules(match_type,prefix,action) SELECT 'destination','27829990','deny' WHERE NOT EXISTS (SELECT 1 FROM barring_rules WHERE match_type='destination' AND prefix='27829990' AND action='deny')" >/dev/null
docker exec omni-fon-postgres-1 psql -U postgres -d fraud -qAt -c "INSERT INTO fraud_controls(account_id,max_calls_per_day,max_calls_per_prefix_day,enabled) VALUES ('acc-smoke-fraud',1,NULL,true) ON CONFLICT (account_id) DO UPDATE SET max_calls_per_day=EXCLUDED.max_calls_per_day, max_calls_per_prefix_day=EXCLUDED.max_calls_per_prefix_day, enabled=true" >/dev/null
docker exec omni-fon-postgres-1 psql -U postgres -d fraud -qAt -c "INSERT INTO risk_prefixes(prefix,weight) VALUES ('900',30) ON CONFLICT (prefix) DO UPDATE SET weight=EXCLUDED.weight" >/dev/null
docker exec omni-fon-postgres-1 psql -U postgres -d identity -qAt -c "INSERT INTO accounts(account_id,tenant_id,created_by) VALUES ('acc-smoke-live','$tid','$uid') ON CONFLICT (account_id) DO UPDATE SET tenant_id=EXCLUDED.tenant_id, created_by=EXCLUDED.created_by" >/dev/null
docker exec omni-fon-postgres-1 psql -U postgres -d identity -qAt -c "INSERT INTO accounts(account_id,tenant_id,created_by) VALUES ('acc-sip-smoke','$tid','$uid') ON CONFLICT (account_id) DO UPDATE SET tenant_id=EXCLUDED.tenant_id, created_by=EXCLUDED.created_by" >/dev/null
csv=$(curl -fsS -H 'Authorization: Bearer tok-smoke' "$reports_http/reports/cdrs?from=2026-01-01&to=2026-01-02&tenant_id=$tid&format=csv")
hdr=${csv%%$'\n'*}
[ "$hdr" = "call_id,account_id,destination,cli,started_at_ms,ended_at_ms,charged_seconds,end_reason,trunk_id,rate_per_sec,amount_minor,rate_missing,answer_state,answered_at_ms,pdd_ms,acd_seconds" ] || fail "reports csv"
echo "ok: reports csv"

# MVNE onboarding: the seeded admin session drives identity through Kamailio's
# wget (identity has no published host port in this gate). One idempotent flow
# creates the MVNO tenant, its admin, a commission rule and a sender profile.
mvne_name="mvne-smoke-$(date +%s%N)"
mvne_body="{\"tenant_name\":\"$mvne_name\",\"admin_email\":\"$mvne_name@local\",\"admin_password\":\"hunter2hunter2\",\"from_address\":\"noreply@$mvne_name.local\",\"commission_rate_bps\":250}"
mvne_out=$(docker exec omni-fon-kamailio-1 wget -qO- \
  --header="Authorization: Bearer tok-smoke" --header="Idempotency-Key: $mvne_name" \
  --post-data="$mvne_body" http://identity:50056/mvnx/tenants/onboard 2>&1) || fail "mvne onboarding"
echo "$mvne_out" | grep -q '"tenant_id"' || fail "mvne onboarding: $mvne_out"
docker exec omni-fon-postgres-1 psql -U postgres -d identity -qAt -c \
  "SELECT count(*) FROM tenants WHERE name='$mvne_name' AND tenant_class='mvno'" | grep -qx 1 || fail "mvne tenant not created"
echo "ok: mvne"

# FTTx: create an access line and an FNO operation through the catalogue and
# mnogateway HTTP facades (both reached inside the compose network), then a
# rate card. The seeded admin session is the same one used for MVNE.
fttx_tag="fttx-$(date +%s%N)"
fttx_body="{\"tenant_id\":\"$tid\",\"fttx_type\":\"ftth\",\"fno_code\":\"openserve\",\"circuit_id\":\"$fttx_tag\",\"street_address\":\"1 Smoke Street\",\"ont_serial\":\"ONT-$fttx_tag\"}"
fttx_out=$(docker exec omni-fon-kamailio-1 wget -qO-   --header="Authorization: Bearer tok-smoke" --header="Idempotency-Key: $fttx_tag"   --post-data="$fttx_body" http://catalogue:50065/fttx-accesses 2>&1) || fail "fttx create"
fttx_id=$(echo "$fttx_out" | sed -n 's/.*"access_id":"\([^"]*\)".*/\1/p')
[ -n "$fttx_id" ] || fail "fttx create: $fttx_out"
docker exec omni-fon-kamailio-1 wget -qO-   --header="Authorization: Bearer tok-smoke" "http://catalogue:50065/fttx-accesses?fttx_type=ftth" \
  | grep -q "$fttx_tag" || fail "fttx list"
fno_body="{\"fno_code\":\"openserve\",\"operation\":\"check_coverage\",\"idempotency_key\":\"$fttx_tag\",\"subject_id\":\"$fttx_tag\",\"payload_json\":\"{}\"}"
docker exec omni-fon-kamailio-1 wget -qO-   --header="Authorization: Bearer tok-smoke" --post-data="$fno_body" \
  http://mnogateway:50074/fno-operations | grep -q '"request_id"' || fail "fno operation"
docker exec omni-fon-kamailio-1 wget -qO-   --header="Authorization: Bearer tok-smoke" \
  --post-data='{"fttx_type":"ftth","speed_profile":"smoke","monthly_rental_minor":1000,"wholesale_rate_minor":"1","retail_rate_minor":"2"}' \
  http://catalogue:50065/fttx-rates | grep -q '"rate_id"' || fail "fttx rate card"
echo "ok: fttx"

(cd services/reconciliation && go run ./cmd/smokerecon) || fail "reconciliation probe"
(cd services/reports && go run ./cmd/smokereports) || fail "reports probe"
(cd services/reports && go run ./cmd/smokelive) || fail "live calls probe"
(cd services/fraud && go run ./cmd/fraudsmoke) || fail "fraud probe"
# SIP reachability depends on how the stack was started: another compose
# project may own the published 5060, the dev override remaps it, and the sip
# subnet gateway moves with it. Everything is therefore derived from the
# running container:
#   target  = Kamailio's sip-network address whenever this host can route that
#             subnet, so the INVITE and the edge's in-dialog BYE form one
#             conntrack pair and a DROP-by-default host firewall still lets the
#             reply through. The published host port is only a fallback.
#   contact = the sip network gateway, which is also the source address sipedge
#             sees for host traffic, so SIPEDGE_TRUNK_ACCOUNTS must map it.
nets() { docker inspect "$1" --format '{{range $k, $v := .NetworkSettings.Networks}}{{$k}}{{"\n"}}{{end}}'; }
sip_net=""
fallback_net=""
for n in $(nets omni-fon-kamailio-1); do
  nets omni-fon-sipedge-1 | grep -Fxq "$n" || continue
  [ -n "$fallback_net" ] || fallback_net=$n
  case "$n" in *sip*) sip_net=$n; break ;; esac
done
[ -n "$sip_net" ] || sip_net=$fallback_net
[ -n "$sip_net" ] || fail "kamailio and sipedge share no docker network"
sip_ip=$(docker inspect omni-fon-kamailio-1 --format '{{range $k, $v := .NetworkSettings.Networks}}{{if eq $k "'"$sip_net"'"}}{{$v.IPAddress}}{{end}}{{end}}')
sip_gw=$(docker inspect omni-fon-kamailio-1 --format '{{range $k, $v := .NetworkSettings.Networks}}{{if eq $k "'"$sip_net"'"}}{{$v.Gateway}}{{end}}{{end}}')
if [ -z "$sip_ip" ] || [ -z "$sip_gw" ]; then
  fail "cannot resolve kamailio addresses on network '$sip_net'"
fi
sip_target="$sip_ip:5060"
if ! ip -4 route get "$sip_ip" >/dev/null 2>&1; then
  sip_port=$(docker port omni-fon-kamailio-1 5060/udp | awk -F: 'NF > 1 && !found { p = $NF; found = 1 } END { print p }')
  [ -n "$sip_port" ] || fail "kamailio is not routable from this host and publishes no 5060/udp port"
  sip_target="127.0.0.1:$sip_port"
fi
trunk_accounts=$(docker inspect omni-fon-sipedge-1 --format '{{range .Config.Env}}{{println .}}{{end}}' | sed -n 's/^SIPEDGE_TRUNK_ACCOUNTS=//p')
case ",$trunk_accounts" in
  *"$sip_gw="*) ;;
  *) fail "sipedge has no trunk account for sip gateway $sip_gw (SIPEDGE_TRUNK_ACCOUNTS=$trunk_accounts)" ;;
esac
export SIP_SMOKE_TARGET="$sip_target"
export SIP_SMOKE_CONTACT_HOST="$sip_gw"
# The media relays advertise their own addresses on the sip network, so the
# answer SDP must name one of them (proves the SDP actually crossed rtpengine).
rtp_ips=""
for relay in omni-fon-rtpengine-1 omni-fon-rtpengine-2-1; do
  ip=$(docker inspect "$relay" --format '{{range $k, $v := .NetworkSettings.Networks}}{{if eq $k "'"$sip_net"'"}}{{$v.IPAddress}}{{end}}{{end}}')
  [ -n "$ip" ] || fail "cannot resolve $relay address on network '$sip_net'"
  rtp_ips="${rtp_ips:+$rtp_ips,}$ip"
done
export SIP_SMOKE_EXPECT_MEDIA_HOST="$rtp_ips"
echo "ok: sip targets ($sip_target via $sip_gw, media $rtp_ips)"

sip_call="smoke-sip-$(date +%s%N)"
sip_before=$(docker exec omni-fon-postgres-1 psql -U postgres -d charging -At -c "SELECT count(*) FROM sessions WHERE account_id='acc-sip-smoke'")
(cd services/sipedge && SIP_SMOKE_CALL_ID="$sip_call" SIP_SMOKE_DEST=27821110000 go run ./cmd/sipsmoke >/dev/null) || fail "sip probe (target $SIP_SMOKE_TARGET, contact $SIP_SMOKE_CONTACT_HOST)"
sip_after=$(docker exec omni-fon-postgres-1 psql -U postgres -d charging -At -c "SELECT count(*) FROM sessions WHERE account_id='acc-sip-smoke'")
[ "${sip_after:-0}" -gt "${sip_before:-0}" ] || fail "sip call not billed"
echo "ok: sip ($sip_call)"
sip_deny_call="smoke-deny-$(date +%s%N)"
sip_deny_out=$(cd services/sipedge && SIP_SMOKE_CALL_ID="$sip_deny_call" SIP_SMOKE_DEST=27829990000 SIP_SMOKE_MODE=deny go run ./cmd/sipsmoke) || fail "sip deny probe (target $SIP_SMOKE_TARGET, contact $SIP_SMOKE_CONTACT_HOST)"
echo "$sip_deny_out" | grep -q "^call_id=$sip_deny_call$" || fail "sip deny call id"
echo "$sip_deny_out" | grep -q '^reason=barring_destination$' || fail "sip deny reason"
echo "ok: sip deny"
docker exec omni-fon-postgres-1 psql -U postgres -d charging -qAt -c "UPDATE accounts SET balance=10 WHERE account_id='acc-sip-smoke'" >/dev/null
(cd services/sipedge && SIP_SMOKE_CALL_ID="smoke-exhaust-$(date +%s%N)" SIP_SMOKE_DEST=27881110000 SIP_SMOKE_MODE=exhaust go run ./cmd/sipsmoke >/dev/null) || fail "sip exhaust probe (target $SIP_SMOKE_TARGET, contact $SIP_SMOKE_CONTACT_HOST)"
echo "ok: sip exhaust"

# Call-quality live proof: one answered CDR, one cancelled (unanswered) CDR and
# one historical row without answer fields. The first two go through the SIP
# edge, switching, the OCS, Kafka mediation and the reports ClickHouse store;
# the legacy row is inserted exactly as a pre-slice row would look (defaults).
qos_from=2019-01-01
qos_to=2030-01-01
ch() { docker exec omni-fon-clickhouse-1 clickhouse-client --query "$1"; }
# wait_cdr <destination> <extra SQL predicate>: polls until the mediated CDR is
# stored, then prints its count.
wait_cdr() {
  local i n
  for i in $(seq 1 60); do
    n=$(ch "SELECT count() FROM reports.cdrs FINAL WHERE destination='$1' AND $2")
    if [ "${n:-0}" -gt 0 ]; then echo "$n"; return 0; fi
    sleep 1
  done
  return 1
}
docker exec omni-fon-postgres-1 psql -U postgres -d charging -qAt -c "UPDATE accounts SET balance=100000 WHERE account_id='acc-sip-smoke'" >/dev/null
qos_ans_dest="2782111$(date +%s%N)"
(cd services/sipedge && SIP_SMOKE_CALL_ID="smoke-qos-answer-$(date +%s%N)" SIP_SMOKE_DEST="$qos_ans_dest" go run ./cmd/sipsmoke >/dev/null) || fail "qos answered sip probe"
wait_cdr "$qos_ans_dest" "answer_state='answered' AND toUnixTimestamp64Milli(answered_at) > toUnixTimestamp64Milli(started_at)" >/dev/null || fail "answered CDR not mediated/stored"
echo "ok: qos answered cdr"

docker exec omni-fon-postgres-1 psql -U postgres -d routing -qAt -c "INSERT INTO trunks(trunk_id,enabled,target_uri) VALUES ('trunk-blackhole',true,'sip:192.0.2.1:5060') ON CONFLICT (trunk_id) DO UPDATE SET enabled=true, target_uri=EXCLUDED.target_uri" >/dev/null
docker exec omni-fon-postgres-1 psql -U postgres -d routing -qAt -c "INSERT INTO lcr_routes(prefix,trunk_id,cost_per_sec) VALUES ('27829991','trunk-blackhole',1) ON CONFLICT (prefix,trunk_id) DO UPDATE SET cost_per_sec=EXCLUDED.cost_per_sec" >/dev/null
docker exec omni-fon-postgres-1 psql -U postgres -d charging -qAt -c "UPDATE accounts SET balance=100000 WHERE account_id='acc-sip-smoke'" >/dev/null
qos_cancel_dest="27829991$(date +%s%N)"
(cd services/sipedge && SIP_SMOKE_CALL_ID="smoke-qos-cancel-$(date +%s%N)" SIP_SMOKE_DEST="$qos_cancel_dest" SIP_SMOKE_MODE=cancel go run ./cmd/sipsmoke >/dev/null) || fail "qos cancelled sip probe"
wait_cdr "$qos_cancel_dest" "answer_state='unanswered' AND end_reason='cancelled'" >/dev/null || fail "cancelled CDR not mediated/stored"
echo "ok: qos cancelled cdr"

# The row is a day old, not a 2020 row: the reports table carries a 90-day TTL
# now, so an expired row would never be readable and the defaults would go
# untested. Inserted without the answer columns, exactly as a pre-slice row
# would look, under a fresh call id so repeated smoke runs never collide.
legacy_call="smoke-legacy-unknown-$(date +%s%N)"
ch "INSERT INTO reports.cdrs (call_id,account_id,destination,cli,started_at,ended_at,charged_seconds,end_reason,trunk_id,rate_per_sec,amount_minor,rate_missing) VALUES ('$legacy_call','acc-sip-smoke','27820000009','',now64(3) - INTERVAL 1 DAY,now64(3) - INTERVAL 1 DAY + INTERVAL 1 MINUTE,60,'normal','',0.01,0,false)" >/dev/null
legacy=$(ch "SELECT answer_state, toUnixTimestamp64Milli(answered_at) FROM reports.cdrs FINAL WHERE call_id='$legacy_call'")
[ "$legacy" = $'unknown\t0' ] || fail "legacy CDR is not unknown/zero ($legacy)"
echo "ok: qos historical unknown cdr"

# gRPC, HTTP JSON and CSV must agree on the same account/window. The window
# spans the smoke calls and the day-old legacy row, so all three states count.
(cd services/reports && REPORTS_ADDR=localhost:50061 SMOKE_QOS_FROM="$qos_from" SMOKE_QOS_TO="$qos_to" SMOKE_QOS_ACCOUNT=acc-sip-smoke go run ./cmd/smokeqos >/tmp/qos-grpc.txt) || fail "qos grpc probe"
curl -fsS -H 'Authorization: Bearer tok-smoke' "$reports_http/reports/qos?from=$qos_from&to=$qos_to&tenant_id=$tid&account_id=acc-sip-smoke&group_by=account" -o /tmp/qos-http.json || fail "qos http probe"
curl -fsS -H 'Authorization: Bearer tok-smoke' "$reports_http/reports/qos?from=$qos_from&to=$qos_to&tenant_id=$tid&account_id=acc-sip-smoke&group_by=account&format=csv" -o /tmp/qos.csv || fail "qos csv probe"
python3 - /tmp/qos-grpc.txt /tmp/qos-http.json /tmp/qos.csv <<'PY' || fail "qos grpc/http/csv disagree"
import csv, json, sys
g = dict(kv.split("=", 1) for kv in open(sys.argv[1]).read().split())
h = json.load(open(sys.argv[2]))["totals"]
rows = list(csv.DictReader(open(sys.argv[3])))
total = next(r for r in rows if r["key"] == "TOTAL")
counts = [("attempts", "attempts", "attempts"), ("answered", "answered_calls", "answered_calls"),
          ("unanswered", "unanswered_calls", "unanswered_calls"), ("unknown", "unknown_calls", "unknown_calls"),
          ("known", "known_attempts", "known_attempts")]
for gk, hk, ck in counts:
    vals = (int(g[gk]), int(h[hk]), int(total[ck]))
    assert len(set(vals)) == 1, (gk, vals)
assert int(g["answered"]) >= 1 and int(g["unanswered"]) >= 1 and int(g["unknown"]) >= 1, g
answered = int(g["answered"])
def num(v):
    return None if v in ("", None) else float(v)
for gk, hk, ck in [("asr", "asr", "asr"), ("acd", "acd_seconds", "acd_seconds"),
                   ("pdd_avg", "pdd_avg_ms", "pdd_avg_ms")]:
    vals = (num(g[gk]), num(h[hk]), num(total[ck]))
    present = [v for v in vals if v is not None]
    if answered >= 1:
        assert len(present) == len(vals), (gk, vals)
    else:
        assert len(present) == 0, (gk, vals)
    if present:
        assert max(present) - min(present) < 1e-9, (gk, vals)
for gk, hk, ck in [("pdd95", "pdd_p95_ms", "pdd_p95_ms")]:
    vals = (g[gk], "" if h[hk] is None else str(h[hk]), total[ck])
    assert len(set(vals)) == 1, (gk, vals)
    if answered >= 1:
        assert all(v != "" for v in vals), (gk, vals)
PY
echo "ok: qos grpc=http=csv"

curl -fsS -X DELETE http://localhost:8025/api/v1/messages >/dev/null || fail "mailpit reset"

sched=$(curl -fsS -X POST -H 'Authorization: Bearer tok-smoke' -H 'Content-Type: application/json' \
  -d '{"report_kind":"cdrs","window_kind":"previous_month","frequency":"daily","at_hour":0,"at_minute":0}' \
  "$reports_http/scheduled-reports?tenant_id=$tid")
sid=$(echo "$sched" | sed -E 's/.*"schedule_id":"([^"]+)".*/\1/')
[ -n "$sid" ] || fail "scheduled report create"
code=$(curl -sS -o /tmp/sched-run.json -w '%{http_code}' -X POST -H 'Authorization: Bearer tok-smoke' \
  "$reports_http/scheduled-reports/$sid/run?tenant_id=$tid")
[ "$code" = "202" ] || fail "scheduled report run ($code)"
aid=$(sed -E 's/.*"artifact_id":"([^"]+)".*/\1/' /tmp/sched-run.json)
[ -n "$aid" ] || fail "scheduled report artifact"
curl -fsS -D /tmp/sched-hdr.txt -o /tmp/sched.csv -H 'Authorization: Bearer tok-smoke' \
  "$reports_http/scheduled-reports/$sid/artifacts/$aid/download?tenant_id=$tid" || fail "scheduled report download"
hdr=$(head -n 1 /tmp/sched.csv)
[ "$hdr" = "call_id,account_id,destination,cli,started_at_ms,ended_at_ms,charged_seconds,end_reason,trunk_id,rate_per_sec,amount_minor,rate_missing,answer_state,answered_at_ms,pdd_ms,acd_seconds" ] || fail "scheduled report csv"
grep -qi '^content-disposition: attachment' /tmp/sched-hdr.txt || fail "scheduled report headers"
echo "ok: scheduled report"

mid=""
for _ in $(seq 1 30); do
  mid=$(curl -fsS http://localhost:8025/api/v1/messages | grep -o '"ID":"[^"]*"' | head -n1 | cut -d'"' -f4 || true)
  [ -n "$mid" ] && break
  sleep 1
done
[ -n "$mid" ] || fail "notification email missing"
msg=$(curl -fsS "http://localhost:8025/api/v1/message/$mid")
msg=$(printf '%s' "$msg" | sed 's/\\u0026/\&/g')
link=$(printf '%s' "$msg" | grep -oE 'https?://[^/]+/scheduled-reports/[^"\\ ]+/download\?[^"\\ ]+' | head -n1 || true)
[ -n "$link" ] || fail "notification link missing"
curl -fsS "$link" -o /tmp/notified.csv || fail "notification link download"
hdr=$(head -n 1 /tmp/notified.csv)
[ "$hdr" = "call_id,account_id,destination,cli,started_at_ms,ended_at_ms,charged_seconds,end_reason,trunk_id,rate_per_sec,amount_minor,rate_missing,answer_state,answered_at_ms,pdd_ms,acd_seconds" ] || fail "notification csv"
echo "ok: notification email"

# One scheduled QoS artifact (same header, TOTAL row) and its notification.
curl -fsS -X DELETE http://localhost:8025/api/v1/messages >/dev/null || fail "mailpit reset (qos)"
qos_sched=$(curl -fsS -X POST -H 'Authorization: Bearer tok-smoke' -H 'Content-Type: application/json' \
  -d '{"report_kind":"qos","group_by":"account","window_kind":"last_day","frequency":"daily","at_hour":0,"at_minute":0,"account_ids":["acc-sip-smoke"]}' \
  "$reports_http/scheduled-reports?tenant_id=$tid")
qid=$(echo "$qos_sched" | sed -E 's/.*"schedule_id":"([^"]+)".*/\1/')
[ -n "$qid" ] || fail "scheduled qos create"
code=$(curl -sS -o /tmp/qos-sched-run.json -w '%{http_code}' -X POST -H 'Authorization: Bearer tok-smoke' \
  "$reports_http/scheduled-reports/$qid/run?tenant_id=$tid")
[ "$code" = "202" ] || fail "scheduled qos run ($code)"
qaid=$(sed -E 's/.*"artifact_id":"([^"]+)".*/\1/' /tmp/qos-sched-run.json)
[ -n "$qaid" ] || fail "scheduled qos artifact"
curl -fsS -o /tmp/qos-sched.csv -H 'Authorization: Bearer tok-smoke' \
  "$reports_http/scheduled-reports/$qid/artifacts/$qaid/download?tenant_id=$tid" || fail "scheduled qos download"
hdr=$(head -n 1 /tmp/qos-sched.csv)
[ "$hdr" = "key,attempts,answered_calls,unanswered_calls,unknown_calls,known_attempts,asr,acd_seconds,pdd_avg_ms,pdd_p95_ms,status,breaches,insufficient,target_asr,target_acd_min_seconds,target_pdd_p95_max_ms" ] || fail "scheduled qos csv header"
grep -q '^TOTAL,' /tmp/qos-sched.csv || fail "scheduled qos TOTAL row"
echo "ok: scheduled qos report"

qmid=""
for _ in $(seq 1 30); do
  qmid=$(curl -fsS http://localhost:8025/api/v1/messages | grep -o '"ID":"[^"]*"' | head -n1 | cut -d'"' -f4 || true)
  [ -n "$qmid" ] && break
  sleep 1
done
[ -n "$qmid" ] || fail "qos notification email missing"
qmsg=$(curl -fsS "http://localhost:8025/api/v1/message/$qmid")
qmsg=$(printf '%s' "$qmsg" | sed 's/\\u0026/\&/g')
qlink=$(printf '%s' "$qmsg" | grep -oE 'https?://[^/]+/scheduled-reports/[^"\\ ]+/download\?[^"\\ ]+' | head -n1 || true)
[ -n "$qlink" ] || fail "qos notification link missing"
curl -fsS "$qlink" -o /tmp/qos-notified.csv || fail "qos notification link download"
hdr=$(head -n 1 /tmp/qos-notified.csv)
[ "$hdr" = "key,attempts,answered_calls,unanswered_calls,unknown_calls,known_attempts,asr,acd_seconds,pdd_avg_ms,pdd_p95_ms,status,breaches,insufficient,target_asr,target_acd_min_seconds,target_pdd_p95_max_ms" ] || fail "qos notification csv"
echo "ok: qos notification email"

# retention: identity account closure
# Proves the identity closure job end to end through POST /retention/run: the
# full chain for one closed account, the shared-user/tenant guard, the identity
# legal hold, and a dry run. Every seeded tenant is a child of the smoke tenant
# so the root-tenant guard never applies; every account is created by the smoke
# admin ($uid) because a creator can never be closure-eligible, and no access
# grant is seeded because a grant has the same effect.
psqlq() { docker exec omni-fon-postgres-1 psql -qAt -U postgres -d identity -c "$1"; }
idport=$(docker port omni-fon-identity-1 50056/tcp 2>/dev/null | tail -n1 | sed 's/.*://' || true)
if [ -n "$idport" ]; then
  idurl="http://localhost:$idport"
else
  # The container predates the published port: reach the facade on its own
  # address instead of assuming host port 50056 is bound.
  idip=$(docker inspect omni-fon-identity-1 --format '{{range .NetworkSettings.Networks}}{{if .IPAddress}}{{println .IPAddress}}{{end}}{{end}}' | sed -n '1p')
  [ -n "$idip" ] || fail "identity publishes no 50056 and has no container address"
  idurl="http://$idip:50056"
fi
ret_run() {
  curl -fsS -X POST -H 'Authorization: Bearer tok-smoke' -H 'Content-Type: application/json' \
    -d "$1" "$idurl/retention/run" || fail "retention run at $idurl"
}
rs=$(date +%s%N)

t1=$(psqlq "INSERT INTO tenants (name, parent_tenant_id) VALUES ('smoke-closure-$rs', '$tid') RETURNING tenant_id")
u1=$(psqlq "INSERT INTO users (tenant_id, email, password_hash, role) VALUES ('$t1', 'smoke-closure-$rs@local', 'x', 'admin') RETURNING user_id")
psqlq "INSERT INTO sessions (token, user_id, expires_at) VALUES ('tok-closure-$rs', '$u1', now() + interval '1 hour')" >/dev/null
p1=$(psqlq "INSERT INTO parties (tenant_id, party_type, display_name) VALUES ('$t1', 'individual', 'smoke closure party $rs') RETURNING party_id")
psqlq "INSERT INTO party_roles (party_id, tenant_id, role_type) VALUES ('$p1', '$t1', 'customer')" >/dev/null
b1=$(psqlq "INSERT INTO billing_accounts (tenant_id, party_id, name, state, effective_from, effective_to) VALUES ('$t1', '$p1', 'smoke closure billing $rs', 'closed', now() - interval '70 days', now() - interval '40 days') RETURNING billing_account_id")
psqlq "INSERT INTO accounts (account_id, tenant_id, created_by, billing_account_id) VALUES ('acc-closure-$rs', '$t1', '$uid', '$b1')" >/dev/null
ret_run '{}' >/dev/null
[ "$(psqlq "SELECT count(*) FROM accounts WHERE account_id = 'acc-closure-$rs'")" = "0" ] || fail "closure: account survived"
[ "$(psqlq "SELECT count(*) FROM billing_accounts WHERE billing_account_id = '$b1'")" = "0" ] || fail "closure: billing account survived"
[ "$(psqlq "SELECT count(*) FROM party_roles WHERE party_id = '$p1'")" = "0" ] || fail "closure: party role survived"
[ "$(psqlq "SELECT count(*) FROM parties WHERE party_id = '$p1'")" = "0" ] || fail "closure: party survived"
[ "$(psqlq "SELECT count(*) FROM users WHERE user_id = '$u1'")" = "0" ] || fail "closure: user survived"
[ "$(psqlq "SELECT count(*) FROM sessions WHERE token = 'tok-closure-$rs'")" = "0" ] || fail "closure: session survived"
[ "$(psqlq "SELECT count(*) FROM tenants WHERE tenant_id = '$t1'")" = "0" ] || fail "closure: tenant survived"
row=$(psqlq "SELECT CASE WHEN held THEN 'true' ELSE 'false' END, CASE WHEN dry_run THEN 'true' ELSE 'false' END, CASE WHEN (deleted->>'tenants')::int >= 1 THEN 't' ELSE 'f' END FROM retention_runs ORDER BY run_id DESC LIMIT 1")
[ "$row" = "false|false|t" ] || fail "closure: retention_runs row is '$row'"
echo "ok: retention closure"

# A tenant with a live and a closed chain keeps its user, session and tenant
# until the last chain closes; closing that one releases the whole guard.
t2=$(psqlq "INSERT INTO tenants (name, parent_tenant_id) VALUES ('smoke-shared-$rs', '$tid') RETURNING tenant_id")
u2=$(psqlq "INSERT INTO users (tenant_id, email, password_hash, role) VALUES ('$t2', 'smoke-shared-$rs@local', 'x', 'admin') RETURNING user_id")
psqlq "INSERT INTO sessions (token, user_id, expires_at) VALUES ('tok-shared-$rs', '$u2', now() + interval '1 hour')" >/dev/null
pl=$(psqlq "INSERT INTO parties (tenant_id, party_type, display_name) VALUES ('$t2', 'individual', 'smoke shared live party $rs') RETURNING party_id")
psqlq "INSERT INTO party_roles (party_id, tenant_id, role_type) VALUES ('$pl', '$t2', 'customer')" >/dev/null
bl=$(psqlq "INSERT INTO billing_accounts (tenant_id, party_id, name, state, effective_from) VALUES ('$t2', '$pl', 'smoke shared live billing $rs', 'active', now() - interval '70 days') RETURNING billing_account_id")
psqlq "INSERT INTO accounts (account_id, tenant_id, created_by, billing_account_id) VALUES ('acc-shared-live-$rs', '$t2', '$uid', '$bl')" >/dev/null
pc=$(psqlq "INSERT INTO parties (tenant_id, party_type, display_name) VALUES ('$t2', 'individual', 'smoke shared closed party $rs') RETURNING party_id")
psqlq "INSERT INTO party_roles (party_id, tenant_id, role_type) VALUES ('$pc', '$t2', 'customer')" >/dev/null
bc=$(psqlq "INSERT INTO billing_accounts (tenant_id, party_id, name, state, effective_from, effective_to) VALUES ('$t2', '$pc', 'smoke shared closed billing $rs', 'closed', now() - interval '70 days', now() - interval '40 days') RETURNING billing_account_id")
psqlq "INSERT INTO accounts (account_id, tenant_id, created_by, billing_account_id) VALUES ('acc-shared-closed-$rs', '$t2', '$uid', '$bc')" >/dev/null
ret_run '{}' >/dev/null
[ "$(psqlq "SELECT count(*) FROM accounts WHERE account_id = 'acc-shared-closed-$rs'")" = "0" ] || fail "closure guard: closed account survived"
[ "$(psqlq "SELECT count(*) FROM billing_accounts WHERE billing_account_id = '$bc'")" = "0" ] || fail "closure guard: closed billing account survived"
[ "$(psqlq "SELECT count(*) FROM parties WHERE party_id = '$pc'")" = "0" ] || fail "closure guard: closed party survived"
[ "$(psqlq "SELECT count(*) FROM accounts WHERE account_id = 'acc-shared-live-$rs'")" = "1" ] || fail "closure guard: live account deleted"
[ "$(psqlq "SELECT count(*) FROM billing_accounts WHERE billing_account_id = '$bl'")" = "1" ] || fail "closure guard: live billing account deleted"
[ "$(psqlq "SELECT count(*) FROM parties WHERE party_id = '$pl'")" = "1" ] || fail "closure guard: live party deleted"
[ "$(psqlq "SELECT count(*) FROM users WHERE user_id = '$u2'")" = "1" ] || fail "closure guard: user deleted"
[ "$(psqlq "SELECT count(*) FROM sessions WHERE token = 'tok-shared-$rs'")" = "1" ] || fail "closure guard: session deleted"
[ "$(psqlq "SELECT count(*) FROM tenants WHERE tenant_id = '$t2'")" = "1" ] || fail "closure guard: tenant deleted"
psqlq "UPDATE billing_accounts SET state = 'closed', effective_to = now() - interval '40 days' WHERE billing_account_id = '$bl'" >/dev/null
ret_run '{}' >/dev/null
[ "$(psqlq "SELECT count(*) FROM users WHERE user_id = '$u2'")" = "0" ] || fail "closure guard: user survived the closing tenant"
[ "$(psqlq "SELECT count(*) FROM sessions WHERE token = 'tok-shared-$rs'")" = "0" ] || fail "closure guard: session survived the closing tenant"
[ "$(psqlq "SELECT count(*) FROM tenants WHERE tenant_id = '$t2'")" = "0" ] || fail "closure guard: tenant survived once empty"
echo "ok: retention closure guard"

# An active identity hold freezes the class and records a held run; releasing
# it lets the next run finish the job.
hold="smoke-$rs"
t3=$(psqlq "INSERT INTO tenants (name, parent_tenant_id) VALUES ('smoke-hold-$rs', '$tid') RETURNING tenant_id")
p3=$(psqlq "INSERT INTO parties (tenant_id, party_type, display_name) VALUES ('$t3', 'individual', 'smoke held party $rs') RETURNING party_id")
psqlq "INSERT INTO party_roles (party_id, tenant_id, role_type) VALUES ('$p3', '$t3', 'customer')" >/dev/null
b3=$(psqlq "INSERT INTO billing_accounts (tenant_id, party_id, name, state, effective_from, effective_to) VALUES ('$t3', '$p3', 'smoke held billing $rs', 'closed', now() - interval '70 days', now() - interval '40 days') RETURNING billing_account_id")
psqlq "INSERT INTO accounts (account_id, tenant_id, created_by, billing_account_id) VALUES ('acc-hold-$rs', '$t3', '$uid', '$b3')" >/dev/null
psqlq "INSERT INTO legal_holds (class_id, reference, reason, created_by) VALUES ('identity', '$hold', 'smoke held prune', 'smoke')" >/dev/null
ret_run '{}' >/tmp/ret-hold.json
grep -q '"held":true' /tmp/ret-hold.json || fail "hold: response is not held ($(cat /tmp/ret-hold.json))"
[ "$(psqlq "SELECT count(*) FROM accounts WHERE account_id = 'acc-hold-$rs'")" = "1" ] || fail "hold: account deleted"
[ "$(psqlq "SELECT count(*) FROM billing_accounts WHERE billing_account_id = '$b3'")" = "1" ] || fail "hold: billing account deleted"
[ "$(psqlq "SELECT count(*) FROM parties WHERE party_id = '$p3'")" = "1" ] || fail "hold: party deleted"
[ "$(psqlq "SELECT count(*) FROM tenants WHERE tenant_id = '$t3'")" = "1" ] || fail "hold: tenant deleted"
row=$(psqlq "SELECT CASE WHEN held THEN 'true' ELSE 'false' END, deleted->>'accounts' FROM retention_runs ORDER BY run_id DESC LIMIT 1")
[ "$row" = "true|0" ] || fail "hold: retention_runs row is '$row'"
psqlq "UPDATE legal_holds SET released_at = now() WHERE reference = '$hold'" >/dev/null
ret_run '{}' >/dev/null
[ "$(psqlq "SELECT count(*) FROM accounts WHERE account_id = 'acc-hold-$rs'")" = "0" ] || fail "hold release: account survived"
[ "$(psqlq "SELECT count(*) FROM billing_accounts WHERE billing_account_id = '$b3'")" = "0" ] || fail "hold release: billing account survived"
[ "$(psqlq "SELECT count(*) FROM parties WHERE party_id = '$p3'")" = "0" ] || fail "hold release: party survived"
[ "$(psqlq "SELECT count(*) FROM tenants WHERE tenant_id = '$t3'")" = "0" ] || fail "hold release: tenant survived"
row=$(psqlq "SELECT CASE WHEN held THEN 'true' ELSE 'false' END FROM retention_runs ORDER BY run_id DESC LIMIT 1")
[ "$row" = "false" ] || fail "hold release: retention_runs row is '$row'"
echo "ok: retention hold"

# A dry run counts the same candidates and deletes nothing.
t4=$(psqlq "INSERT INTO tenants (name, parent_tenant_id) VALUES ('smoke-dry-$rs', '$tid') RETURNING tenant_id")
p4=$(psqlq "INSERT INTO parties (tenant_id, party_type, display_name) VALUES ('$t4', 'individual', 'smoke dry party $rs') RETURNING party_id")
b4=$(psqlq "INSERT INTO billing_accounts (tenant_id, party_id, name, state, effective_from, effective_to) VALUES ('$t4', '$p4', 'smoke dry billing $rs', 'closed', now() - interval '70 days', now() - interval '40 days') RETURNING billing_account_id")
psqlq "INSERT INTO accounts (account_id, tenant_id, created_by, billing_account_id) VALUES ('acc-dry-$rs', '$t4', '$uid', '$b4')" >/dev/null
ret_run '{"dry_run":true}' >/dev/null
[ "$(psqlq "SELECT count(*) FROM accounts WHERE account_id = 'acc-dry-$rs'")" = "1" ] || fail "dry run: account deleted"
[ "$(psqlq "SELECT count(*) FROM billing_accounts WHERE billing_account_id = '$b4'")" = "1" ] || fail "dry run: billing account deleted"
row=$(psqlq "SELECT CASE WHEN dry_run THEN 'true' ELSE 'false' END, CASE WHEN (deleted->>'accounts')::int >= 1 THEN 't' ELSE 'f' END FROM retention_runs ORDER BY run_id DESC LIMIT 1")
[ "$row" = "true|t" ] || fail "dry run: retention_runs row is '$row'"
ret_run '{}' >/dev/null
[ "$(psqlq "SELECT count(*) FROM tenants WHERE tenant_id = '$t4'")" = "0" ] || fail "dry run cleanup: tenant survived"
echo "ok: retention dry run"

# The probes call reconciliation, reports and fraud, so the trace backend must
# have spans for all of them; otherwise tracing is broken.
services=$(curl -fsS http://localhost:16686/api/services) || fail "jaeger api"
for s in reconciliation billing payments reports notifications fraud sipedge; do
  echo "$services" | grep -q "\"$s\"" || fail "no traces for $s"
  echo "ok: traces for $s"
done

echo "smoke: PASS"
