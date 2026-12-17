package ine

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/johnay0/ine-dl-go/internal/logx"
)

const (
	testUser = "user@example.com"
	testPass = "secret"
)

// fakeINE imitates the INE APIs that ine-dl uses.
type fakeINE struct {
	t   *testing.T
	srv *httptest.Server

	mu          sync.Mutex
	issued      map[string]bool // every token ever issued
	valid       map[string]bool // tokens currently accepted
	nextToken   int
	refreshFail bool   // the refresh endpoint rejects every token
	mediaQueue  []int  // statuses for the next video media calls before 200
	mediaAlways int    // if set, every video media call returns this status
	jwpStatus   int    // if set, every JW Player call returns this status
	jwpNoFiles  bool   // JW Player knows the video but has no mp4 for it
	mediaToken  string // when set, the media API only accepts this recaptcha_token
	hits        map[string]int
	quizPUTs    []map[string]any
	// When unauthorizedBarrier > 0, rejected requests wait until that many
	// have arrived, so concurrent clients see their 401s together.
	unauthorizedBarrier int
	unauthorizedSeen    int
	barrierOpen         chan struct{}

	courses []map[string]any
	files   map[string][]byte // served below /cdn/
}

func newFakeINE(t *testing.T) *fakeINE {
	f := &fakeINE{
		t:      t,
		issued: map[string]bool{},
		valid:  map[string]bool{},
		hits:   map[string]int{},
		files: map[string][]byte{
			"video-1080.mp4": bytes.Repeat([]byte("1080p-video "), 5000),
			"video-720.mp4":  []byte("720p video"),
			"subs-en.srt":    []byte("1\n00:00:00,000 --> 00:00:01,000\nHello\n"),
			"subs-en.vtt":    []byte("WEBVTT\n\n00:00:00.000 --> 00:00:01.000\nHello\n"),
			"course.pdf":     []byte("%PDF course guide"),
			"slides.pdf":     []byte("%PDF slides"),
		},
	}
	f.courses = []map[string]any{testCourse(), secondCourse()}

	mux := http.NewServeMux()
	mux.HandleFunc("POST /uaa/mobile/authenticate", f.authenticate)
	mux.HandleFunc("GET /uaa/auth/state/status", f.authed(func(w http.ResponseWriter, r *http.Request) {
		writeJSONResp(w, 200, map[string]any{"data": map[string]any{"email": testUser}})
	}))
	mux.HandleFunc("POST /uaa/auth/refresh-token", f.refresh)
	mux.HandleFunc("GET /api/v1/courses", f.authed(f.coursesPage))
	mux.HandleFunc("GET /api/v1/videos/{id}", f.videoDetails)
	mux.HandleFunc("GET /api/v1/videos/{id}/media", f.authed(f.videoMedia))
	mux.HandleFunc("GET /v2/media/{jwid}", f.jwPlaylist)
	mux.HandleFunc("POST /api/v1/quizzes/{id}/attempts", f.authed(f.quizStart))
	mux.HandleFunc("PUT /api/v1/quizzes/{id}/attempts/{attempt}", f.authed(f.quizFinish))
	mux.HandleFunc("GET /api/v1/exercises", f.authed(f.exercises))
	mux.HandleFunc("GET /api/v1/iframes/{id}/media", f.authed(f.iframe))
	mux.HandleFunc("GET /els/{id}/{file...}", f.els)
	mux.HandleFunc("GET /api/v1/labs/{id}", f.authed(f.lab))
	mux.HandleFunc("GET /api/v1/files/{id}/download", f.authed(f.fileMeta))
	mux.HandleFunc("GET /cdn/{name}", f.cdn)

	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.hits[r.Method+" "+r.URL.Path]++
		f.mu.Unlock()
		mux.ServeHTTP(w, r)
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeINE) endpoints() Endpoints {
	u := f.srv.URL
	return Endpoints{UAA: u, ContentAPI: u, Video: u, Quiz: u, Exercise: u, File: u, JWPlayer: u}
}

