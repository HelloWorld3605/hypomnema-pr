//go:build !linux && !darwin

package shim

// proofBoot is empty where the system names no boot: only a never-written pid proves a stop there.
func proofBoot() (string, error) { return "", nil }
