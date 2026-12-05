-- name: InsertSecret :exec
INSERT INTO secrets (id, name, kind, metadata, current_version_id, created_at, updated_at)
VALUES (@id, @name, @kind, @metadata, @current_version_id, @now, @now);

-- name: InsertSecretVersion :exec
INSERT INTO secret_versions (id, secret_id, version_number, payload_keys, encryption_scheme, key_id, encrypted_dek,
                             encrypted_dek_nonce, nonce, ciphertext, access_token_expires_at, created_at)
VALUES (@id, @secret_id, @version_number, @payload_keys, @encryption_scheme, @key_id, @encrypted_dek,
        @encrypted_dek_nonce, @nonce, @ciphertext, sqlc.narg(access_token_expires_at), @now);

-- name: GetSecretByName :one
SELECT * FROM secrets WHERE name = @name;

-- name: GetSecretsByName :many
SELECT * FROM secrets WHERE name IN (sqlc.slice('names'));

-- name: GetSecretByID :one
SELECT * FROM secrets WHERE id = @id;

-- name: ListSecrets :many
SELECT * FROM secrets ORDER BY name;

-- name: GetSecretVersion :one
SELECT * FROM secret_versions WHERE id = @id;

-- name: SetCurrentSecretVersion :exec
UPDATE secrets SET current_version_id = @current_version_id, login_required_at = NULL, updated_at = @now
WHERE id = @id;

-- name: DeleteSecret :exec
DELETE FROM secrets WHERE id = @id;

-- name: ListSecretVersions :many
SELECT * FROM vault_versions_for_crypto ORDER BY secret_id, version_number;

-- name: GetVersionForMask :one
SELECT * FROM vault_versions_for_crypto WHERE id = @id;

-- name: DestroyUnusedMaskVersions :exec
DELETE FROM vault_mask_versions
WHERE NOT EXISTS (
    SELECT 1 FROM vault_mask_read_contexts r
    WHERE r.version_id = vault_mask_versions.id AND (r.settled_at IS NULL OR r.settled_at >= @settled_before)
);

-- name: RewrapMaskVersion :exec
UPDATE vault_mask_versions SET key_id = @key_id, encrypted_dek = @encrypted_dek,
                               encrypted_dek_nonce = @encrypted_dek_nonce
WHERE id = @id;

-- name: RewrapSecretVersion :exec
UPDATE secret_versions SET key_id = @key_id, encrypted_dek = @encrypted_dek,
                           encrypted_dek_nonce = @encrypted_dek_nonce
WHERE id = @id;

-- name: SetSecretLoginRequired :exec
UPDATE secrets SET login_required_at = @now, updated_at = @now WHERE id = @id;

-- name: DeleteExpiredSecretRefreshLease :exec
DELETE FROM secret_refresh_leases WHERE secret_id = @secret_id AND expires_at <= @now;

-- name: InsertSecretRefreshLease :execrows
-- Run after DeleteExpiredSecretRefreshLease in one transaction: no row inserted means the lease is held.
INSERT INTO secret_refresh_leases (secret_id, owner_token, expected_version_id, expires_at)
VALUES (@secret_id, @owner_token, @expected_version_id, @expires_at)
ON CONFLICT (secret_id) DO NOTHING;

-- name: GetSecretRefreshLease :one
SELECT * FROM secret_refresh_leases WHERE secret_id = @secret_id;

-- name: ReleaseSecretRefreshLease :exec
DELETE FROM secret_refresh_leases WHERE secret_id = @secret_id AND owner_token = @owner_token;

-- name: DeleteSecretVersionsBefore :exec
DELETE FROM secret_versions WHERE secret_id = @secret_id AND version_number < @version_number;

-- name: GetSecretVersionsByID :many
SELECT * FROM secret_versions WHERE id IN (sqlc.slice('ids'));
