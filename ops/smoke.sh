#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."

fail() { echo "FAIL: $1" >&2; exit 1; }

for c in postgres valkey kafka clickhouse jaeger; do
  h=$(docker inspect --format '{{.State.Health.Status}}' "omni-fon-$c-1" 2>/dev/null || echo missing)
  [ "$h" = "healthy" ] || fail "$c not healthy ($h)"
  echo "ok: $c healthy"
done

docker exec omni-fon-postgres-1 psql -U postgres -At -c "SELECT 1 FROM pg_database WHERE datname='charging'" | grep -q 1 || fail "charging DB missing"

docker exec omni-fon-postgres-1 psql -U postgres -At -c "SELECT 1 FROM pg_database WHERE datname='notifications'" | grep -q 1 || docker exec omni-fon-postgres-1 createdb -U postgres notifications

dbs=$(docker exec omni-fon-postgres-1 psql -U postgres -At -c "SELECT count(*) FROM pg_database WHERE datistemplate=false AND datname IN ('identity','catalogue','charging','billing','payments','routing','sbc','fraud','mediation','reports_sched','notifications')")
[ "$dbs" = "11" ] || fail "expected 11 context databases, got $dbs"

docker exec omni-fon-valkey-1 valkey-cli ping | grep -q PONG || fail "valkey"
curl -fsS http://localhost:8123/ping >/dev/null || fail "clickhouse"
docker exec omni-fon-kafka-1 /opt/kafka/bin/kafka-topics.sh --bootstrap-server localhost:9092 --list >/dev/null 2>&1 || fail "kafka"

for s in charging switching mediation billing payments identity routing sbc fraud reconciliation reports notifications mailpit kamailio sipedge sipuas; do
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
csv=$(curl -fsS -H 'Authorization: Bearer tok-smoke' "http://localhost:50062/reports/cdrs?from=2026-01-01&to=2026-01-02&tenant_id=$tid&format=csv")
hdr=${csv%%$'\n'*}
[ "$hdr" = "call_id,account_id,destination,cli,started_at_ms,ended_at_ms,charged_seconds,end_reason,trunk_id,rate_per_sec,amount_minor,rate_missing,answer_state,answered_at_ms,pdd_ms,acd_seconds" ] || fail "reports csv"
echo "ok: reports csv"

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
for n in $(nets omni-fon-kamailio-1); do
  if nets omni-fon-sipedge-1 | grep -Fxq "$n"; then sip_net=$n; break; fi
done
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
echo "ok: sip targets ($sip_target via $sip_gw)"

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

ch "INSERT INTO reports.cdrs (call_id,account_id,destination,cli,started_at,ended_at,charged_seconds,end_reason,trunk_id,rate_per_sec,amount_minor,rate_missing) VALUES ('smoke-legacy-unknown','acc-sip-smoke','27820000009','',toDateTime64('2020-01-01 00:00:00',3,'UTC'),toDateTime64('2020-01-01 00:01:00',3,'UTC'),60,'normal','',0.01,0,false)" >/dev/null
legacy=$(ch "SELECT answer_state, toUnixTimestamp64Milli(answered_at) FROM reports.cdrs FINAL WHERE call_id='smoke-legacy-unknown'")
[ "$legacy" = $'unknown\t0' ] || fail "legacy CDR is not unknown/zero ($legacy)"
echo "ok: qos historical unknown cdr"

# gRPC, HTTP JSON and CSV must agree on the same account/window. The window
# spans the smoke calls and the 2020 legacy row, so all three states count.
(cd services/reports && REPORTS_ADDR=localhost:50061 SMOKE_QOS_FROM="$qos_from" SMOKE_QOS_TO="$qos_to" SMOKE_QOS_ACCOUNT=acc-sip-smoke go run ./cmd/smokeqos >/tmp/qos-grpc.txt) || fail "qos grpc probe"
curl -fsS -H 'Authorization: Bearer tok-smoke' "http://localhost:50062/reports/qos?from=$qos_from&to=$qos_to&tenant_id=$tid&account_id=acc-sip-smoke&group_by=account" -o /tmp/qos-http.json || fail "qos http probe"
curl -fsS -H 'Authorization: Bearer tok-smoke' "http://localhost:50062/reports/qos?from=$qos_from&to=$qos_to&tenant_id=$tid&account_id=acc-sip-smoke&group_by=account&format=csv" -o /tmp/qos.csv || fail "qos csv probe"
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
  "http://localhost:50062/scheduled-reports?tenant_id=$tid")
