-- One barring rule per (match_type, prefix): the action is the mutable field,
-- so the policy API can upsert instead of accumulating duplicate rows that
-- would make the longest-prefix lookup non-deterministic.
DELETE FROM barring_rules a
USING barring_rules b
WHERE a.match_type = b.match_type
  AND a.prefix = b.prefix
  AND (a.created_at, a.id) < (b.created_at, b.id);

CREATE UNIQUE INDEX IF NOT EXISTS barring_rules_match_prefix_key
    ON barring_rules (match_type, prefix);
