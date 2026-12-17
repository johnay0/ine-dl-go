package ine

import (
	"bytes"
	"context"
	"crypto/rand"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func randomBytes(t *testing.T, n int) []byte {
	t.Helper()
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return b
}

func testClient() *Client {
	return NewClient(Options{RetryDelay: time.Millisecond, MaxRetries: 3})
}

func TestDownloadResumesPartFile(t *testing.T) {
	data := randomBytes(t, 1<<20)
	var mu sync.Mutex
	var ranges []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		ranges = append(ranges, r.Header.Get("Range"))
		mu.Unlock()
		http.ServeContent(w, r, "v.mp4", time.Time{}, bytes.NewReader(data))
	}))
	defer srv.Close()

	dest := filepath.Join(t.TempDir(), "v.mp4")
	if err := os.WriteFile(dest+".part", data[:300000], 0o644); err != nil {
		t.Fatal(err)
	}
	if err := testClient().downloadFile(context.Background(), srv.URL, dest); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(dest); !bytes.Equal(got, data) {
		t.Fatalf("downloaded %d bytes, content mismatch", len(got))
	}
	if _, err := os.Stat(dest + ".part"); !os.IsNotExist(err) {
		t.Fatal(".part file left behind")
	}
	if len(ranges) != 1 || ranges[0] != "bytes=300000-" {
		t.Fatalf("Range headers = %q, want [bytes=300000-]", ranges)
	}
}

func TestDownloadRestartsWhenRangeIgnored(t *testing.T) {
	data := []byte("the complete file")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", strconv.Itoa(len(data)))
		w.Write(data) // always 200, whatever the Range header
	}))
	defer srv.Close()
	dest := filepath.Join(t.TempDir(), "f.bin")
	os.WriteFile(dest+".part", []byte("garbage that must go"), 0o644)
	if err := testClient().downloadFile(context.Background(), srv.URL, dest); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(dest); !bytes.Equal(got, data) {
		t.Fatalf("got %q, want %q", got, data)
	}
}

func TestDownloadCompletePartFile(t *testing.T) {
	data := []byte("already all here")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.ServeContent(w, r, "f", time.Time{}, bytes.NewReader(data))
	}))
	defer srv.Close()
	dest := filepath.Join(t.TempDir(), "f.bin")
	os.WriteFile(dest+".part", data, 0o644)
	if err := testClient().downloadFile(context.Background(), srv.URL, dest); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(dest); !bytes.Equal(got, data) {
		t.Fatalf("got %q, want %q", got, data)
	}
}

func TestDownloadResumesAfterDroppedConnection(t *testing.T) {
	data := randomBytes(t, 256<<10)
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			// Promise the whole file, send half, then drop the connection.
			w.Header().Set("Content-Length", strconv.Itoa(len(data)))
			w.Write(data[:len(data)/2])
			w.(http.Flusher).Flush()
			panic(http.ErrAbortHandler)
		}
		http.ServeContent(w, r, "f", time.Time{}, bytes.NewReader(data))
	}))
	defer srv.Close()
	dest := filepath.Join(t.TempDir(), "f.bin")
	if err := testClient().downloadFile(context.Background(), srv.URL, dest); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(dest); !bytes.Equal(got, data) {
		t.Fatalf("downloaded %d bytes, content mismatch", len(got))
	}
	if calls.Load() != 2 {
		t.Fatalf("%d requests, want 2", calls.Load())
	}
}

func TestDownloadClientErrorIsPermanent(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		http.Error(w, "AccessDenied", http.StatusForbidden)
	}))
	defer srv.Close()
	dest := filepath.Join(t.TempDir(), "f.bin")
	err := testClient().downloadFile(context.Background(), srv.URL+"?X-Amz-Signature=secret", dest)
	if !isStatus(err, http.StatusForbidden) || calls.Load() != 1 {
		t.Fatalf("err = %v after %d calls; want HTTP 403 after 1 call", err, calls.Load())
	}
	if bytes.Contains([]byte(err.Error()), []byte("secret")) {
		t.Fatalf("error leaks the URL signature: %v", err)
	}
	if fileExists(dest) {
		t.Fatal("destination created for a failed download")
	}
}

func TestDownloadSkipsExistingFile(t *testing.T) {
	dest := filepath.Join(t.TempDir(), "f.bin")
	os.WriteFile(dest, []byte("keep"), 0o644)
	if err := testClient().downloadFile(context.Background(), "http://127.0.0.1:1/unreachable", dest); err != nil {
		t.Fatal(err)
	}
}

func TestParseContentRange(t *testing.T) {
	tests := []struct {
		in          string
		start, size int64
		ok          bool
	}{
		{"bytes 100-199/1000", 100, 1000, true},
		{"bytes 0-0/*", 0, -1, true},
		{"bytes */500", 0, 500, true},
		{"items 1-2/3", 0, 0, false},
		{"bytes x-1/2", 0, 0, false},
		{"", 0, 0, false},
	}
	for _, tt := range tests {
		start, size, ok := parseContentRange(tt.in)
		if start != tt.start || size != tt.size || ok != tt.ok {
			t.Errorf("parseContentRange(%q) = %d, %d, %v; want %d, %d, %v", tt.in, start, size, ok, tt.start, tt.size, tt.ok)
		}
	}
}

func TestHumanBytes(t *testing.T) {
	for in, want := range map[int64]string{-1: "unknown size", 512: "512 B", 1536: "1.5 KiB", 5 << 30: "5.0 GiB"} {
		if got := humanBytes(in); got != want {
			t.Errorf("humanBytes(%d) = %q, want %q", in, got, want)
		}
	}
}
