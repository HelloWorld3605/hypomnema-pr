package shim

import (
	"errors"
	"strings"

	"golang.org/x/sys/unix"
)

// proofBoot is macOS's boot session UUID (kern.bootsessionuuid), which the kernel makes at each boot and keeps for
// the boot's whole life. kern.boottime is not used: the kernel recomputes it from the wall clock and the uptime, so a
// clock step or a sleep shifts it within one boot (agent-of-empires' recovery ledger moved from kern.boottime to
// kern.bootsessionuuid for that reason, commit 93ef540; subc-os's boot_id reads the same sysctl). It is the stop
// proof's alone (Proof): the boot ID a hello says and a recorded kill checks stays empty on macOS.
func proofBoot() (string, error) {
	uuid, err := unix.Sysctl("kern.bootsessionuuid")
	if err != nil {
		return "", err
	}

	uuid = strings.ToLower(strings.TrimSpace(uuid))
	if uuid == "" || strings.Trim(uuid, "0-") == "" {
		return "", errors.New("kern.bootsessionuuid is empty")
	}

	return uuid, nil
}
