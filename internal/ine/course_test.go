package ine

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

func readFile(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("reading %s: %v", p, err)
	}
	return string(b)
}

// listFiles returns every file below root, relative to it, sorted.
func listFiles(t *testing.T, root string) []string {
	t.Helper()
	var out []string
	err := filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			rel, _ := filepath.Rel(root, p)
			out = append(out, filepath.ToSlash(rel))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(out)
	return out
}

func TestDownloadCourseEndToEnd(t *testing.T) {
	f := newFakeINE(t)
	c := f.client(Options{})
	mustLogin(t, c)
	courses := fetchTestCourses(t, c)
	out := t.TempDir()
	d := NewDownloader(c, out)

	if err := d.DownloadCourse(context.Background(), courses[0]); err != nil {
		t.Fatal(err)
	}

	root := filepath.Join(out, "Test Course: Basics")
	topics := "01 - Course/01 - Topics/"
	want := []string{
		topics + "01 - Video vid-1: Intro_Setup.mp4",
		topics + "01 - Video vid-1: Intro_Setup.vtt",
		topics + "02 - Converted_Quiz_Video_quiz_notsolved.txt",
		topics + "02 - Converted_Quiz_Video_quiz_solved.txt",
		topics + "03 - get-all-the-movies_exercise_python.html",
		topics + "04 - Study Guide_slides/Guide slides.pdf",
		topics + "04 - Study Guide_slides/data/browsersupport.js",
		topics + "04 - Study Guide_slides/data/fnt0.woff",
		topics + "04 - Study Guide_slides/data/img0.png",
		topics + "04 - Study Guide_slides/data/img1.png",
		topics + "04 - Study Guide_slides/data/player.js",
		topics + "04 - Study Guide_slides/data/slide1.css",
		topics + "04 - Study Guide_slides/data/slide1.js",
		topics + "04 - Study Guide_slides/data/slide2.css",
		topics + "04 - Study Guide_slides/index.html",
		topics + "05 - My Lab.html",
		topics + "05 - My Lab.json",
		"Guide course.pdf",
		"resume_file.txt",
		"test-course.json",
	}
	if got := listFiles(t, root); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("files:\n%s\n\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}

	if got := readFile(t, filepath.Join(root, topics+"01 - Video vid-1: Intro_Setup.mp4")); got != string(f.files["video-1080.mp4"]) {
		t.Errorf("video has %d bytes, want the 1080p file (%d bytes)", len(got), len(f.files["video-1080.mp4"]))
	}
	if got := readFile(t, filepath.Join(root, topics+"01 - Video vid-1: Intro_Setup.vtt")); got != string(f.files["subs-en.vtt"]) {
		t.Errorf("subtitles = %q, want the English track", got)
	}
	wantSolved := "[&] What is 2+2?\n- 3\n- 4 -- Correct\n\n[&] Pick a colour\n- red\n\n"
	if got := readFile(t, filepath.Join(root, topics+"02 - Converted_Quiz_Video_quiz_solved.txt")); got != wantSolved {
		t.Errorf("solved quiz = %q, want %q", got, wantSolved)
	}
	if got := readFile(t, filepath.Join(root, topics+"02 - Converted_Quiz_Video_quiz_notsolved.txt")); got != strings.ReplaceAll(wantSolved, " -- Correct", "") {
		t.Errorf("unsolved quiz = %q", got)
	}
	if got := readFile(t, filepath.Join(root, topics+"05 - My Lab.html")); got != "<h1>Scenario</h1>\n<h1>Task 1</h1>" {
		t.Errorf("lab html = %q", got)
	}
	if got := readFile(t, filepath.Join(root, topics+"04 - Study Guide_slides/data/img1.png")); got != "\x89PNG1" {
		t.Errorf("img1.png = %q", got)
	}
	if got := readFile(t, filepath.Join(root, "resume_file.txt")); got != "vid-1\nquiz-1\n" {
		t.Errorf("resume_file.txt = %q", got)
	}
	if !strings.Contains(readFile(t, filepath.Join(root, "test-course.json")), `    "slug": "test-course"`) {
		t.Error("course JSON is not indented with 4 spaces or lacks the slug")
	}

	// The quiz attempt must be sent back finished with the questions as a list.
	if len(f.quizPUTs) != 1 || f.quizPUTs[0]["id"].(interface{ String() string }).String() != "9938674123" {
		t.Errorf("quiz PUT bodies = %s", dump(f.quizPUTs))
	}

	s := &d.Stats
	if s.Downloaded.Load() != 7 || s.Failed.Load() != 0 || s.Skipped.Load() != 0 {
		t.Errorf("stats: downloaded %d, failed %d, skipped %d; want 7, 0, 0", s.Downloaded.Load(), s.Failed.Load(), s.Skipped.Load())
	}

	// The videos came from JW Player, so INE's captcha-gated media API was
	// never called.
	if n := f.hitCount("GET /api/v1/videos/vid-1/media"); n != 0 {
		t.Errorf("INE media API called %d times, want 0", n)
	}

	// A second run skips everything and makes no video or quiz calls.
	d2 := NewDownloader(c, out)
	if err := d2.DownloadCourse(context.Background(), courses[0]); err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]int{
		"GET /api/v1/videos/vid-1":             1,
		"GET /v2/media/jw-vid-1":               1,
		"POST /api/v1/quizzes/quiz-1/attempts": 1,
	} {
		if n := f.hitCount(key); n != want {
			t.Errorf("%s called %d times in total, want %d", key, n, want)
		}
	}
	if d2.Stats.Downloaded.Load() != 0 || d2.Stats.Skipped.Load() != 7 {
		t.Errorf("second run: downloaded %d, skipped %d; want 0, 7", d2.Stats.Downloaded.Load(), d2.Stats.Skipped.Load())
	}
}

