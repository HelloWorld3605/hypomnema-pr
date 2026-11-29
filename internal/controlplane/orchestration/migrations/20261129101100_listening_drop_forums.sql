-- The Vietnamese forums Voz, Tinhte and Otofun are no longer listening sources: their threads come through the web
-- source (issue #1373). Their switches, backends' order and last answers, and daily readings are dropped, as 00069
-- dropped the rows of the removed SearXNG provider. A forum had no signed-in account (listening_accounts).

-- +goose Up
DELETE FROM listening_readings WHERE source IN ('voz', 'tinhte', 'otofun');
DELETE FROM listening_backends WHERE source IN ('voz', 'tinhte', 'otofun');
DELETE FROM listening_sources WHERE source IN ('voz', 'tinhte', 'otofun');

-- +goose Down
-- The rows are gone; a source with none is read as never set and never read.
SELECT 1;
