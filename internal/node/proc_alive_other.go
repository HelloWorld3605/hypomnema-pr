//go:build !unix

package node

func processAlive(int) bool { return false }
