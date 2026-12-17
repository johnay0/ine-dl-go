package ine

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestLoginWithCredentialsSavesToken(t *testing.T) {
	f := newFakeINE(t)
	var saved []string
	c := f.client(Options{SaveToken: func(tok string) error { saved = append(saved, tok); return nil }})
	mustLogin(t, c)
	if len(saved) != 1 || saved[0] != "token-1" {
		t.Fatalf("saved tokens = %v, want [token-1]", saved)
	}
}

func TestLoginReusesValidToken(t *testing.T) {
	f := newFakeINE(t)
	tok := f.issueToken()
	c := f.client(Options{Token: tok})
	mustLogin(t, c)
	if n := f.hitCount("POST /uaa/mobile/authenticate"); n != 0 {
		t.Fatalf("authenticate called %d times, want 0", n)
	}
	if _, got := c.currentToken(); got != tok {
		t.Fatalf("token = %q, want %q", got, tok)
	}
}

func TestLoginReplacesExpiredToken(t *testing.T) {
	f := newFakeINE(t)
	c := f.client(Options{Token: "stale"})
	mustLogin(t, c)
	if n := f.hitCount("POST /uaa/mobile/authenticate"); n != 1 {
		t.Fatalf("authenticate called %d times, want 1", n)
	}
}

func TestLoginInvalidCredentials(t *testing.T) {
	f := newFakeINE(t)
	c := f.client(Options{Credentials: Credentials{Username: testUser, Password: "wrong"}})
	if err := c.Login(context.Background()); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("Login error = %v, want ErrInvalidCredentials", err)
	}
}

func TestExpiredTokenIsRefreshed(t *testing.T) {
	f := newFakeINE(t)
	var mu sync.Mutex
	var saved []string
	c := f.client(Options{SaveToken: func(tok string) error {
		mu.Lock()
		defer mu.Unlock()
		saved = append(saved, tok)
		return nil
	}})
	mustLogin(t, c)
	f.expireTokens()
	f.mu.Lock()
	f.unauthorizedBarrier = 5
	f.barrierOpen = make(chan struct{})
	f.mu.Unlock()

	// Five concurrent calls get their 401 together; one refresh serves them all.
	var wg sync.WaitGroup
	var failed atomic.Int32
	for range 5 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := c.do(context.Background(), request{url: f.srv.URL + "/api/v1/courses?page=1", auth: true}); err != nil {
				t.Errorf("do: %v", err)
				failed.Add(1)
			}
		}()
	}
	wg.Wait()
	if failed.Load() > 0 {
		return
	}
	if n := f.hitCount("POST /uaa/auth/refresh-token"); n != 1 {
		t.Errorf("refresh called %d times, want 1", n)
	}
	if n := f.hitCount("POST /uaa/mobile/authenticate"); n != 1 {
		t.Errorf("authenticate called %d times, want 1 (the initial login)", n)
	}
	if len(saved) != 2 || saved[1] != "token-2" {
		t.Errorf("saved tokens = %v, want [token-1 token-2]", saved)
	}
}

func TestFailedRefreshFallsBackToLogin(t *testing.T) {
	f := newFakeINE(t)
	c := f.client(Options{})
	mustLogin(t, c)
	f.expireTokens()
	f.mu.Lock()
	f.refreshFail = true
	f.mu.Unlock()
	if _, err := c.do(context.Background(), request{url: f.srv.URL + "/api/v1/courses?page=1", auth: true}); err != nil {
		t.Fatalf("do: %v", err)
	}
	if n := f.hitCount("POST /uaa/mobile/authenticate"); n != 2 {
		t.Fatalf("authenticate called %d times, want 2", n)
	}
}

func TestRetriesServerErrors(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) <= 2 {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()
	c := NewClient(Options{RetryDelay: time.Millisecond, MaxRetries: 3})
	resp, err := c.do(context.Background(), request{url: srv.URL})
	if err != nil || string(resp.body) != `{"ok":true}` || calls.Load() != 3 {
		t.Fatalf("do = %v, %v after %d calls; want success after 3", resp, err, calls.Load())
	}
}

func TestGivesUpAfterMaxRetries(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()
	c := NewClient(Options{RetryDelay: time.Millisecond, MaxRetries: 2})
	_, err := c.do(context.Background(), request{url: srv.URL})
	if !isStatus(err, http.StatusServiceUnavailable) || calls.Load() != 3 {
		t.Fatalf("err = %v after %d calls; want HTTP 503 after 3 calls", err, calls.Load())
	}
}

