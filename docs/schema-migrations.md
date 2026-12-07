# Schema migrations

Every context that owns tables keeps its schema in numbered `.sql` files under
`services/<service>/migrations/`, embedded into the binary and applied at boot
by the shared `services/dbmigrate` module.

## Rules

1. Files are named `<version>_<name>.sql`, for example `0001_init.sql`,
   `0002_add_party_ref.sql`. The version is four or more digits, the name is
   lowercase words separated by underscores. Anything else fails closed.
2. Files apply in lexical order. Zero-pad the version so the order is obvious.
3. Migrations are forward-only. There is no down migration: to undo, write a
   new migration that reverses the change.
4. `0001_init.sql` is the historical bootstrap schema and keeps its
   `CREATE TABLE IF NOT EXISTS` guards. It is applied as a no-op on databases
   that predate the ledger, which is how existing volumes are adopted without a
   manual baseline step.
5. Every migration after `0001` is a plain delta with no guards. It is
   guaranteed to run exactly once, so `ALTER TABLE`/`DROP` are safe.
6. Never edit an applied file. The runner re-verifies a SHA-256 checksum and
   refuses to boot when a recorded version's bytes changed.
7. Never insert a migration that sorts before an already-applied one. Appending
   is the only supported direction.

## Runtime behaviour

- The ledger table is `schema_migrations(version, checksum, applied_at)`,
  created in the service's schema on first boot.
- A migration and its ledger row commit in the same transaction, so a failure
  leaves no half-applied version.
- `pg_advisory_lock(hashtext('omnifoni:schema-migrations'))` serialises
  replicas that boot together; the lock is session-scoped and released even
  when the boot context is cancelled.
- A failure is fatal at startup, matching every other boot-time error. A
  service never serves traffic on a schema it could not migrate.

## Adding a migration

```sh
touch services/charging/migrations/0002_add_party_ref.sql
# edit it, then:
cd services/charging && go vet ./... && go test ./...
make up            # or: docker compose build charging && make up
```

Inspect the ledger with:

```sh
docker exec omni-fon-postgres-1 psql -U postgres -d charging \
  -c 'SELECT version, checksum, applied_at FROM schema_migrations ORDER BY version'
```

## Rollout status

`dbmigrate` is the pattern for every context. Converted so far (Slice 1):
`charging`, `catalogue`, `mediation`. The remaining Postgres contexts
(`billing`, `fraud`, `identity`, `notifications`, `payments`, `routing`, `sbc`,
`reports`/`reports_sched`) still apply their `migrate.sql` at boot and are
converted in Slice 1b; until then do not add columns to their tables.

ClickHouse DDL in `services/reports/store.go` is not covered: ClickHouse has no
transactional DDL, so it needs a separate forward-only scheme.

## Tests

`services/dbmigrate` covers ordering, idempotency, legacy-schema baselining,
checksum drift, transactional rollback, out-of-order inserts, and concurrent
boots. It uses throwaway schemas inside the maintenance database, so it needs
no dedicated database and never touches service data:

```sh
cd services/dbmigrate && go test ./...        # DBMIGRATE_DSN overrides the default dev DSN
```

Each converted service also asserts that its bootstrap migration is recorded
once (`TestMigrationsAreLedgered`).