// client returns a Client for the fake server that retries quickly.
func (f *fakeINE) client(opts Options) *Client {
	opts.Endpoints = f.endpoints()
	if opts.Credentials == (Credentials{}) {
		opts.Credentials = Credentials{Username: testUser, Password: testPass}
	}
	if opts.Logger == nil {
		opts.Logger = logx.New(testWriter{f.t}, false)
	}
	opts.RetryDelay = time.Millisecond
	opts.CaptchaPoll = time.Millisecond
	opts.MaxRetries = 3
	return NewClient(opts)
}

func (f *fakeINE) hitCount(key string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.hits[key]
}

// expireTokens makes every issued token invalid (refreshable, though).
func (f *fakeINE) expireTokens() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.valid = map[string]bool{}
}

func (f *fakeINE) issueToken() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.nextToken++
	tok := "token-" + strconv.Itoa(f.nextToken)
	f.issued[tok] = true
	f.valid[tok] = true
	return tok
}

func tokenResponse(tok string) map[string]any {
	return map[string]any{"data": map[string]any{"tokens": map[string]any{"data": map[string]any{"Bearer": tok}}}}
}

func (f *fakeINE) authed(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Ine-Mobile") != mobileKey {
			writeJSONResp(w, 400, map[string]any{"detail": "missing mobile key"})
			return
		}
		tok, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		f.mu.Lock()
		ok := f.valid[tok]
		var wait chan struct{}
		if !ok && f.unauthorizedBarrier > 0 {
			f.unauthorizedSeen++
			if f.unauthorizedSeen == f.unauthorizedBarrier {
				close(f.barrierOpen)
			}
			wait = f.barrierOpen
		}
		f.mu.Unlock()
		if !ok {
			if wait != nil {
				select {
				case <-wait:
				case <-time.After(5 * time.Second):
					f.t.Error("barrier: not all requests arrived")
				}
			}
			writeJSONResp(w, 401, map[string]any{"detail": "Token expired"})
			return
		}
		h(w, r)
	}
}

func (f *fakeINE) authenticate(w http.ResponseWriter, r *http.Request) {
	var body map[string]string
	_ = json.NewDecoder(r.Body).Decode(&body)
	if body["username"] != testUser || body["password"] != testPass {
		writeJSONResp(w, 401, map[string]any{"error": map[string]any{"code": "username_or_password_invalid"}})
		return
	}
	writeJSONResp(w, 200, tokenResponse(f.issueToken()))
}

func (f *fakeINE) refresh(w http.ResponseWriter, r *http.Request) {
	tok, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	f.mu.Lock()
	ok := f.issued[tok] && !f.refreshFail
	f.mu.Unlock()
	if !ok {
		writeJSONResp(w, 401, map[string]any{"detail": "invalid token"})
		return
	}
	writeJSONResp(w, 200, tokenResponse(f.issueToken()))
}

func (f *fakeINE) coursesPage(w http.ResponseWriter, r *http.Request) {
	page, _ := strconv.Atoi(r.URL.Query().Get("page"))
	switch page {
	case 1:
		writeJSONResp(w, 200, map[string]any{"next": f.srv.URL + "/api/v1/courses?page=2", "results": f.courses[:1]})
	case 2:
		writeJSONResp(w, 200, map[string]any{"next": nil, "results": f.courses[1:]})
	default:
		writeJSONResp(w, 404, map[string]any{"detail": "Invalid page."})
	}
}

func (f *fakeINE) videoDetails(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	writeJSONResp(w, 200, map[string]any{"id": id, "name": "Video " + id + ": Intro/Setup", "jwplayer_id": "jw-" + id})
}

