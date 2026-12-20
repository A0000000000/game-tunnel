// Package logging provides helpers for logs stored beside the executable.
package logging

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"
)

const timestampLayout = "2006/01/02 15:04:05.000000"

// OpenBesideExecutable opens a log file next to the running executable. The
// file is created if needed and always opened for appending.
func OpenBesideExecutable(filename string) (*os.File, string, error) {
	executable, err := os.Executable()
	if err != nil {
		return nil, "", fmt.Errorf("resolve executable path: %w", err)
	}
	path := filepath.Join(filepath.Dir(executable), filename)
	file, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return nil, path, fmt.Errorf("open log file %s: %w", path, err)
	}
	return file, path, nil
}

// NewTeeWriter writes unchanged bytes to console and timestamped lines to
// file. It is used when the console should keep its compact, human-friendly
// format while the log file remains timestamped.
func NewTeeWriter(console, file io.Writer) io.Writer {
	if file == nil {
		return console
	}
	return &teeWriter{console: console, file: file}
}

type teeWriter struct {
	console io.Writer
	file    io.Writer
}

func (w *teeWriter) Write(p []byte) (int, error) {
	written, consoleErr := w.console.Write(p)

	stamped := make([]byte, 0, len(p)+len(timestampLayout)+1)
	stamped = append(stamped, time.Now().Format(timestampLayout)...)
	stamped = append(stamped, ' ')
	stamped = append(stamped, p...)
	if _, fileErr := w.file.Write(stamped); fileErr != nil && consoleErr == nil {
		consoleErr = fileErr
	}
	return written, consoleErr
}