func TestExistingVideoIsNotRequested(t *testing.T) {
	f := newFakeINE(t)
	c := f.client(Options{})
	mustLogin(t, c)
	courses := fetchTestCourses(t, c)
	out := t.TempDir()
	dir := filepath.Join(out, "Videos Only", "01 - Part", "01 - Videos")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "01 - Video vid-2: Intro_Setup.mp4"), []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	d := NewDownloader(c, out)
	if err := d.DownloadCourse(context.Background(), courses[1]); err != nil {
		t.Fatal(err)
	}
	if n := f.hitCount("GET /v2/media/jw-vid-2"); n != 0 {
		t.Errorf("playlist of an existing video requested %d times", n)
	}
	if n := f.hitCount("GET /v2/media/jw-vid-3"); n != 1 {
		t.Errorf("playlist of a new video requested %d times, want 1", n)
	}
	if got := readFile(t, filepath.Join(out, "Videos Only", "resume_file.txt")); got != "vid-2\nvid-3\n" {
		t.Errorf("resume_file.txt = %q", got)
	}
}

func TestCaptchaGivesUpAfterWait(t *testing.T) {
	f := newFakeINE(t)
	f.mediaAlways = 428
	c := f.client(Options{VideoSource: VideoSourceINE, CaptchaWait: 20 * time.Millisecond})
	mustLogin(t, c)
	courses := fetchTestCourses(t, c)
	d := NewDownloader(c, t.TempDir())
	if err := d.DownloadCourses(context.Background(), courses, 2); err != nil {
		t.Fatal(err)
	}
	if n := f.hitCount("GET /api/v1/videos/vid-1/media") + f.hitCount("GET /api/v1/videos/vid-2/media") + f.hitCount("GET /api/v1/videos/vid-3/media"); n < 2 {
		t.Errorf("video media requested %d times; want retries while waiting", n)
	}
	if d.Stats.Blocked.Load() != 3 {
		t.Errorf("blocked videos = %d, want 3", d.Stats.Blocked.Load())
	}
	// Course 1 has 6 other items (with the slide attachment), course 2 has 1.
	if d.Stats.Failed.Load() != 0 || d.Stats.Downloaded.Load() != 7 {
		t.Errorf("other items: downloaded %d, failed %d; want 7, 0", d.Stats.Downloaded.Load(), d.Stats.Failed.Load())
	}
	if d.VideoBlockReason() != ErrCaptcha {
		t.Errorf("VideoBlockReason = %v", d.VideoBlockReason())
	}
}

