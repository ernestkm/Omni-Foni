#!/usr/bin/env bash
# Dump every Postgres database and back up the reports ClickHouse database.
#
#   bash ops/backup.sh                 # production overlay if deploy/.env.production exists
#   BACKUP_DIR=/srv/backups bash ops/backup.sh
#
# Postgres is the money source of truth (billing, payments, charging, identity,
# schedules, notification outbox). ClickHouse holds derived CDR analytics.
set -euo pipefail
cd "$(dirname "$0")/.."

backup_dir="${BACKUP_DIR:-./backups}"
mkdir -p "$backup_dir"

compose=(docker compose)
if [[ -f deploy/.env.production ]]; then
	set -a
	# shellcheck disable=SC1091
	. deploy/.env.production
	set +a
	compose+=(--env-file deploy/.env.production -f docker-compose.yml -f docker-compose.prod.yml)
else
	compose+=(-f docker-compose.yml)
fi

stamp="$(date -u +%Y%m%dT%H%M%SZ)"
sql_dump="$backup_dir/postgres-$stamp.sql.gz"

echo "backup: postgres -> $sql_dump"
"${compose[@]}" exec -T postgres pg_dumpall -U postgres | gzip -9 >"$sql_dump"
chmod 600 "$sql_dump"

# The local BACKUP disk is the ./backups bind mount declared in the prod
# overlay; in dev the disk is absent, so skip ClickHouse instead of failing.
if "${compose[@]}" exec -T clickhouse clickhouse-client \
	--user omnifoni --password "${CLICKHOUSE_PASSWORD:-dev-only}" --query "SELECT 1" >/dev/null 2>&1 &&
	"${compose[@]}" exec -T clickhouse test -d /backups; then
	echo "backup: clickhouse reports -> $backup_dir/reports-$stamp"
	"${compose[@]}" exec -T clickhouse clickhouse-client \
		--user omnifoni --password "${CLICKHOUSE_PASSWORD:-dev-only}" \
		--query "BACKUP DATABASE reports TO Disk('backups', 'reports-$stamp')"
else
	echo "backup: clickhouse backup disk unavailable, skipped (dev compose)" >&2
fi

# Keep two weeks of local dumps; ship them off-host for real retention.
find "$backup_dir" -maxdepth 1 -type f -name 'postgres-*.sql.gz' -mtime +14 -delete
find "$backup_dir" -maxdepth 1 -type d -name 'reports-*' -mtime +14 -exec rm -rf {} +

echo "backup: done"
