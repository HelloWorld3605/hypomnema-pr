package shim

import "golang.org/x/sys/unix"

// fionread is Linux's FIONREAD, which x/sys names TIOCINQ.
const fionread = unix.TIOCINQ