func TestCaptchaRetriesUntilSolved(t *testing.T) {
	f := newFakeINE(t)
	f.mediaQueue = []int{428, 428}
	c := f.client(Options{VideoSource: VideoSourceINE})
	mustLogin(t, c)
	courses := fetchTestCourses(t, c)
	d := NewDownloader(c, t.TempDir())
	if err := d.DownloadCourse(context.Background(), courses[1]); err != nil {
		t.Fatal(err)
	}
	if d.Stats.Downloaded.Load() != 3 || d.Stats.Blocked.Load() != 0 {
		t.Errorf("downloaded %d, blocked %d; want 3, 0", d.Stats.Downloaded.Load(), d.Stats.Blocked.Load())
	}
	if n := f.hitCount("GET /api/v1/videos/vid-2/media"); n < 2 {
		t.Errorf("media requested %d times; want a retry after the captcha", n)
	}
}

func TestCaptchaWaitRestartsForEachCaptcha(t *testing.T) {
	// Two captchas in one run: each gets its own wait budget.
	f := newFakeINE(t)
	f.mediaQueue = []int{428, 200, 428, 200}
	c := f.client(Options{VideoSource: VideoSourceINE, CaptchaWait: 100 * time.Millisecond})
	mustLogin(t, c)
	courses := fetchTestCourses(t, c)
	d := NewDownloader(c, t.TempDir())
	if err := d.DownloadCourse(context.Background(), courses[1]); err != nil {
		t.Fatal(err)
	}
	if d.Stats.Downloaded.Load() != 3 || d.Stats.Blocked.Load() != 0 {
		t.Errorf("downloaded %d, blocked %d; want 3, 0", d.Stats.Downloaded.Load(), d.Stats.Blocked.Load())
	}
}

func TestRecaptchaTokenIsSent(t *testing.T) {
	f := newFakeINE(t)
	f.mediaToken = "tok123" // without this token the media API answers 428
	c := f.client(Options{VideoSource: VideoSourceINE, RecaptchaToken: "wrong, tok123"})
	mustLogin(t, c)
	courses := fetchTestCourses(t, c)
	d := NewDownloader(c, t.TempDir())
	if err := d.DownloadCourse(context.Background(), courses[1]); err != nil {
		t.Fatal(err)
	}
	if d.Stats.Downloaded.Load() != 3 || d.Stats.Blocked.Load() != 0 {
		t.Errorf("downloaded %d, blocked %d; want 3, 0", d.Stats.Downloaded.Load(), d.Stats.Blocked.Load())
	}
}

func TestDailyLimitStopsVideos(t *testing.T) {
	f := newFakeINE(t)
	f.mediaAlways = 429
	c := f.client(Options{VideoSource: VideoSourceINE})
	mustLogin(t, c)
	courses := fetchTestCourses(t, c)
	d := NewDownloader(c, t.TempDir())
	if err := d.DownloadCourse(context.Background(), courses[1]); err != nil {
		t.Fatal(err)
	}
	if n := f.hitCount("GET /api/v1/videos/vid-2/media") + f.hitCount("GET /api/v1/videos/vid-3/media"); n != 1 {
		t.Errorf("video media requested %d times, want 1 (no retries after 429)", n)
	}
	if d.Stats.Blocked.Load() != 2 || d.VideoBlockReason() != ErrDailyLimit {
		t.Errorf("blocked %d (%v), want 2 (daily limit)", d.Stats.Blocked.Load(), d.VideoBlockReason())
	}
}

