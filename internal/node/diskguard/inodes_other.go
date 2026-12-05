//go:build !unix

package diskguard

func volumeInodes(string) (total, free uint64, ok bool) {
	return 0, 0, false
}