// jwPlaylist is JW Player's public CDN, which needs no token or mobile key.
func (f *fakeINE) jwPlaylist(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "" || r.Header.Get("X-Ine-Mobile") != "" {
		writeJSONResp(w, 400, map[string]any{"detail": "JW Player should not receive INE headers"})
		return
	}
	f.mu.Lock()
	status, noFiles := f.jwpStatus, f.jwpNoFiles
	f.mu.Unlock()
	if status != 0 {
		writeJSONResp(w, status, map[string]any{"error": "unavailable"})
		return
	}
	if noFiles {
		writeJSONResp(w, 200, map[string]any{"playlist": []any{map[string]any{"sources": []any{map[string]any{"file": "x.m3u8", "type": "application/vnd.apple.mpegurl"}}}}})
		return
	}
	u := f.srv.URL + "/cdn/"
	writeJSONResp(w, 200, map[string]any{"playlist": []any{map[string]any{
		"sources": []any{
			map[string]any{"file": u + "playlist.m3u8", "type": "application/vnd.apple.mpegurl"},
			map[string]any{"file": u + "video-720.mp4", "type": "video/mp4", "width": 1280, "height": 720, "filesize": 10},
			map[string]any{"file": u + "video-1080.mp4", "type": "video/mp4", "width": 1920, "height": 1080, "filesize": 60000},
			map[string]any{"file": u + "audio.m4a", "type": "audio/mp4", "filesize": 90000, "label": "AAC Audio"},
		},
		"tracks": []any{
			map[string]any{"file": u + "subs-es.srt", "kind": "captions", "label": "Español", "language": "es"},
			map[string]any{"file": u + "subs-en.vtt", "kind": "subtitles", "label": "English", "language": "en"},
		},
	}}})
}

func (f *fakeINE) videoMedia(w http.ResponseWriter, r *http.Request) {
	if r.URL.Query().Get("parent_type") != "course" || r.URL.Query().Get("parent_id") == "" {
		writeJSONResp(w, 400, map[string]any{"detail": "missing parent"})
		return
	}
	f.mu.Lock()
	if f.mediaToken != "" && r.URL.Query().Get("recaptcha_token") != f.mediaToken {
		f.mu.Unlock()
		writeJSONResp(w, 428, map[string]any{"detail": "Require User Interaction"})
		return
	}
	status := f.mediaAlways
	if status == 0 && len(f.mediaQueue) > 0 {
		status, f.mediaQueue = f.mediaQueue[0], f.mediaQueue[1:]
	}
	f.mu.Unlock()
	switch status {
	case 0, 200:
	case 403:
		writeJSONResp(w, 403, map[string]any{"detail": "You do not have permission to perform this action."})
		return
	case 428:
		writeJSONResp(w, 428, map[string]any{"detail": "Require User Interaction"})
		return
	default:
		writeJSONResp(w, status, map[string]any{"detail": "error"})
		return
	}
	u := f.srv.URL + "/cdn/"
	writeJSONResp(w, 200, map[string]any{"playlist": []any{map[string]any{
		"sources": []any{
			map[string]any{"file": u + "playlist.m3u8", "type": "application/vnd.apple.mpegurl"},
			map[string]any{"file": u + "video-720.mp4", "type": "video/mp4", "width": 1280, "height": 720, "filesize": 10},
			map[string]any{"file": u + "video-1080.mp4", "type": "video/mp4", "width": 1920, "height": 1080, "filesize": 60000},
			map[string]any{"file": u + "audio.m4a", "type": "audio/mp4", "filesize": 90000, "label": "AAC Audio"},
		},
		"tracks": []any{
			map[string]any{"file": u + "thumbs.vtt", "kind": "thumbnails"},
			map[string]any{"file": u + "subs-es.srt", "kind": "captions", "label": "Español", "language": "es"},
			map[string]any{"file": u + "subs-en.srt", "kind": "captions", "label": "English", "language": "en"},
		},
	}}})
}

var quizQuestions = []any{
	map[string]any{"question_id": 1, "_content": "What is 2+2?", "answers": []any{
		map[string]any{"answer_id": 11, "_content": "3", "is_selected_by_user": false},
		map[string]any{"answer_id": 12, "_content": "4", "is_selected_by_user": false},
	}},
	map[string]any{"question_id": 2, "_content": "Pick a colour", "answers": []any{
		map[string]any{"answer_id": 21, "_content": "red", "is_selected_by_user": false},
	}},
}

