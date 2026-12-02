-- OpenRouter as a built-in provider (issue #1216), as opencode-go is (00120): the owner adds an OpenRouter API key
-- as an account (`accounts add openrouter <label> --token -`, or the Models page), and the gateway asks OpenRouter's
-- decision models with it on POST /v1/systemone as openrouter/<vendor>/<model> (9Router
-- open-sse/providers/registry/openrouter.js systemoneConfig; OmniRoute open-sse/config/systemOneRegistry.ts). Its
-- chat models are not switched on: it lists none, and the gateway serves no chat of its kind. A provider the owner
-- already named openrouter is left as it is, as opencode-zen's seed leaves one: the decision models are then not
-- served, and each decision says the name is held by a provider of another kind (modelgateway/systemone.go).

-- +goose Up
INSERT INTO providers (name, kind, source, created_at, updated_at)
SELECT 'openrouter', 'openrouter',
       'name: openrouter
kind: openrouter
models: []
', 0, 0
WHERE NOT EXISTS (SELECT 1 FROM providers WHERE name = 'openrouter');

-- +goose Down
DELETE FROM providers WHERE name = 'openrouter' AND kind = 'openrouter';
