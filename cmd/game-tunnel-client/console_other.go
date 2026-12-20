//go:build !windows && !darwin

package main

import "errors"

// enableSingleKeyInput is only implemented for the Windows console and the
// macOS terminal. Other development targets fall back to line-based commands.
func enableSingleKeyInput() (func(), error) {
	return nil, errors.New("single-key console input is only available on Windows")
}
