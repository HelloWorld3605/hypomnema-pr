-- The machine's boot ID a node said at its last hello that carried one (issue #1608), as the kubelet keeps
-- NodeSystemInfo.BootID: a hello with a different one records that the machine rebooted. Empty: no hello has said one
-- yet (a node from before, or an older release), so the first one said records no reboot.

-- +goose Up
ALTER TABLE nodes ADD COLUMN boot_id TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE nodes DROP COLUMN boot_id;
