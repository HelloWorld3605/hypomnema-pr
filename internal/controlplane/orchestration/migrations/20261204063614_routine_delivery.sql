-- +goose Up
-- A script Routine may deliver what it printed to chats outside Hypomnema (issue #1890): deliver is the owner's list
-- of destinations, each "<integration>:<label>:<chat>" (whatsapp or zalo), joined by commas, as Hermes keeps a job's
-- deliver (cron/scheduler_delivery.py, _resolve_delivery_targets); empty for none. Setting it is the owner's standing
-- approval of that Routine's sends to exactly that list, for the Routine as it was then: deliver_revision is its
-- revision at that time, and a change of what it runs or when (a new revision) leaves the approval stale until the
-- owner sets the list again (the rule of routine_grants, after OpenClaw's grant bound to a job's revision).
ALTER TABLE routines ADD COLUMN deliver TEXT NOT NULL DEFAULT '';
ALTER TABLE routines ADD COLUMN deliver_revision INTEGER NOT NULL DEFAULT 0;
-- Each run records its delivery (OpenClaw, docs/automation/cron-jobs/delivery.md: delivered, not delivered, unknown,
-- and an empty output suppressed): delivery is the run's as a whole, empty when the Routine delivers nowhere, else
-- delivered, not_delivered, unknown or empty; deliveries is one per destination, a JSON array of {to, delivery,
-- error}, written before the sends with no outcome yet and filled in as each send ends, so that a restart reads a
-- send that has none as unknown (Hermes, cron/delivery_queue.py: a claimed send recovered as interrupted).
ALTER TABLE routine_runs ADD COLUMN delivery TEXT NOT NULL DEFAULT '';
ALTER TABLE routine_runs ADD COLUMN deliveries TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE routine_runs DROP COLUMN deliveries;
ALTER TABLE routine_runs DROP COLUMN delivery;
ALTER TABLE routines DROP COLUMN deliver_revision;
ALTER TABLE routines DROP COLUMN deliver;
