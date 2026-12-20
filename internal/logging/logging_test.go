package logging

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"testing"
)

func TestOpenBesideExecutableAppends(t *testing.T) {
	executable, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	name := fmt.Sprintf("game-tunnel-logging-test-%d.log", os.Getpid())
	path := filepath.Join(filepath.Dir(executable), name)
	t.Cleanup(func() { _ = os.Remove(path) })

	first, gotPath, err := OpenBesideExecutable(name)
	if err != nil {
		t.Fatalf("first OpenBesideExecutable: %v", err)
	}
	if gotPath != path {
		t.Fatalf("log path = %q, want %q", gotPath, path)
	}
	if _, err := first.WriteString("one\n"); err != nil {
		t.Fatalf("first write: %v", err)
	}
	if err := first.Close(); err != nil {
		t.Fatalf("first close: %v", err)
	}

	second, _, err := OpenBesideExecutable(name)
	if err != nil {
		t.Fatalf("second OpenBesideExecutable: %v", err)
	}
	if _, err := second.WriteString("two\n"); err != nil {
		t.Fatalf("second write: %v", err)
	}
	if err := second.Close(); err != nil {
		t.Fatalf("second close: %v", err)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read log: %v", err)
	}
	if string(data) != "one\ntwo\n" {
		t.Fatalf("log contents = %q, want append order", data)
	}
}

func TestNewTeeWriter(t *testing.T) {
	var console bytes.Buffer
	var file bytes.Buffer
	writer := NewTeeWriter(&console, &file)
	if _, err := writer.Write([]byte("hello\n")); err != nil {
		t.Fatalf("Write: %v", err)
	}
	if console.String() != "hello\n" {
		t.Fatalf("console = %q, want hello\\n", console.String())
	}
	line := file.String()
	if !regexp.MustCompile(`^\d{4}/\d{2}/\d{2} \d{2}:\d{2}:\d{2}\.\d{6} hello\n$`).MatchString(line) {
		t.Fatalf("file line is not timestamped as expected: %q", line)
	}
}
