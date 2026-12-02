-- The realtime model each audio provider streams a meeting recorded live to, as the owner chose it on Settings →
-- Gateway → Audio (issue #1732; LiveKit and pipecat take the realtime model as a setting), beside the transcription
-- model of 00189. Empty: the provider's default (speech.Model with the live kind). Read and written only by the model
-- gateway.

-- +goose Up
ALTER TABLE gateway_audio_providers ADD COLUMN live_model TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE gateway_audio_providers DROP COLUMN live_model;
