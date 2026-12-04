package claude

import "encoding/binary"

// xxh64 is XXH64 as Claude Code computes its CCH: the same algorithm and seed
// CLIProxyAPI uses (github.com/pierrec/xxHash/xxHash64). Implemented here so
// the gateway does not take a hash-library dependency for one 64-bit digest.

const (
	xxhPrime1 uint64 = 11400714785074694791
	xxhPrime2 uint64 = 14029467366897019727
	xxhPrime3 uint64 = 1609587929392839161
	xxhPrime4 uint64 = 9650029242287828579
	xxhPrime5 uint64 = 2870177450012600261
)

func xxh64Round(acc, input uint64) uint64 {
	acc += input * xxhPrime2
	acc = acc<<31 | acc>>33
	acc *= xxhPrime1

	return acc
}

func xxh64MergeRound(acc, value uint64) uint64 {
	acc ^= xxh64Round(0, value)
	acc = acc*xxhPrime1 + xxhPrime4

	return acc
}

func xxh64(seed uint64, data []byte) uint64 {
	n := len(data)
	var hash uint64

	if n >= 32 {
		v1 := seed + xxhPrime1 + xxhPrime2
		v2 := seed + xxhPrime2
		v3 := seed
		v4 := seed - xxhPrime1

		for offset := 0; offset+32 <= n; offset += 32 {
			v1 = xxh64Round(v1, binary.LittleEndian.Uint64(data[offset:]))
			v2 = xxh64Round(v2, binary.LittleEndian.Uint64(data[offset+8:]))
			v3 = xxh64Round(v3, binary.LittleEndian.Uint64(data[offset+16:]))
			v4 = xxh64Round(v4, binary.LittleEndian.Uint64(data[offset+24:]))
		}

		hash = rotl64(v1, 1) + rotl64(v2, 7) + rotl64(v3, 12) + rotl64(v4, 18)
		hash = xxh64MergeRound(hash, v1)
		hash = xxh64MergeRound(hash, v2)
		hash = xxh64MergeRound(hash, v3)
		hash = xxh64MergeRound(hash, v4)
		data = data[(n/32)*32:]
	} else {
		hash = seed + xxhPrime5
	}

	hash += uint64(n)

	for len(data) >= 8 {
		k1 := xxh64Round(0, binary.LittleEndian.Uint64(data))
		hash ^= k1
		hash = rotl64(hash, 27)*xxhPrime1 + xxhPrime4
		data = data[8:]
	}

	if len(data) >= 4 {
		hash ^= uint64(binary.LittleEndian.Uint32(data)) * xxhPrime1
		hash = rotl64(hash, 23)*xxhPrime2 + xxhPrime3
		data = data[4:]
	}

	for _, b := range data {
		hash ^= uint64(b) * xxhPrime5
		hash = rotl64(hash, 11) * xxhPrime1
	}

	hash ^= hash >> 33
	hash *= xxhPrime2
	hash ^= hash >> 29
	hash *= xxhPrime3
	hash ^= hash >> 32

	return hash
}

func rotl64(value uint64, bits uint) uint64 {
	return value<<bits | value>>(64-bits)
}
