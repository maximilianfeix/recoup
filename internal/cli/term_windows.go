package cli

import (
	"os"
	"syscall"
	"unsafe"
)

// enableColor turns on escape sequences, which older Windows consoles need.
func enableColor(f *os.File) bool {
	k := syscall.NewLazyDLL("kernel32.dll")
	var mode uint32
	h := f.Fd()
	if ok, _, _ := k.NewProc("GetConsoleMode").Call(h, uintptr(unsafe.Pointer(&mode))); ok == 0 {
		return false
	}
	const vt = 4 // ENABLE_VIRTUAL_TERMINAL_PROCESSING
	if mode&vt != 0 {
		return true
	}
	ok, _, _ := k.NewProc("SetConsoleMode").Call(h, uintptr(mode|vt))
	return ok != 0
}
