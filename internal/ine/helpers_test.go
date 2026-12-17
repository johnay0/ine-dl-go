package ine

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSanitize(t *testing.T) {
	tests := []struct {
		in            string
		unix, windows string
	}{
		{"Intro to Python", "Intro to Python", "Intro to Python"},
		{"TCP/IP: Basics?", "TCP_IP: Basics?", "TCP_IP_ Basics_"},
		{`a\b<c>"d|e*`, `a_b<c>"d|e*`, "a_b_c__d_e_"},
		{"  tabs\tand\nnewlines  ", "tabs and newlines", "tabs and newlines"},
		{"trailing dots...", "trailing dots...", "trailing dots"},
		{"..", "untitled", "untitled"},
		{"", "untitled", "untitled"},
	}
	for _, tt := range tests {
		if got := sanitizeFor(tt.in, false); got != tt.unix {
			t.Errorf("sanitizeFor(%q, unix) = %q, want %q", tt.in, got, tt.unix)
		}
		if got := sanitizeFor(tt.in, true); got != tt.windows {
			t.Errorf("sanitizeFor(%q, windows) = %q, want %q", tt.in, got, tt.windows)
		}
	}
	long := strings.Repeat("é", 200) // 400 bytes
	got := sanitizeFor(long, false)
	if len(got) > maxNameBytes || !strings.HasPrefix(long, got) {
		t.Errorf("long name cut to %d bytes / invalid UTF-8", len(got))
	}
}

func TestSafeRelPath(t *testing.T) {
	ok := map[string]string{
		"data/player.js":    filepath.FromSlash("data/player.js"),
		"./data/x.js":       filepath.FromSlash("data/x.js"),
		"data/../player.js": "player.js",
	}
	for in, want := range ok {
		if got, valid := safeRelPath(in); !valid || got != want {
			t.Errorf("safeRelPath(%q) = %q, %v; want %q", in, got, valid, want)
		}
	}
	for _, in := range []string{"", "../x.js", "data/../../x.js", "/etc/passwd", "https://evil/x.js", `..\x.js`, "C:/x.js", "."} {
		if got, valid := safeRelPath(in); valid {
			t.Errorf("safeRelPath(%q) = %q, want rejected", in, got)
		}
	}
}

func TestBestSource(t *testing.T) {
	sources := []videoSource{
		{File: "a.m3u8", Type: "application/vnd.apple.mpegurl"},
		{File: "360.mp4", Width: 640, Height: 360, Filesize: 100},
		{File: "1080.mp4", Width: 1920, Height: 1080, Filesize: 900},
		{File: "720.mp4", Width: 1280, Height: 720, Filesize: 400},
	}
	if s, ok := bestSource(sources); !ok || s.File != "1080.mp4" {
		t.Errorf("bestSource = %q, %v; want 1080.mp4", s.File, ok)
	}
	noSizes := []videoSource{{File: "low.mp4", Width: 320, Height: 180}, {File: "high.mp4", Width: 1280, Height: 720}}
	if s, _ := bestSource(noSizes); s.File != "high.mp4" {
		t.Errorf("bestSource without sizes = %q, want high.mp4", s.File)
	}
	if _, ok := bestSource([]videoSource{{File: "x.m3u8?sig=1"}, {Type: "video/mp4"}, {File: "a.m4a", Type: "audio/mp4", Filesize: 1 << 40}}); ok {
		t.Error("bestSource found a source among streaming/empty/audio ones")
	}
	withAudio := []videoSource{{File: "v.mp4", Type: "video/mp4", Filesize: 10}, {File: "a.m4a", Type: "audio/mp4", Filesize: 99}}
	if s, _ := bestSource(withAudio); s.File != "v.mp4" {
		t.Errorf("bestSource picked the audio-only rendition %q", s.File)
	}
}

func TestFlexInt(t *testing.T) {
	var v struct{ A, B, C, D flexInt }
	if err := json.Unmarshal([]byte(`{"A": 12, "B": "34", "C": null, "D": "abc"}`), &v); err != nil {
		t.Fatal(err)
	}
	if v.A != 12 || v.B != 34 || v.C != 0 || v.D != 0 {
		t.Errorf("got %+v", v)
	}
}

func TestEnglishSubtitles(t *testing.T) {
	tracks := []videoTrack{
		{File: "thumbs.vtt", Kind: "thumbnails"},
		{File: "es.srt", Label: "Español", Language: "es"},
		{File: "en.srt", Label: "English (CC)", Language: "en"},
	}
	if tr, ok := englishSubtitles(tracks); !ok || tr.File != "en.srt" {
		t.Errorf("englishSubtitles = %q, %v", tr.File, ok)
	}
	if _, ok := englishSubtitles(tracks[:2]); ok {
		t.Error("found English subtitles where there are none")
	}
}

func TestQuizTitle(t *testing.T) {
	tests := []struct{ ref, name, want string }{
		{"http://x/secure/VOD-1/Converted_PTX001_Macros.mp4", "Quiz", "Converted_PTX001_Macros"},
		{"http://x/a/clip.mov?sig=1", "Quiz", "clip"},
		{"http://x/secure/VOD-3903/", "Delivering Malware: Part 1/2", "Delivering Malware: Part 1_2"},
		{"", "Quiz name", "Quiz name"},
		{"", "", "quiz-id"},
	}
	for _, tt := range tests {
		if got := quizTitle(tt.ref, tt.name, "quiz-id"); got != tt.want {
			t.Errorf("quizTitle(%q, %q) = %q, want %q", tt.ref, tt.name, got, tt.want)
		}
	}
}

func TestResumeLog(t *testing.T) {
	p := filepath.Join(t.TempDir(), "resume_file.txt")
	os.WriteFile(p, []byte("a\n\n  b  \n"), 0o644)
	r, err := openResumeLog(p)
	if err != nil {
		t.Fatal(err)
	}
	if !r.has("a") || !r.has("b") || r.has("c") {
		t.Fatal("existing entries not loaded")
	}
	if err := r.add("c"); err != nil {
		t.Fatal(err)
	}
	r.add("c")
	if got, _ := os.ReadFile(p); string(got) != "a\n\n  b  \nc\n" {
		t.Fatalf("file = %q", got)
	}
}

func TestConfigRoundTrip(t *testing.T) {
	p := filepath.Join(t.TempDir(), "config.json")
	if _, err := LoadConfig(p); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing config error = %v", err)
	}
	want := Config{Username: "u", Password: "p", JWTToken: "t"}
	if err := SaveConfig(p, want); err != nil {
		t.Fatal(err)
	}
	got, err := LoadConfig(p)
	if err != nil || got != want {
		t.Fatalf("LoadConfig = %+v, %v", got, err)
	}
	if fi, _ := os.Stat(p); fi.Mode().Perm()&0o077 != 0 && os.PathSeparator == '/' {
		t.Errorf("new config is readable by others: %v", fi.Mode())
	}
	data, _ := os.ReadFile(p)
	if !strings.Contains(string(data), `    "jwt_token": "t"`) {
		t.Errorf("config not in the Python layout:\n%s", data)
	}
}

func TestSubtitleExt(t *testing.T) {
	for in, want := range map[string]string{
		"https://cdn/x/captions/abc.vtt":       ".vtt",
		"https://cdn/x/abc.SRT?sig=1":          ".srt",
		"https://cdn/x/abc":                    ".srt",
		"https://cdn/x/abc.vtt.json?exp=1.vtt": ".srt",
	} {
		if got := subtitleExt(in); got != want {
			t.Errorf("subtitleExt(%q) = %q, want %q", in, got, want)
		}
	}
}
