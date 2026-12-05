-- Per-key expiration, rate limits (RPM/TPM), and token quota with watermark reset
-- (learned from 9router-go internal/middleware/ratelimit.go, apikeys.go & OmniRoute apiKeyPolicy.ts).

-- +goose Up
ALTER TABLE gateway_keys ADD COLUMN expires_at INTEGER;
ALTER TABLE gateway_keys ADD COLUMN rpm_limit INTEGER CHECK (rpm_limit IS NULL OR rpm_limit > 0);
ALTER TABLE gateway_keys ADD COLUMN tpm_limit INTEGER CHECK (tpm_limit IS NULL OR tpm_limit > 0);
ALTER TABLE gateway_keys ADD COLUMN token_quota INTEGER CHECK (token_quota IS NULL OR token_quota > 0);
ALTER TABLE gateway_keys ADD COLUMN quota_reset_at INTEGER;

-- +goose Down
ALTER TABLE gateway_keys DROP COLUMN quota_reset_at;
ALTER TABLE gateway_keys DROP COLUMN token_quota;
ALTER TABLE gateway_keys DROP COLUMN tpm_limit;
ALTER TABLE gateway_keys DROP COLUMN rpm_limit;
ALTER TABLE gateway_keys DROP COLUMN expires_at;