func TestStatusClassification(t *testing.T) {
	tests := []struct {
		status int
		body   string
		req    request
		want   error
		calls  int32
	}{
		{403, `{"detail":"You do not have permission to perform this action."}`, request{}, ErrNoAccess, 1},
		{428, `{"detail":"Require User Interaction"}`, request{}, ErrCaptcha, 1},
		{429, `{"detail":"limit"}`, request{failOn429: true}, ErrDailyLimit, 1},
		{404, `{"detail":"Not found."}`, request{}, nil, 1},
		{403, `<Error>AccessDenied</Error>`, request{cdn: true}, nil, 1},
	}
	for _, tt := range tests {
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			w.WriteHeader(tt.status)
			w.Write([]byte(tt.body))
		}))
		c := NewClient(Options{RetryDelay: time.Millisecond, MaxRetries: 3})
		tt.req.url = srv.URL
		_, err := c.do(context.Background(), tt.req)
		srv.Close()
		if tt.want != nil && !errors.Is(err, tt.want) {
			t.Errorf("HTTP %d: err = %v, want %v", tt.status, err, tt.want)
		}
		if tt.want == nil && !isStatus(err, tt.status) {
			t.Errorf("HTTP %d: err = %v, want a StatusError", tt.status, err)
		}
		if calls.Load() != tt.calls {
			t.Errorf("HTTP %d: %d calls, want %d", tt.status, calls.Load(), tt.calls)
		}
	}
}

func TestCancelStopsRetries(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer srv.Close()
	c := NewClient(Options{RetryDelay: time.Hour, MaxRetries: 3})
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := c.do(ctx, request{url: srv.URL})
	if !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > 5*time.Second {
		t.Fatalf("err = %v after %s, want a prompt context error", err, time.Since(start))
	}
}

func TestFetchCoursesPaginatesAndCaches(t *testing.T) {
	f := newFakeINE(t)
	c := f.client(Options{})
	mustLogin(t, c)
	path := filepath.Join(t.TempDir(), "all_courses_with_access.json")

	courses, err := c.FetchCourses(context.Background(), path, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(courses) != 2 || courses[0].ID != "course-1" || courses[1].ID != "course-2" {
		t.Fatalf("courses = %s", dump(courses))
	}
	if n := f.hitCount("GET /api/v1/courses"); n != 2 {
		t.Fatalf("course pages fetched %d times, want 2", n)
	}

	cached, err := c.FetchCourses(context.Background(), path, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(cached) != 2 || f.hitCount("GET /api/v1/courses") != 2 {
		t.Fatalf("second call fetched again or lost courses (%d courses)", len(cached))
	}
	if len(cached[0].Raw) == 0 || len(cached[0].Content[0].Content[0].Content) != 6 {
		t.Fatalf("cached course lost data: %s", dump(cached[0]))
	}

	if _, err := c.FetchCourses(context.Background(), path, true); err != nil {
		t.Fatal(err)
	}
	if n := f.hitCount("GET /api/v1/courses"); n != 4 {
		t.Fatalf("refresh fetched %d pages in total, want 4", n)
	}
}

func TestCategoriesAndFilters(t *testing.T) {
	f := newFakeINE(t)
	c := f.client(Options{})
	mustLogin(t, c)
	courses := fetchTestCourses(t, c)

	cats := Categories(courses)
	if len(cats) != 2 || cats[0].ID != "cat-1" || cats[1].ID != "cat-2" {
		t.Fatalf("Categories = %s", dump(cats))
	}
	if in := CoursesInCategory(courses, "cat-1"); len(in) != 2 {
		t.Fatalf("cat-1 has %d courses, want 2", len(in))
	}
	if in := CoursesInCategory(courses, "cat-2"); len(in) != 1 || in[0].ID != "course-2" {
		t.Fatalf("cat-2 courses = %s", dump(in))
	}
	if _, ok := FindCourse(courses, "course-2"); !ok {
		t.Fatal("FindCourse(course-2) not found")
	}
	if _, ok := FindCourse(courses, "nope"); ok {
		t.Fatal("FindCourse(nope) found")
	}
}
