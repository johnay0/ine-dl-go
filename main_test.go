package main

import (
	"bytes"
	"io"
	"strings"
	"testing"
)

func TestParseFlagsAcceptsPythonForms(t *testing.T) {
	tests := []struct {
		args  []string
		check func(options) bool
	}{
		{[]string{"-lct"}, func(o options) bool { return o.listCategories }},
		{[]string{"--list-categories"}, func(o options) bool { return o.listCategories }},
		{[]string{"-lcc"}, func(o options) bool { return o.listCourses }},
		{[]string{"--list-categories-courses", "cat"}, func(o options) bool { return o.listCategoryCourses == "cat" }},
		{[]string{"-lcct", "cat"}, func(o options) bool { return o.listCategoryCourses == "cat" }},
		{[]string{"-c", "a,b", "-p", "4"}, func(o options) bool { return o.course == "a,b" && o.processes == 4 }},
		{[]string{"--course=a", "--processes=3"}, func(o options) bool { return o.course == "a" && o.processes == 3 }},
		{[]string{"-ct", "cat", "-l", "x.log"}, func(o options) bool { return o.category == "cat" && o.logFile == "x.log" }},
		{[]string{"--all", "-o", "/tmp/out", "--refresh"}, func(o options) bool { return o.all && o.output == "/tmp/out" && o.refresh }},
		{[]string{"-a", "--config", "c.json"}, func(o options) bool { return o.all && o.config == "c.json" && o.processes == 2 }},
		{[]string{"--all", "--video-source", "jwp"}, func(o options) bool { return o.videoSource == "jwp" }},
	}
	for _, tt := range tests {
		o, _, err := parseFlags(tt.args, io.Discard, false)
		if err != nil || !tt.check(o) || !o.hasAction() {
			t.Errorf("parseFlags(%q) = %+v, %v", tt.args, o, err)
		}
	}
}

func TestParseFlagsRejectsBadInput(t *testing.T) {
	for _, args := range [][]string{{"-p", "0", "-a"}, {"--nope"}, {"-a", "extra"}, {"-p", "x"}, {"-a", "--video-source", "youtube"}} {
		if _, _, err := parseFlags(args, io.Discard, false); err == nil {
			t.Errorf("parseFlags(%q) succeeded, want an error", args)
		}
	}
}

func TestRunWithoutActionPrintsHelp(t *testing.T) {
	var out, errOut bytes.Buffer
	if code := run(nil, &out, &errOut); code != 0 {
		t.Fatalf("exit code %d", code)
	}
	if !strings.Contains(out.String(), "██") {
		t.Error("banner missing")
	}
	for _, want := range []string{"--list-categories", "--course ID", "INE_USERNAME"} {
		if !strings.Contains(errOut.String(), want) {
			t.Errorf("help lacks %q:\n%s", want, errOut.String())
		}
	}
}

func TestRunVersionAndErrors(t *testing.T) {
	var out bytes.Buffer
	if code := run([]string{"--version"}, &out, io.Discard); code != 0 || !strings.Contains(out.String(), "ine-dl dev") {
		t.Errorf("--version: code %d, output %q", code, out.String())
	}
	if code := run([]string{"--bogus"}, io.Discard, io.Discard); code != 2 {
		t.Errorf("unknown flag: exit code %d, want 2", code)
	}
	if code := run([]string{"-h"}, io.Discard, io.Discard); code != 0 {
		t.Errorf("-h: exit code %d, want 0", code)
	}
}

func TestRunWithoutCredentialsFails(t *testing.T) {
	t.Setenv("INE_USERNAME", "")
	t.Setenv("INE_PASSWORD", "")
	var out bytes.Buffer
	code := run([]string{"-lct", "--config", t.TempDir() + "/missing.json"}, &out, io.Discard)
	if code != 1 || !strings.Contains(out.String(), "No credentials were entered") {
		t.Errorf("exit code %d, output:\n%s", code, out.String())
	}
}
