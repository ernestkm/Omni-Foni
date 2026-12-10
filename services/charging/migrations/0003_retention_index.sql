-- Oldest-first batched retention deletes scan by age and order by the same
-- columns: index every prune predicate so each LIMIT batch stays cheap on a
-- large backlog instead of rescanning the table per batch.
CREATE INDEX IF NOT EXISTS sessions_created_at_session_id
    ON sessions (created_at, session_id) WHERE released;
CREATE INDEX IF NOT EXISTS sessions_account_id_created_at
    ON sessions (account_id, created_at);
CREATE INDEX IF NOT EXISTS ledger_created_at_ledger_id
    ON ledger (created_at, ledger_id);
CREATE INDEX IF NOT EXISTS accounts_idle_zero_balance
    ON accounts (account_id) WHERE balance = 0 AND credit_limit = 0;
