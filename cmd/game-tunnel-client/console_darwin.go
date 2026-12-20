//go:build darwin

package main

import (
	"os"
	"sync"
	"syscall"
	"unsafe"
)

// enableSingleKeyInput switches the macOS Terminal from canonical line input
// to immediate one-byte reads without echo. ISIG is left enabled so Ctrl+C
// still reaches the Go signal handler.
func enableSingleKeyInput() (func(), error) {
	fd := int(os.Stdin.Fd())
	var original syscall.Termios
	if _, _, errno := syscall.Syscall(
		syscall.SYS_IOCTL,
		uintptr(fd),
		uintptr(syscall.TIOCGETA),
		uintptr(unsafe.Pointer(&original)),
	); errno != 0 {
		return nil, errno
	}

	raw := original
	raw.Lflag &^= syscall.ICANON | syscall.ECHO
	raw.Cc[syscall.VMIN] = 1
	raw.Cc[syscall.VTIME] = 0
	if _, _, errno := syscall.Syscall(
		syscall.SYS_IOCTL,
		uintptr(fd),
		uintptr(syscall.TIOCSETA),
		uintptr(unsafe.Pointer(&raw)),
	); errno != 0 {
		return nil, errno
	}

	var once sync.Once
	restore := func() {
		once.Do(func() {
			_, _, _ = syscall.Syscall(
				syscall.SYS_IOCTL,
				uintptr(fd),
				uintptr(syscall.TIOCSETA),
				uintptr(unsafe.Pointer(&original)),
			)
		})
	}
	return restore, nil
}
