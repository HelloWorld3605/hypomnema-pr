package shim

// fionread is FIONREAD on macOS, _IOR('f', 127, int) in its sys/filio.h; x/sys does not name it.
const fionread = 0x4004667f