sid=$(echo "$sched" | sed -E 's/.*"schedule_id":"([^"]+)".*/\1/')
[ -n "$sid" ] || fail "scheduled report create"
code=$(curl -sS -o /tmp/sched-run.json -w '%{http_code}' -X POST -H 'Authorization: Bearer tok-smoke' \
  "http://localhost:50062/scheduled-reports/$sid/run?tenant_id=$tid")
[ "$code" = "202" ] || fail "scheduled report run ($code)"
aid=$(sed -E 's/.*"artifact_id":"([^"]+)".*/\1/' /tmp/sched-run.json)
[ -n "$aid" ] || fail "scheduled report artifact"
curl -fsS -D /tmp/sched-hdr.txt -o /tmp/sched.csv -H 'Authorization: Bearer tok-smoke' \
  "http://localhost:50062/scheduled-reports/$sid/artifacts/$aid/download?tenant_id=$tid" || fail "scheduled report download"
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
link=$(printf '%s' "$msg" | grep -oE 'http://localhost:50062/scheduled-reports/[^"\\ ]+/download\?[^"\\ ]+' | head -n1 || true)
[ -n "$link" ] || fail "notification link missing"
curl -fsS "$link" -o /tmp/notified.csv || fail "notification link download"
hdr=$(head -n 1 /tmp/notified.csv)
[ "$hdr" = "call_id,account_id,destination,cli,started_at_ms,ended_at_ms,charged_seconds,end_reason,trunk_id,rate_per_sec,amount_minor,rate_missing,answer_state,answered_at_ms,pdd_ms,acd_seconds" ] || fail "notification csv"
echo "ok: notification email"

# One scheduled QoS artifact (same header, TOTAL row) and its notification.
curl -fsS -X DELETE http://localhost:8025/api/v1/messages >/dev/null || fail "mailpit reset (qos)"
qos_sched=$(curl -fsS -X POST -H 'Authorization: Bearer tok-smoke' -H 'Content-Type: application/json' \
  -d '{"report_kind":"qos","group_by":"account","window_kind":"last_day","frequency":"daily","at_hour":0,"at_minute":0,"account_ids":["acc-sip-smoke"]}' \
  "http://localhost:50062/scheduled-reports?tenant_id=$tid")
qid=$(echo "$qos_sched" | sed -E 's/.*"schedule_id":"([^"]+)".*/\1/')
[ -n "$qid" ] || fail "scheduled qos create"
code=$(curl -sS -o /tmp/qos-sched-run.json -w '%{http_code}' -X POST -H 'Authorization: Bearer tok-smoke' \
  "http://localhost:50062/scheduled-reports/$qid/run?tenant_id=$tid")
[ "$code" = "202" ] || fail "scheduled qos run ($code)"
qaid=$(sed -E 's/.*"artifact_id":"([^"]+)".*/\1/' /tmp/qos-sched-run.json)
[ -n "$qaid" ] || fail "scheduled qos artifact"
curl -fsS -o /tmp/qos-sched.csv -H 'Authorization: Bearer tok-smoke' \
  "http://localhost:50062/scheduled-reports/$qid/artifacts/$qaid/download?tenant_id=$tid" || fail "scheduled qos download"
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
qlink=$(printf '%s' "$qmsg" | grep -oE 'http://localhost:50062/scheduled-reports/[^"\\ ]+/download\?[^"\\ ]+' | head -n1 || true)
[ -n "$qlink" ] || fail "qos notification link missing"
curl -fsS "$qlink" -o /tmp/qos-notified.csv || fail "qos notification link download"
hdr=$(head -n 1 /tmp/qos-notified.csv)
[ "$hdr" = "key,attempts,answered_calls,unanswered_calls,unknown_calls,known_attempts,asr,acd_seconds,pdd_avg_ms,pdd_p95_ms,status,breaches,insufficient,target_asr,target_acd_min_seconds,target_pdd_p95_max_ms" ] || fail "qos notification csv"
echo "ok: qos notification email"

# The probes call reconciliation, reports and fraud, so the trace backend must
# have spans for all of them; otherwise tracing is broken.
services=$(curl -fsS http://localhost:16686/api/services) || fail "jaeger api"
for s in reconciliation billing payments reports notifications fraud sipedge; do
  echo "$services" | grep -q "\"$s\"" || fail "no traces for $s"
  echo "ok: traces for $s"
done

echo "smoke: PASS"