func (f *fakeINE) quizStart(w http.ResponseWriter, r *http.Request) {
	writeJSONResp(w, 201, map[string]any{
		"id":        9938674123,
		"status":    "pending",
		"questions": map[string]any{"version": 1, "questions": quizQuestions},
		"source": map[string]any{
			"id":       r.PathValue("id"),
			"name":     "Quiz name",
			"metadata": map[string]any{"video_reference": "http://videos.example/secure/VOD-1/Converted_Quiz_Video.mp4"},
		},
	})
}

func (f *fakeINE) quizFinish(w http.ResponseWriter, r *http.Request) {
	var body map[string]any
	dec := json.NewDecoder(r.Body)
	dec.UseNumber()
	if err := dec.Decode(&body); err != nil || r.PathValue("attempt") != "9938674123" {
		writeJSONResp(w, 400, map[string]any{"detail": "bad attempt"})
		return
	}
	f.mu.Lock()
	f.quizPUTs = append(f.quizPUTs, body)
	f.mu.Unlock()
	if body["status"] != "finished" {
		writeJSONResp(w, 400, map[string]any{"detail": "status must be finished"})
		return
	}
	if _, ok := body["questions"].([]any); !ok {
		writeJSONResp(w, 400, map[string]any{"detail": "questions must be a list"})
		return
	}
	writeJSONResp(w, 200, map[string]any{"questions": map[string]any{"questions": []any{
		map[string]any{"_content": "What is 2+2?", "answers": []any{
			map[string]any{"_content": "3", "is_correct": false},
			map[string]any{"_content": "4", "is_correct": true},
		}},
		map[string]any{"_content": "Pick a colour", "answers": []any{
			map[string]any{"_content": "red", "is_correct": nil},
		}},
	}}})
}

func (f *fakeINE) exercises(w http.ResponseWriter, r *http.Request) {
	if r.URL.Query().Get("page_size") != "none" {
		writeJSONResp(w, 400, nil)
		return
	}
	id := r.URL.Query().Get("ids")
	writeJSONResp(w, 200, []any{map[string]any{"id": id, "slug": "get-all-the-movies", "language": "python", "description_html": "<h1>Get All the Movies</h1>"}})
}

func (f *fakeINE) iframe(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	http.SetCookie(w, &http.Cookie{Name: "CloudFront-Policy", Value: "policy-" + id, Domain: "content-api.rmotr.com"})
	http.SetCookie(w, &http.Cookie{Name: "CloudFront-Signature", Value: "sig"})
	writeJSONResp(w, 200, map[string]any{
		"name":  "Study Guide",
		"files": []string{"file-slides"},
		"url":   f.srv.URL + "/els/" + id + "/index.html",
	})
}

// els serves the slide player; it requires the cookies set by iframe.
var elsFiles = map[string]string{
	"index.html":             `<html><script src="data/browsersupport.js?14C2"></script><script src="data/player.js?14C2"></script><script src="https://evil.example/x.js"></script><script src="../../escape.js"></script></html>`,
	"data/browsersupport.js": "support()",
	"data/player.js":         "player()",
	"data/slide1.css":        "a{}",
	"data/slide2.css":        "b{}",
	"data/slide1.js":         "s1()",
	"data/img0.png":          "\x89PNG0",
	"data/img1.png":          "\x89PNG1",
	"data/fnt0.woff":         "wOFF0",
}

func (f *fakeINE) els(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	c, err := r.Cookie("CloudFront-Policy")
	if err != nil || c.Value != "policy-"+id || r.Header.Get("Authorization") != "" {
		http.Error(w, "<Error>AccessDenied</Error>", 403)
		return
	}
	body, ok := elsFiles[r.PathValue("file")]
	if !ok {
		http.Error(w, "<Error>AccessDenied</Error>", 403)
		return
	}
	io.WriteString(w, body)
}

