-- One breach event per ticket and kind: the background SLA evaluation is
-- idempotent, so a tick that runs every interval never duplicates an event.
CREATE UNIQUE INDEX trouble_ticket_events_breach_idx
    ON trouble_ticket_events(trouble_ticket_id, reason)
    WHERE reason IN ('response_breached', 'resolution_breached');
