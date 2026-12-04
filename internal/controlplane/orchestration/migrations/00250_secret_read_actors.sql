-- +goose Up
-- Who read a secret's value, and where (issue #1785): every Bot and every worker may read the vault's secrets
-- through their secret tool, and each read is kept as the owner's own reads are, the name and never the value.
-- actor is owner (his token or web session, on the client API or his own tools), host (`secrets show` on the
-- control plane host), bot (a Bot's pi in a chat) or dispatch (a worker). tool says the value was read through the
-- agents' secret tool, whose values the control plane masks from then on; the masker is filled again from these
-- rows when the control plane starts, opening the vault's version_id each read names (the vault keeps a rotated
-- secret's earlier versions), so a value read before a rotation is still masked. The value is never stored here.
ALTER TABLE secret_reads ADD COLUMN actor TEXT NOT NULL DEFAULT 'owner'
    CHECK (actor IN ('owner', 'host', 'bot', 'dispatch'));
ALTER TABLE secret_reads ADD COLUMN tool INTEGER NOT NULL DEFAULT 0 CHECK (tool IN (0, 1));
ALTER TABLE secret_reads ADD COLUMN bot TEXT NOT NULL DEFAULT '';
ALTER TABLE secret_reads ADD COLUMN chat_id TEXT NOT NULL DEFAULT '';
ALTER TABLE secret_reads ADD COLUMN run_id TEXT NOT NULL DEFAULT '';
ALTER TABLE secret_reads ADD COLUMN dispatch_id TEXT NOT NULL DEFAULT '';
ALTER TABLE secret_reads ADD COLUMN version_id TEXT NOT NULL DEFAULT '';

UPDATE secret_reads SET actor = 'host' WHERE token_id = 'host';

CREATE INDEX secret_reads_tool ON secret_reads (tool, secret);

-- +goose Down
DROP INDEX secret_reads_tool;
ALTER TABLE secret_reads DROP COLUMN version_id;
ALTER TABLE secret_reads DROP COLUMN dispatch_id;
ALTER TABLE secret_reads DROP COLUMN run_id;
ALTER TABLE secret_reads DROP COLUMN chat_id;
ALTER TABLE secret_reads DROP COLUMN bot;
ALTER TABLE secret_reads DROP COLUMN tool;
ALTER TABLE secret_reads DROP COLUMN actor;