func TestNoAccessIsReportedNotRetried(t *testing.T) {
	f := newFakeINE(t)
	f.mediaAlways = 403
	c := f.client(Options{VideoSource: VideoSourceINE})
	mustLogin(t, c)
	courses := fetchTestCourses(t, c)
	d := NewDownloader(c, t.TempDir())
	if err := d.DownloadCourse(context.Background(), courses[1]); err != nil {
		t.Fatal(err)
	}
	if n := f.hitCount("GET /api/v1/videos/vid-2/media"); n != 1 {
		t.Errorf("media requested %d times, want 1", n)
	}
	if d.Stats.NoAccess.Load() != 2 || d.Stats.Failed.Load() != 0 {
		t.Errorf("no access %d, failed %d; want 2, 0", d.Stats.NoAccess.Load(), d.Stats.Failed.Load())
	}
}

func TestMissingLabIsAFailure(t *testing.T) {
	f := newFakeINE(t)
	c := f.client(Options{})
	mustLogin(t, c)
	course := Course{ID: "c", Name: "Labs", Slug: "labs", Content: []Section{{Name: "S", Content: []Chapter{{Name: "C", Content: []Item{
		{UUID: "lab-missing", ContentType: "lab"},
		{UUID: "lab-1", ContentType: "lab"},
	}}}}}}
	d := NewDownloader(c, t.TempDir())
	if err := d.DownloadCourse(context.Background(), course); err != nil {
		t.Fatal(err)
	}
	if d.Stats.Failed.Load() != 1 || d.Stats.Downloaded.Load() != 1 {
		t.Errorf("failed %d, downloaded %d; want 1, 1", d.Stats.Failed.Load(), d.Stats.Downloaded.Load())
	}
}

func TestCancelledDownloadStops(t *testing.T) {
	f := newFakeINE(t)
	c := f.client(Options{})
	mustLogin(t, c)
	courses := fetchTestCourses(t, c)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	d := NewDownloader(c, t.TempDir())
	if err := d.DownloadCourses(ctx, courses, 2); err != context.Canceled {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if d.Stats.Downloaded.Load() != 0 || d.Stats.Failed.Load() != 0 {
		t.Errorf("downloaded %d, failed %d after cancel", d.Stats.Downloaded.Load(), d.Stats.Failed.Load())
	}
}

func TestSlideAssetsAcrossWindows(t *testing.T) {
	// slide1..slide19 exist, slide20 doesn't, slide21 does (it must be ignored,
	// as a one-by-one download would never reach it).
	var hits sync.Map
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimPrefix(r.URL.Path, "/data/")
		hits.Store(name, true)
		var n int
		if _, err := fmt.Sscanf(name, "slide%d.css", &n); err != nil || r.Header.Get("Cookie") != "k=v" || n == 20 || n > 21 {
			http.Error(w, "denied", http.StatusForbidden)
			return
		}
		fmt.Fprintf(w, "css %d", n)
	}))
	defer srv.Close()

	dataDir := t.TempDir()
	os.WriteFile(filepath.Join(dataDir, "slide3.css"), []byte("kept"), 0o644)
	os.WriteFile(filepath.Join(dataDir, "slide9.css"), []byte("kept"), 0o644)
	j := &courseJob{Downloader: NewDownloader(testClient(), t.TempDir())}
	n, err := j.slideAssets(context.Background(), srv.URL, dataDir, "k=v", "slide", "css", 1)
	if err != nil || n != 17 {
		t.Fatalf("slideAssets = %d, %v; want 17 new files", n, err)
	}
	for i := 1; i <= 21; i++ {
		got, err := os.ReadFile(filepath.Join(dataDir, fmt.Sprintf("slide%d.css", i)))
		switch {
		case i == 3 || i == 9:
			if string(got) != "kept" {
				t.Errorf("slide%d.css overwritten: %q", i, got)
			}
		case i <= 19:
			if string(got) != fmt.Sprintf("css %d", i) {
				t.Errorf("slide%d.css = %q, %v", i, got, err)
			}
		default:
			if err == nil {
				t.Errorf("slide%d.css written past the first missing file", i)
			}
		}
	}
	if _, ok := hits.Load("slide3.css"); ok {
		t.Error("an existing file was requested again")
	}
}

