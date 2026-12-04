package modelgateway

import "sync"

const (
	// sseScannerBufSize is the initial 64 KiB read buffer handed to bufio.Scanner for SSE streams.
	// Learned from 9router-go (internal/proxy/sse_scanner.go:17-26) and sub2api
	// (backend/internal/service/sse_scanner_buffer_pool.go:5-29).
	sseScannerBufSize = 64 << 10

	// sseScannerMaxPoolCap caps the capacity of a buffer returned to sseScannerBufPool so a slice
	// that grew past the standard size is dropped for GC rather than pinned in the pool.
	sseScannerMaxPoolCap = 64 << 10
)

// sseScannerBufPool recycles 64 KiB SSE scanner buffers as *[]byte pointers so sync.Pool.Put
// incurs zero interface-boxing allocations.
var sseScannerBufPool = sync.Pool{
	New: func() any {
		b := make([]byte, 0, sseScannerBufSize)
		return &b
	},
}

// getSSEScannerBuf returns a length-0 pooled buffer with at least sseScannerBufSize capacity.
func getSSEScannerBuf() *[]byte {
	bp, ok := sseScannerBufPool.Get().(*[]byte)
	if !ok || bp == nil || cap(*bp) < sseScannerBufSize {
		b := make([]byte, 0, sseScannerBufSize)
		return &b
	}

	*bp = (*bp)[:0]

	return bp
}

// putSSEScannerBuf returns bp to sseScannerBufPool unless it is nil, undersized, or grew beyond
// sseScannerMaxPoolCap.
func putSSEScannerBuf(bp *[]byte) {
	if bp == nil || cap(*bp) < sseScannerBufSize || cap(*bp) > sseScannerMaxPoolCap {
		return
	}

	*bp = (*bp)[:0]
	sseScannerBufPool.Put(bp)
}
