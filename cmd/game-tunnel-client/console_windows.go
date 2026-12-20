//go:build windows

package main

import (
	"os"
	"sync"
	"syscall"
	"unsafe"
)

const (
	enableLineInput = 0x0002
	enableEchoInput = 0x0004
)

var (
	consoleKernel32    = syscall.NewLazyDLL("kernel32.dll")
	procGetConsoleMode = consoleKernel32.NewProc("GetConsoleMode")
	procSetConsoleMode = consoleKernel32.NewProc("SetConsoleMode")
)

// init switches the Windows console to UTF-8 so the Chinese status messages
// are readable in cmd.exe as well as Windows Terminal.
func init() {
	kernel32 := syscall.NewLazyDLL("kernel32.dll")
	setOutputCodePage := kernel32.NewProc("SetConsoleOutputCP")
	setInputCodePage := kernel32.NewProc("SetConsoleCP")
	_, _, _ = setOutputCodePage.Call(65001)
	_, _, _ = setInputCodePage.Call(65001)
}

// enableSingleKeyInput disables line buffering and echo so the console receives
// a key (such as p) immediately without waiting for Enter. Processed input is
// left enabled so Ctrl+C still works.
func enableSingleKeyInput() (func(), error) {
	handle := syscall.Handle(os.Stdin.Fd())
	var original uint32
	ok, _, callErr := procGetConsoleMode.Call(uintptr(handle), uintptr(unsafe.Pointer(&original)))
	if ok == 0 {
		return nil, callErr
	}

	raw := original &^ (enableLineInput | enableEchoInput)
	ok, _, callErr = procSetConsoleMode.Call(uintptr(handle), uintptr(raw))
	if ok == 0 {
		return nil, callErr
	}

	var once sync.Once
	restore := func() {
		once.Do(func() {
			_, _, _ = procSetConsoleMode.Call(uintptr(handle), uintptr(original))
		})
	}
	return restore, nil
}
