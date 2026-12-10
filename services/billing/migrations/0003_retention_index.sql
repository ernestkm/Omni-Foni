-- Oldest-first batched financial pruning scans by period and orders by
-- (period, call_id): index both so each LIMIT batch stays cheap on a large
-- backlog. cdr_period_totals is already indexed by its period primary key.
CREATE INDEX IF NOT EXISTS invoice_lines_period_call_id ON invoice_lines (period, call_id);
