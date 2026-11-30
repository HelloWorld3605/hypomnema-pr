-- The vendor's models the owner hid from the lists offered to clients and pickers (issue #1401), by provider, kept
-- apart from the provider's list of models, as 9router keeps its disabled models apart from the provider's catalog
-- (src/lib/db/repos/disabledModelsRepo.js) and t3code its hiddenModels apart from what a provider reports
-- (packages/contracts/src/settings.ts:386). A provider's YAML is written again whenever its vendor's list is read
-- (AddProviderModels, SetProviderModels) and ApplyProvider replaces its models, so a name kept here survives each.
-- A name the vendor no longer lists stays, and is hidden again if the vendor lists it again. A hidden model is still
-- served by name: nothing that routes a request reads this table.

-- +goose Up
CREATE TABLE hidden_models (
    provider TEXT NOT NULL REFERENCES providers (name) ON DELETE CASCADE,
    model    TEXT NOT NULL CHECK (length(model) > 0),
    PRIMARY KEY (provider, model)
) STRICT;

-- +goose Down
DROP TABLE hidden_models;
