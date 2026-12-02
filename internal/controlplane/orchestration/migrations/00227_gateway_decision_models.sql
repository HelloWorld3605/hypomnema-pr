-- The order a decision request that names no model asks the decision models in, as the owner set it on Settings →
-- Decisions or with `hypomnema decisions order` (issue #1751), kept as the image providers' order is (00077): a row a
-- model, "<provider>/<model>", with its place. Only the models of the order have a row; with no row the gateway asks
-- its default order. Read and written only by the model gateway.

-- +goose Up
CREATE TABLE gateway_decision_models (
    model      TEXT    NOT NULL PRIMARY KEY CHECK (length(model) > 0),
    position   INTEGER NOT NULL UNIQUE CHECK (position > 0),
    updated_at INTEGER NOT NULL
) STRICT;

-- +goose Down
DROP TABLE gateway_decision_models;
