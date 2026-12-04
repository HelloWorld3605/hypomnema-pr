-- +goose Up
-- A script Routine may deliver what it printed to a chat outside Hypomnema (issue #1890): deliver is the destination
-- as the owner set it, "<integration>:<label>:<chat>" (first and only kind: whatsapp), empty for none. Setting it is
-- the owner's standing approval of that Routine's sends there, for the Routine as it was then: deliver_revision is
-- its revision at that time, and a change of what it runs or when (a new revision) leaves the approval stale until
-- the owner sets the destination again (the rule of routine_grants, after OpenClaw's grant bound to a job's revision).
ALTER TABLE routines ADD COLUMN deliver TEXT NOT NULL DEFAULT '';
ALTER TABLE routines ADD COLUMN deliver_revision INTEGER NOT NULL DEFAULT 0;
-- Each run records its delivery (OpenClaw, docs/automation/cron-jobs/delivery.md: delivered, not delivered, unknown,
-- and an empty output suppressed): empty when the Routine delivers nowhere, else delivered, not_delivered, unknown or
-- empty, with the destination it was for and the error of one not delivered or unknown.
ALTER TABLE routine_runs ADD COLUMN delivery TEXT NOT NULL DEFAULT '';
ALTER TABLE routine_runs ADD COLUMN delivery_to TEXT NOT NULL DEFAULT '';
ALTER TABLE routine_runs ADD COLUMN delivery_error TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE routine_runs DROP COLUMN delivery_error;
ALTER TABLE routine_runs DROP COLUMN delivery_to;
ALTER TABLE routine_runs DROP COLUMN delivery;
ALTER TABLE routines DROP COLUMN deliver_revision;
ALTER TABLE routines DROP COLUMN deliver;