func (f *fakeINE) lab(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if id == "lab-missing" {
		writeJSONResp(w, 404, map[string]any{"detail": "Not found."})
		return
	}
	writeJSONResp(w, 200, map[string]any{
		"id": id, "name": "My Lab", "description_html": "<h1>Scenario</h1>",
		"tasks_html": "<h1>Task 1</h1>", "solutions_html": "",
	})
}

func (f *fakeINE) fileMeta(w http.ResponseWriter, r *http.Request) {
	name := map[string]string{"file-course": "course.pdf", "file-slides": "slides.pdf"}[r.PathValue("id")]
	if name == "" {
		writeJSONResp(w, 404, map[string]any{"detail": "Not found."})
		return
	}
	writeJSONResp(w, 200, map[string]any{"filename": "Guide " + name, "download_url": f.srv.URL + "/cdn/" + name + "?X-Amz-Signature=abc"})
}

func (f *fakeINE) cdn(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "" {
		http.Error(w, "signed URLs must not carry a token", 400)
		return
	}
	data, ok := f.files[r.PathValue("name")]
	if !ok {
		http.NotFound(w, r)
		return
	}
	http.ServeContent(w, r, r.PathValue("name"), time.Time{}, bytes.NewReader(data))
}

func writeJSONResp(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func testCourse() map[string]any {
	return map[string]any{
		"id": "course-1", "name": "Test Course: Basics", "slug": "test-course",
		"files_uuids":    []string{"file-course"},
		"learning_areas": []any{map[string]any{"id": "cat-1", "name": "Cyber Security"}},
		"content": []any{map[string]any{"name": "Course", "content": []any{
			map[string]any{"name": "Topics", "content": []any{
				map[string]any{"uuid": "vid-1", "content_type": "video"},
				map[string]any{"uuid": "quiz-1", "content_type": "quiz"},
				map[string]any{"uuid": "ex-1", "content_type": "exercise"},
				map[string]any{"uuid": "slide-1", "content_type": "iframe"},
				map[string]any{"uuid": "lab-1", "content_type": "lab"},
				map[string]any{"uuid": "x-1", "content_type": "podcast"},
			}},
		}}},
	}
}

func secondCourse() map[string]any {
	return map[string]any{
		"id": "course-2", "name": "Videos Only", "slug": "videos-only",
		"files_uuids": []string{},
		"learning_areas": []any{
			map[string]any{"id": "cat-2", "name": "Networking"},
			map[string]any{"id": "cat-1", "name": "Cyber Security"},
		},
		"content": []any{map[string]any{"name": "Part", "content": []any{
			map[string]any{"name": "Videos", "content": []any{
				map[string]any{"uuid": "vid-2", "content_type": "video"},
				map[string]any{"uuid": "vid-3", "content_type": "video"},
				map[string]any{"uuid": "ex-2", "content_type": "exercise"},
			}},
		}}},
	}
}

// fetchTestCourses loads the fake catalogue into a temp file.
func fetchTestCourses(t *testing.T, c *Client) []Course {
	t.Helper()
	courses, err := c.FetchCourses(context.Background(), t.TempDir()+"/courses.json", false)
	if err != nil {
		t.Fatalf("FetchCourses: %v", err)
	}
	return courses
}

// testWriter sends log output to t.Log.
type testWriter struct{ t *testing.T }

func (w testWriter) Write(p []byte) (int, error) {
	w.t.Helper()
	w.t.Log(strings.TrimRight(string(p), "\n"))
	return len(p), nil
}

func mustLogin(t *testing.T, c *Client) {
	t.Helper()
	if err := c.Login(context.Background()); err != nil {
		t.Fatalf("Login: %v", err)
	}
}

func dump(v any) string {
	b, _ := json.MarshalIndent(v, "", "  ")
	return fmt.Sprint(string(b))
}
