package ine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"

	"github.com/johnay0/ine-dl-go/internal/logx"
)

// Stats counts what happened to course items during a run.
type Stats struct {
	Downloaded atomic.Int64 // items saved in this run
	Skipped    atomic.Int64 // items already on disk
	NoAccess   atomic.Int64 // items the subscription doesn't include
	Blocked    atomic.Int64 // videos skipped because of a captcha or the daily limit
	Failed     atomic.Int64 // items that failed for another reason
}

// Downloader saves courses below a directory.
type Downloader struct {
	c      *Client
	log    *logx.Logger
	outDir string
	Stats  Stats
}

// NewDownloader returns a Downloader that saves courses below outDir.
func NewDownloader(c *Client, outDir string) *Downloader {
	return &Downloader{c: c, log: c.log, outDir: outDir}
}

// VideoBlockReason returns why videos were skipped during the run, or nil.
func (d *Downloader) VideoBlockReason() error { return d.c.videoBlocked() }

// DownloadCourses downloads courses with up to workers courses in parallel.
func (d *Downloader) DownloadCourses(ctx context.Context, courses []Course, workers int) error {
	workers = max(1, min(workers, len(courses)))
	jobs := make(chan Course)
	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for course := range jobs {
				if err := d.DownloadCourse(ctx, course); err != nil && ctx.Err() == nil {
					d.log.Errorf("Downloading '%s' failed: %v", course.Name, err)
				}
			}
		}()
	}
feed:
	for _, course := range courses {
		select {
		case jobs <- course:
		case <-ctx.Done():
			break feed
		}
	}
	close(jobs)
	wg.Wait()
	return ctx.Err()
}

// courseJob holds the state of one course download.
type courseJob struct {
	*Downloader
	course Course
	root   string
	resume *resumeLog
}

// DownloadCourse saves every item of course into
// <outDir>/<course>/<NN - section>/<NN - chapter>/, then the course files and
// the course's JSON. Items that fail are logged and counted; only
// cancellation and file system errors stop the course.
func (d *Downloader) DownloadCourse(ctx context.Context, course Course) error {
	root := filepath.Join(d.outDir, sanitize(course.Name))
	if err := os.MkdirAll(root, 0o755); err != nil {
		return err
	}
	resume, err := openResumeLog(filepath.Join(root, "resume_file.txt"))
	if err != nil {
		return err
	}
	j := &courseJob{Downloader: d, course: course, root: root, resume: resume}
	d.log.Infof("Downloading course '%s' (%s)", course.Name, course.ID)

	for si, section := range course.Content {
		sectionDir := fmt.Sprintf("%02d - %s", si+1, sanitize(section.Name))
		for ci, chapter := range section.Content {
			dir := filepath.Join(root, sectionDir, fmt.Sprintf("%02d - %s", ci+1, sanitize(chapter.Name)))
			if _, err := os.Stat(dir); err != nil {
				d.log.Successf("Creating directories: '%s'", dir)
				if err := os.MkdirAll(dir, 0o755); err != nil {
					return err
				}
			}
			for ii, item := range chapter.Content {
				if err := j.item(ctx, item, dir, fmt.Sprintf("%02d", ii+1)); err != nil {
					return err
				}
			}
		}
	}

	for _, id := range course.FilesUUIDs {
		d.log.Infof("Starting download of course file: %s", id)
		if err := j.report(ctx, "course file", id, j.attachment(ctx, id, root)); err != nil {
			return err
		}
	}

	// Keep the course JSON next to the content for reference.
	slug := course.Slug
	if slug == "" {
		slug = course.ID
	}
	raw := course.Raw
	if len(raw) == 0 {
		if raw, err = json.Marshal(course); err != nil {
			return err
		}
	}
	if err := writeJSON(filepath.Join(root, sanitize(slug)+".json"), raw); err != nil {
		return err
	}
	d.log.Successf("Completed downloading of %s", course.Name)
	return nil
}

// item downloads one course item; it returns an error only on cancellation.
func (j *courseJob) item(ctx context.Context, it Item, dir, index string) error {
	var err error
	switch it.ContentType {
	case "video":
		err = j.video(ctx, it.UUID, dir, index)
	case "quiz":
		err = j.quiz(ctx, it.UUID, dir, index)
	case "exercise":
		err = j.exercise(ctx, it.UUID, dir, index)
	case "iframe":
		err = j.slides(ctx, it.UUID, dir, index)
	case "lab":
		err = j.lab(ctx, it.UUID, dir, index)
	default:
		j.log.Warnf("Skipping '%s': unsupported content type '%s'", it.UUID, it.ContentType)
		return nil
	}
	return j.report(ctx, it.ContentType, it.UUID, err)
}

// report logs and counts the outcome of an item, returning only cancellation.
func (j *courseJob) report(ctx context.Context, kind, id string, err error) error {
	switch {
	case err == nil:
		return nil
	case ctx.Err() != nil:
		return ctx.Err()
	case errors.Is(err, ErrNoAccess):
		j.Stats.NoAccess.Add(1)
		j.log.Errorf("You do not have access to the %s '%s' of '%s', try and confirm that within the web application", kind, id, j.course.Name)
	default:
		j.Stats.Failed.Add(1)
		j.log.Errorf("There was an issue fetching the %s '%s' from '%s': %v", kind, id, j.course.Name, err)
	}
	return nil
}

// attachment downloads a file of the INE file service into dir.
func (j *courseJob) attachment(ctx context.Context, id, dir string) error {
	resp, err := j.c.do(ctx, request{url: j.c.ep.File + "/api/v1/files/" + url.PathEscape(id) + "/download", auth: true})
	if err != nil {
		return err
	}
	var f struct {
		Filename    string `json:"filename"`
		DownloadURL string `json:"download_url"`
	}
	if err := json.Unmarshal(resp.body, &f); err != nil {
		return fmt.Errorf("parsing file metadata: %w", err)
	}
	name := f.Filename
	if name == "" {
		name = id
	}
	dest := filepath.Join(dir, sanitize(name))
	if fileExists(dest) {
		j.log.Warnf("%s already exists!", dest)
		j.Stats.Skipped.Add(1)
		return nil
	}
	if err := j.c.downloadFile(ctx, f.DownloadURL, dest); err != nil {
		return err
	}
	j.Stats.Downloaded.Add(1)
	return nil
}

// courseQuery is the query string that ties an API call to the course.
func (j *courseJob) courseQuery() string {
	return "?parent_type=course&parent_id=" + url.QueryEscape(j.course.ID)
}

// writeJSON saves raw JSON indented with four spaces, like the Python version.
func writeJSON(p string, raw []byte) error {
	var buf bytes.Buffer
	if err := json.Indent(&buf, raw, "", "    "); err != nil {
		return err
	}
	buf.WriteByte('\n')
	return writeFileAtomic(p, buf.Bytes())
}
