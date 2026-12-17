package ine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/johnay0/ine-dl-go/internal/logx"
)

const (
	// stallTimeout aborts (and then resumes) a download that receives nothing for this long.
	stallTimeout = 2 * time.Minute
	// progressEvery is how often a running download logs its progress.
	progressEvery = 15 * time.Second
)

// permanentError marks a download failure that retrying won't fix.
type permanentError struct{ err error }

func (e permanentError) Error() string { return e.err.Error() }
func (e permanentError) Unwrap() error { return e.err }

// downloadFile saves url to dest unless dest exists. Data goes to
// dest+".part" first, so an interrupted download resumes from where it
// stopped, in this run or the next one.
func (c *Client) downloadFile(ctx context.Context, url, dest string) error {
	if fileExists(dest) {
		return nil
	}
	if url == "" {
		return errors.New("no download URL")
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return err
	}
	part := dest + ".part"
	name := filepath.Base(dest)
	for attempt := 1; ; attempt++ {
		err := c.downloadOnce(ctx, url, part, name)
		if err == nil {
			if err := os.Rename(part, dest); err != nil {
				return err
			}
			c.log.Successf("Saved '%s'", dest)
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		var perm permanentError
		if errors.As(err, &perm) || attempt > c.maxRetries {
			return fmt.Errorf("downloading '%s': %w", name, err)
		}
		c.log.Warnf("Download of '%s' interrupted (%v), resuming in %s (retry %d/%d)", name, err, c.retryDelay, attempt, c.maxRetries)
		if err := sleep(ctx, c.retryDelay); err != nil {
			return err
		}
	}
}

// downloadOnce makes one attempt at completing part.
func (c *Client) downloadOnce(ctx context.Context, url, part, name string) error {
	var offset int64
	if fi, err := os.Stat(part); err == nil {
		offset = fi.Size()
	}

	reqCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, url, nil)
	if err != nil {
		return permanentError{err}
	}
	req.Header.Set("User-Agent", userAgent)
	// Ask for the bytes as stored, so offsets and lengths match the file.
	req.Header.Set("Accept-Encoding", "identity")
	if offset > 0 {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-", offset))
	}
	res, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()

	flags := os.O_CREATE | os.O_WRONLY
	total := int64(-1)
	switch res.StatusCode {
	case http.StatusOK:
		// A full response: start over (the server ignored any Range header).
		flags |= os.O_TRUNC
		offset = 0
		total = res.ContentLength
	case http.StatusPartialContent:
		start, size, ok := parseContentRange(res.Header.Get("Content-Range"))
		if !ok || start != offset {
			os.Remove(part)
			return fmt.Errorf("server resumed at an unexpected offset (%q), restarting", res.Header.Get("Content-Range"))
		}
		flags |= os.O_APPEND
		total = size
	case http.StatusRequestedRangeNotSatisfiable:
		// Usually the .part file is already complete.
		if _, size, ok := parseContentRange(res.Header.Get("Content-Range")); ok && size == offset {
			return nil
		}
		os.Remove(part)
		return errors.New("server refused to resume, restarting")
	default:
		se := &StatusError{Method: http.MethodGet, URL: url, Status: res.StatusCode}
		if res.StatusCode >= 500 || res.StatusCode == http.StatusTooManyRequests || res.StatusCode == http.StatusRequestTimeout {
			return se
		}
		return permanentError{se}
	}

	if offset > 0 {
		c.log.Infof("Resuming '%s' at %s of %s", name, humanBytes(offset), humanBytes(total))
	} else {
		c.log.Infof("Downloading '%s' (%s)", name, humanBytes(total))
	}

	f, err := os.OpenFile(part, flags, 0o644)
	if err != nil {
		return permanentError{err}
	}
	body := &watchedReader{r: res.Body, stall: time.AfterFunc(stallTimeout, cancel)}
	pw := &progressWriter{w: f, done: offset, total: total, name: name, log: c.log, last: time.Now()}
	n, copyErr := io.Copy(pw, body)
	body.stall.Stop()
	closeErr := f.Close()

	switch {
	case copyErr != nil && ctx.Err() == nil && reqCtx.Err() != nil:
		return fmt.Errorf("no data received for %s", stallTimeout)
	case copyErr != nil:
		return copyErr
	case closeErr != nil:
		return permanentError{closeErr}
	case res.ContentLength >= 0 && n != res.ContentLength:
		return io.ErrUnexpectedEOF
	}
	return nil
}

// parseContentRange parses "bytes start-end/size" and "bytes */size"; size
// is -1 when unknown ("*").
func parseContentRange(v string) (start, size int64, ok bool) {
	v, found := strings.CutPrefix(strings.TrimSpace(v), "bytes ")
	if !found {
		return 0, 0, false
	}
	rng, sz, found := strings.Cut(v, "/")
	if !found {
		return 0, 0, false
	}
	size = -1
	if sz != "*" {
		n, err := strconv.ParseInt(sz, 10, 64)
		if err != nil {
			return 0, 0, false
		}
		size = n
	}
	if rng == "*" {
		return 0, size, true
	}
	first, _, found := strings.Cut(rng, "-")
	if !found {
		return 0, 0, false
	}
	start, err := strconv.ParseInt(first, 10, 64)
	if err != nil {
		return 0, 0, false
	}
	return start, size, true
}

// watchedReader resets the stall timer whenever data arrives.
type watchedReader struct {
	r     io.Reader
	stall *time.Timer
}

func (w *watchedReader) Read(p []byte) (int, error) {
	n, err := w.r.Read(p)
	if n > 0 {
		w.stall.Reset(stallTimeout)
	}
	return n, err
}

// progressWriter logs the progress of a long download now and then.
type progressWriter struct {
	w           io.Writer
	done, total int64
	name        string
	log         *logx.Logger
	last        time.Time
}

func (p *progressWriter) Write(b []byte) (int, error) {
	n, err := p.w.Write(b)
	p.done += int64(n)
	if time.Since(p.last) >= progressEvery {
		p.last = time.Now()
		if p.total > 0 {
			p.log.Infof("'%s': %d%% (%s of %s)", p.name, p.done*100/p.total, humanBytes(p.done), humanBytes(p.total))
		} else {
			p.log.Infof("'%s': %s", p.name, humanBytes(p.done))
		}
	}
	return n, err
}

func humanBytes(n int64) string {
	if n < 0 {
		return "unknown size"
	}
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}
