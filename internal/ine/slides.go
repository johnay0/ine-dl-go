package ine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
)

var scriptSrcRe = regexp.MustCompile(`<script\s+src="([^"]+)"`)

// slideAssets are the numbered files of a slide player, fetched until the
// first number the CDN doesn't have.
var slideAssets = []struct {
	prefix, ext string
	first       int
}{
	{"slide", "css", 1},
	{"slide", "js", 1},
	{"img", "png", 0},
	{"fnt", "woff", 0},
}

// slides saves an iframe (an offline-viewable slide deck) with its player
// files, assets and attachments into "<index> - <name>_slides/".
func (j *courseJob) slides(ctx context.Context, id, dir, index string) error {
	j.log.Infof("Fetching slide '%s' from '%s'", id, j.course.Name)
	resp, err := j.c.do(ctx, request{url: j.c.ep.ContentAPI + "/api/v1/iframes/" + url.PathEscape(id) + "/media", auth: true})
	if err != nil {
		return err
	}
	var meta struct {
		Name  string   `json:"name"`
		Files []string `json:"files"`
		URL   string   `json:"url"`
	}
	if err := json.Unmarshal(resp.body, &meta); err != nil {
		return fmt.Errorf("parsing slide metadata: %w", err)
	}
	if meta.Name == "" {
		meta.Name = id
	}
	// The response sets the CloudFront cookies that unlock the slide files.
	cookie := cookieHeader(resp.cookies)

	slideDir := filepath.Join(dir, fmt.Sprintf("%s - %s_slides", index, sanitize(meta.Name)))
	dataDir := filepath.Join(slideDir, "data")
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		return err
	}

	for _, f := range meta.Files {
		if err := j.attachment(ctx, f, slideDir); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			j.log.Errorf("There was an issue fetching the file %s of slide %s: %v", f, id, err)
		}
	}

	slash := strings.LastIndex(meta.URL, "/")
	if meta.URL == "" || slash < 0 {
		return errors.New("the slide has no player URL")
	}
	base := meta.URL[:slash]

	fetched := 0 // new files of the player, to tell a fresh download from a skipped one
	indexPath := filepath.Join(slideDir, "index.html")
	page, err := os.ReadFile(indexPath)
	if err != nil {
		j.log.Infof("Downloading index.html from %s", meta.URL)
		resp, err := j.c.do(ctx, request{url: meta.URL, cdn: true, cookie: cookie})
		if err != nil {
			return fmt.Errorf("fetching the slide index: %w", err)
		}
		page = resp.body
		if err := writeFileAtomic(indexPath, page); err != nil {
			return err
		}
		fetched++
	}

	// The player scripts referenced by index.html, e.g. data/player.js.
	for _, m := range scriptSrcRe.FindAllSubmatch(page, -1) {
		src, _, _ := strings.Cut(string(m[1]), "?")
		rel, ok := safeRelPath(src)
		if !ok {
			j.log.Debugf("Skipping script '%s' of slide %s", src, id)
			continue
		}
		dest := filepath.Join(slideDir, rel)
		if fileExists(dest) {
			continue
		}
		resp, err := j.c.do(ctx, request{url: base + "/" + src, cdn: true, cookie: cookie})
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			j.log.Errorf("There was an issue fetching the file %s of slide %s: %v", src, id, err)
			continue
		}
		if err := writeFileAtomic(dest, resp.body); err != nil {
			return err
		}
		fetched++
		j.log.Successf("Writing '%s' to '%s'", src, slideDir)
	}

	j.log.Infof("Downloading the slide files of %s - this is slow", meta.URL)
	for _, a := range slideAssets {
		n, err := j.slideAssets(ctx, base, dataDir, cookie, a.prefix, a.ext, a.first)
		if err != nil {
			return err
		}
		j.log.Debugf("Got %d new %s files for '%s'", n, strings.ToUpper(a.ext), meta.Name)
		fetched += n
	}
	if fetched > 0 {
		j.Stats.Downloaded.Add(1)
	} else {
		j.log.Warnf("The slide '%s' is already downloaded!", slideDir)
		j.Stats.Skipped.Add(1)
	}
	return nil
}

// slideAssetWindow is how many numbered slide files are requested at once.
// A deck can have hundreds of them; one at a time takes minutes.
const slideAssetWindow = 8

// slideAssets fetches <prefix><n>.<ext> for n = first, first+1, ... until the
// CDN answers with a client error, skipping files already on disk. Files are
// requested in windows of slideAssetWindow; results are applied in order, so
// the outcome is the same as fetching them one by one.
func (j *courseJob) slideAssets(ctx context.Context, base, dataDir, cookie, prefix, ext string, first int) (int, error) {
	type result struct {
		dest    string
		body    []byte
		existed bool
		missing bool
		err     error
	}
	fetched := 0
	for start := first; ; start += slideAssetWindow {
		results := make([]result, slideAssetWindow)
		var wg sync.WaitGroup
		for k := range results {
			name := fmt.Sprintf("%s%d.%s", prefix, start+k, ext)
			r := &results[k]
			r.dest = filepath.Join(dataDir, name)
			if fileExists(r.dest) {
				r.existed = true
				continue
			}
			wg.Add(1)
			go func() {
				defer wg.Done()
				resp, err := j.c.do(ctx, request{url: base + "/data/" + name, cdn: true, cookie: cookie})
				var se *StatusError
				switch {
				case errors.As(err, &se) && se.Status < http.StatusInternalServerError:
					r.missing = true
				case err != nil:
					r.err = err
				default:
					r.body = resp.body
				}
			}()
		}
		wg.Wait()
		for _, r := range results {
			switch {
			case r.existed:
				continue
			case r.missing:
				return fetched, nil // no more files of this kind
			case r.err != nil:
				return fetched, r.err
			}
			if err := writeFileAtomic(r.dest, r.body); err != nil {
				return fetched, err
			}
			fetched++
		}
	}
}

func cookieHeader(cookies []*http.Cookie) string {
	parts := make([]string, 0, len(cookies))
	for _, c := range cookies {
		parts = append(parts, c.Name+"="+c.Value)
	}
	return strings.Join(parts, "; ")
}
