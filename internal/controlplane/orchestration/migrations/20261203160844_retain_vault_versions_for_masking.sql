-- +goose Up
-- Like Vault KV v2 soft delete, removing a live version can leave its sealed envelope for a separate purpose.
-- Only agent output retention can keep one here. The normal vault readers never consult this table.
CREATE TABLE vault_mask_versions (
    id                      TEXT    NOT NULL PRIMARY KEY,
    secret_id               TEXT    NOT NULL,
    version_number          INTEGER NOT NULL,
    payload_keys            TEXT    NOT NULL,
    encryption_scheme       TEXT    NOT NULL,
    key_id                  TEXT    NOT NULL,
    encrypted_dek           BLOB    NOT NULL,
    encrypted_dek_nonce     BLOB    NOT NULL,
    nonce                   BLOB    NOT NULL,
    ciphertext              BLOB    NOT NULL,
    access_token_expires_at INTEGER,
    created_at              INTEGER NOT NULL,
    secret_kind             TEXT    NOT NULL
) STRICT;

CREATE INDEX secret_reads_mask_version ON secret_reads (version_id) WHERE tool = 1 AND version_id <> '';

-- A NULL cutoff means the output still exists or can still be produced. A settled Dispatch can send
-- its last items after the final report, within the same window used to retain those items.
CREATE VIEW vault_mask_read_contexts AS
SELECT sr.version_id, CAST(NULL AS INTEGER) AS settled_at
FROM secret_reads sr JOIN chats c ON c.id = sr.chat_id
WHERE sr.tool = 1 AND sr.version_id <> ''
UNION ALL
SELECT sr.version_id, CASE
    WHEN (c.status = 'open' AND r.status = 'open')
      OR d.result IS NOT NULL OR d.activity IS NOT NULL
      OR EXISTS (SELECT 1 FROM chats rc WHERE rc.id = r.chat_id)
      OR EXISTS (SELECT 1 FROM dispatch_items i WHERE i.dispatch_id = d.id)
      OR EXISTS (SELECT 1 FROM dispatch_effects e WHERE e.dispatch_id = d.id)
      OR EXISTS (SELECT 1 FROM questions q WHERE q.dispatch_id = d.id)
    THEN NULL ELSE d.settled_at END AS settled_at
FROM secret_reads sr
JOIN dispatches d ON d.id = sr.dispatch_id
JOIN conversations c ON c.id = d.conversation_id
JOIN tasks t ON t.id = d.task_id
JOIN runs r ON r.id = t.run_id
WHERE sr.tool = 1 AND sr.version_id <> '';

CREATE VIEW live_vault_mask_candidates AS
SELECT v.id, v.secret_id, v.version_number, v.payload_keys, v.encryption_scheme, v.key_id,
       v.encrypted_dek, v.encrypted_dek_nonce, v.nonce, v.ciphertext, v.access_token_expires_at,
       v.created_at, s.kind AS secret_kind
FROM secret_versions v JOIN secrets s ON s.id = v.secret_id
WHERE EXISTS (SELECT 1 FROM vault_mask_read_contexts refs WHERE refs.version_id = v.id);

-- A cascade sees the parent already deleted. Save the envelope before deleting the parent, or before an
-- individual version goes (for example when a refresh removes spent versions).
-- +goose StatementBegin
CREATE TRIGGER retain_mask_versions_before_secret_delete BEFORE DELETE ON secrets
BEGIN
    INSERT INTO vault_mask_versions SELECT * FROM live_vault_mask_candidates WHERE secret_id = OLD.id;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER retain_mask_version_before_version_delete BEFORE DELETE ON secret_versions
BEGIN
    INSERT INTO vault_mask_versions SELECT * FROM live_vault_mask_candidates WHERE id = OLD.id;
END;
-- +goose StatementEnd

CREATE VIEW vault_versions_for_crypto AS
SELECT v.id, v.secret_id, v.version_number, v.payload_keys, v.encryption_scheme, v.key_id,
       v.encrypted_dek, v.encrypted_dek_nonce, v.nonce, v.ciphertext, v.access_token_expires_at,
       v.created_at, s.kind AS secret_kind, CAST(0 AS INTEGER) AS mask_only
FROM secret_versions v JOIN secrets s ON s.id = v.secret_id
UNION ALL
SELECT v.id, v.secret_id, v.version_number, v.payload_keys, v.encryption_scheme, v.key_id,
       v.encrypted_dek, v.encrypted_dek_nonce, v.nonce, v.ciphertext, v.access_token_expires_at,
       v.created_at, v.secret_kind, CAST(1 AS INTEGER) AS mask_only FROM vault_mask_versions v;

-- +goose Down
DROP VIEW vault_versions_for_crypto;
DROP TRIGGER retain_mask_version_before_version_delete;
DROP TRIGGER retain_mask_versions_before_secret_delete;
DROP VIEW live_vault_mask_candidates;
DROP VIEW vault_mask_read_contexts;
DROP INDEX secret_reads_mask_version;
DROP TABLE vault_mask_versions;
