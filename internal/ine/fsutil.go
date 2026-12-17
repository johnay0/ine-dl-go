package ine

import (
	"bufio"
	"errors"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"unicode/utf8"
)

// maxNameBytes keeps "NN - <name>_quiz_notsolved.txt" under the 255 byte
// file name limit of common file systems.
const maxNameBytes = 180

// sanitize turns an INE title into a safe file name for the current OS.
func sanitize(name string) string {
	return sanitizeFor(name, runtime.GOOS == "windows")
}

// sanitizeFor replaces path separators and control characters (and, for
// Windows, the characters it forbids in file names) with "_", trims spaces and
// limits the length. Titles that are already safe are kept unchanged, so
// downloads made by the Python version are recognised.
func sanitizeFor(name string, windows bool) string {
	invalid := "/\\"
	if windows {
		invalid = `/\<>:"|?*`
	}
	var b strings.Builder
	for _, r := range name {
		switch {
		case r < 0x20 || r == 0x7f:
			b.WriteByte(' ')
		case strings.ContainsRune(invalid, r):
			b.WriteByte('_')
		default:
			b.WriteRune(r)
		}
	}
	s := strings.TrimSpace(b.String())
	if len(s) > maxNameBytes {
		s = s[:maxNameBytes]
		for !utf8.ValidString(s) {
			s = s[:len(s)-1]
		}
		s = strings.TrimSpace(s)
	}
	if windows {
		s = strings.TrimRight(s, ". ")
	}
	if s == "" || s == "." || s == ".." {
		return "untitled"
	}
	return s
}

// safeRelPath validates a relative URL path from a slide page (such as
// "data/player.js") and returns it as an OS path that stays inside the
// slide directory.
func safeRelPath(p string) (string, bool) {
	if p == "" || strings.Contains(p, ":") || strings.HasPrefix(p, "/") || strings.HasPrefix(p, "\\") {
		return "", false
	}
	clean := path.Clean(p)
	if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") || strings.Contains(clean, "\\") {
		return "", false
	}
	return filepath.FromSlash(clean), true
}

func fileExists(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && fi.Mode().IsRegular()
}

// writeFileAtomic writes data to p through a temporary file, so p never
// exists half-written.
func writeFileAtomic(p string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, p); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

// resumeLog is the resume_file.txt of a course: the UUIDs of videos and quizzes
// already saved, so they are skipped without calling the API. INE counts video
// API calls towards a daily limit, and every quiz call creates an attempt.
type resumeLog struct {
	path string
	mu   sync.Mutex
	done map[string]bool
}

func openResumeLog(p string) (*resumeLog, error) {
	r := &resumeLog{path: p, done: map[string]bool{}}
	f, err := os.Open(p)
	if errors.Is(err, os.ErrNotExist) {
		return r, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if id := strings.TrimSpace(sc.Text()); id != "" {
			r.done[id] = true
		}
	}
	return r, sc.Err()
}

func (r *resumeLog) has(id string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.done[id]
}

func (r *resumeLog) add(id string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.done[id] {
		return nil
	}
	f, err := os.OpenFile(r.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	if _, err := f.WriteString(id + "\n"); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	r.done[id] = true
	return nil
}