func TestFallsBackToINEMedia(t *testing.T) {
	for name, setup := range map[string]func(*fakeINE){
		"JW Player errors":     func(f *fakeINE) { f.jwpStatus = 404 },
		"JW Player has no mp4": func(f *fakeINE) { f.jwpNoFiles = true },
	} {
		t.Run(name, func(t *testing.T) {
			f := newFakeINE(t)
			setup(f)
			c := f.client(Options{})
			mustLogin(t, c)
			courses := fetchTestCourses(t, c)
			d := NewDownloader(c, t.TempDir())
			if err := d.DownloadCourse(context.Background(), courses[1]); err != nil {
				t.Fatal(err)
			}
			if n := f.hitCount("GET /api/v1/videos/vid-2/media"); n != 1 {
				t.Errorf("INE media API called %d times, want 1", n)
			}
			if d.Stats.Downloaded.Load() != 3 || d.Stats.Failed.Load() != 0 {
				t.Errorf("downloaded %d, failed %d; want 3, 0", d.Stats.Downloaded.Load(), d.Stats.Failed.Load())
			}
		})
	}
}

func TestVideoSourceJWPlayerNeverCallsINE(t *testing.T) {
	f := newFakeINE(t)
	c := f.client(Options{VideoSource: VideoSourceJWPlayer})
	mustLogin(t, c)
	courses := fetchTestCourses(t, c)
	d := NewDownloader(c, t.TempDir())
	if err := d.DownloadCourse(context.Background(), courses[1]); err != nil {
		t.Fatal(err)
	}
	if n := f.hitCount("GET /api/v1/videos/vid-2/media") + f.hitCount("GET /api/v1/videos/vid-3/media"); n != 0 {
		t.Errorf("INE media API called %d times, want 0", n)
	}
	if d.Stats.Downloaded.Load() != 3 {
		t.Errorf("downloaded %d, want 3", d.Stats.Downloaded.Load())
	}
}

func TestVideoSourceJWPlayerReportsMissingPlaylists(t *testing.T) {
	f := newFakeINE(t)
	f.jwpStatus = 503
	c := f.client(Options{VideoSource: VideoSourceJWPlayer})
	mustLogin(t, c)
	courses := fetchTestCourses(t, c)
	d := NewDownloader(c, t.TempDir())
	if err := d.DownloadCourse(context.Background(), courses[1]); err != nil {
		t.Fatal(err)
	}
	if n := f.hitCount("GET /api/v1/videos/vid-2/media"); n != 0 {
		t.Errorf("INE media API called %d times, want 0", n)
	}
	// Course 2 has two videos, which fail, and one exercise, which downloads.
	if d.Stats.Failed.Load() != 2 || d.Stats.Downloaded.Load() != 1 {
		t.Errorf("failed %d, downloaded %d; want 2, 1", d.Stats.Failed.Load(), d.Stats.Downloaded.Load())
	}
}

func TestParseVideoSource(t *testing.T) {
	for in, want := range map[string]VideoSource{
		"": VideoSourceAuto, "auto": VideoSourceAuto, "JWP": VideoSourceJWPlayer,
		"jwplayer": VideoSourceJWPlayer, "ine": VideoSourceINE, " Ine ": VideoSourceINE,
	} {
		if got, err := ParseVideoSource(in); err != nil || got != want {
			t.Errorf("ParseVideoSource(%q) = %v, %v; want %v", in, got, err, want)
		}
	}
	if _, err := ParseVideoSource("youtube"); err == nil {
		t.Error("ParseVideoSource(\"youtube\") succeeded")
	}
}
