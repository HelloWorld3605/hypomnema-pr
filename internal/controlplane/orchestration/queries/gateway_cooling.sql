-- name: ListGatewayModelCooling :many
SELECT * FROM gateway_model_cooling WHERE resets_at > @now;

-- name: GetGatewayModelCooling :one
SELECT * FROM gateway_model_cooling WHERE route = @route AND model = @model;

-- name: ListGatewayModelCoolingUntil :many
SELECT * FROM gateway_model_cooling WHERE resets_at = @resets_at ORDER BY route, model;

-- name: DeleteGatewayModelCoolingUntil :execrows
DELETE FROM gateway_model_cooling WHERE route = @route AND model = @model AND resets_at = @resets_at;

-- name: ListGatewayModelTargetKinds :many
-- The targets of a model of the gateway's own table, with the kind of each one's provider.
SELECT t.upstream_model, p.kind FROM gateway_model_targets t JOIN providers p ON p.name = t.provider
WHERE t.model = @model ORDER BY t.position;

-- name: GatewayModelExists :one
SELECT count(*) FROM gateway_models WHERE name = @name;
