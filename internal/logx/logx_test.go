package logx

import (
	"bytes"
	"testing"
	"time"
)

func TestFormat(t *testing.T) {
	var out, file bytes.Buffer
	l := New(&out, false)
	l.now = func() time.Time { return time.Date(2026, 1, 2, 15, 4, 5, 0, time.UTC) }
	l.SetFile(&file)
	l.Infof("hello %s", "world")
	l.Successf("done")
	want := "2026-01-02 15:04:05 | INFO    | hello world\n2026-01-02 15:04:05 | SUCCESS | done\n"
	if out.String() != want || file.String() != want {
		t.Fatalf("out = %q\nfile = %q\nwant %q", out.String(), file.String(), want)
	}
}

func TestColorOnlyOnTerminalOutput(t *testing.T) {
	var out, file bytes.Buffer
	l := New(&out, true)
	l.SetFile(&file)
	l.Errorf("bad")
	if !bytes.Contains(out.Bytes(), []byte("\033[1;31m")) {
		t.Errorf("colored output lacks the error color: %q", out.String())
	}
	if bytes.Contains(file.Bytes(), []byte("\033")) {
		t.Errorf("log file contains ANSI codes: %q", file.String())
	}
}
