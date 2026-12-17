// Package ine is a client for the INE (ine.com) APIs used by the INE iOS
// application, together with the logic that saves courses to disk.
package ine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/johnay0/ine-dl-go/internal/logx"
)

const (
	userAgent = "INE/2.7.6 CFNetwork/1240.0.4 Darwin/20.5.0"
	// mobileKey is the static API key the INE iOS app sends with its API calls.
	// Using the mobile API avoids the invisible captcha of the web login.
	mobileKey = "PMJtkRFFmQ90zc4bU1FHbT4zOMpFPQCFsCnt5m1To6MIKUDUZI6sQLdCKljBJ6Qk"

	apiTimeout = 2 * time.Minute
	maxAPIBody = 64 << 20
)

// Endpoints holds the base URLs of the INE services.
type Endpoints struct {
	UAA        string // authentication
	ContentAPI string // course catalogue, slides and labs
	Video      string
	Quiz       string
	Exercise   string
	File       string
	JWPlayer   string // video playlists, public and free of captchas
}

// DefaultEndpoints returns the production INE endpoints.
func DefaultEndpoints() Endpoints {
	return Endpoints{
		UAA:        "https://uaa.ine.com",
		ContentAPI: "https://content-api.rmotr.com",
		Video:      "https://video.rmotr.com",
		Quiz:       "https://quiz.rmotr.com",
		Exercise:   "https://exercise.rmotr.com",
		File:       "https://file.rmotr.com",
		JWPlayer:   "https://cdn.jwplayer.com",
	}
}

var (
	// ErrNoAccess means the account's subscription does not include the content.
	ErrNoAccess = errors.New("you do not have access to this content")
	// ErrCaptcha means INE wants a captcha solved in the browser (HTTP 428).
	ErrCaptcha = errors.New("INE requires a captcha to be solved before it serves more videos (HTTP 428)")
	// ErrDailyLimit means the account reached INE's daily video limit (HTTP 429).
	ErrDailyLimit = errors.New("INE daily video limit reached (HTTP 429)")
	// ErrInvalidCredentials means INE rejected the username or password.
	ErrInvalidCredentials = errors.New("wrong or invalid credentials specified")
)

// StatusError reports an unexpected HTTP status.
type StatusError struct {
	Method string
	URL    string
	Status int
	Body   []byte
}

func (e *StatusError) Error() string {
	return fmt.Sprintf("%s %s returned HTTP %d%s", e.Method, stripQuery(e.URL), e.Status, bodySnippet(e.Body))
}

// Credentials are the INE account username (e-mail) and password.
type Credentials struct {
	Username string
	Password string
}

// Options configures a Client. Only Credentials is required.
type Options struct {
	Credentials Credentials
	Token       string                   // cached JWT, may be empty
	SaveToken   func(token string) error // persists a new JWT, may be nil
	Logger      *logx.Logger
	Endpoints   Endpoints     // zero value means DefaultEndpoints
	HTTPClient  *http.Client  // nil means a client with sane timeouts
	RetryDelay  time.Duration // pause before retrying a failed call, default 10s
	MaxRetries  int           // retries of a failed call, default 5
	VideoSource VideoSource   // where video playlists come from, default VideoSourceAuto

	// RecaptchaToken is an optional token from INE's captcha, sent as the
	// recaptcha_token parameter of the video media API. Without it INE is
	// probed until the captcha has been solved in a browser.
	RecaptchaToken string
	// CaptchaWait limits how long a run waits for a captcha to be solved,
	// default 10m. A negative value waits forever.
	CaptchaWait time.Duration
	// CaptchaPoll is how often the API is retried while waiting, default 5s.
	CaptchaPoll time.Duration
}

// Client talks to the INE APIs. It is safe for concurrent use.
type Client struct {
	ep         Endpoints
	creds      Credentials
	saveToken  func(string) error
	log        *logx.Logger
	http       *http.Client
	retryDelay time.Duration
	maxRetries int

	mu       sync.Mutex
	token    string
	tokenGen int

	authMu sync.Mutex // serialises token refreshes and logins

	videoMu      sync.Mutex
	captchaGen   int
	captchaSince time.Time
	captchaLog   time.Time
	videoBlock   error // set once video downloads can't continue this run
	videoSource  VideoSource

	recaptchaTokens []string // tokens supplied with RecaptchaToken, tried in order
	recaptchaIdx    int
	captchaWait     time.Duration
	captchaPoll     time.Duration
}

// NewClient returns a Client configured by opts.
func NewClient(opts Options) *Client {
	c := &Client{
		ep:          opts.Endpoints,
		creds:       opts.Credentials,
		saveToken:   opts.SaveToken,
		log:         opts.Logger,
		http:        opts.HTTPClient,
		retryDelay:  opts.RetryDelay,
		maxRetries:  opts.MaxRetries,
		token:       opts.Token,
		videoSource: opts.VideoSource,
		captchaWait: opts.CaptchaWait,
		captchaPoll: opts.CaptchaPoll,
	}
	if c.captchaWait == 0 {
		c.captchaWait = 10 * time.Minute
	}
	if c.captchaPoll <= 0 {
		c.captchaPoll = 5 * time.Second
	}
	for _, tok := range strings.Split(opts.RecaptchaToken, ",") {
		if tok = strings.TrimSpace(tok); tok != "" {
			c.recaptchaTokens = append(c.recaptchaTokens, tok)
		}
	}
	if c.ep == (Endpoints{}) {
		c.ep = DefaultEndpoints()
	}
	if c.log == nil {
		c.log = logx.New(io.Discard, false)
	}
	if c.http == nil {
		c.http = newHTTPClient()
	}
	if c.retryDelay <= 0 {
		c.retryDelay = 10 * time.Second
	}
	if c.maxRetries <= 0 {
		c.maxRetries = 5
	}
	return c
}

func newHTTPClient() *http.Client {
	return &http.Client{Transport: &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           (&net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		ForceAttemptHTTP2:     true,
		TLSHandshakeTimeout:   30 * time.Second,
		ResponseHeaderTimeout: 90 * time.Second,
		IdleConnTimeout:       90 * time.Second,
		MaxIdleConnsPerHost:   8,
	}}
}

type request struct {
	method    string
	url       string
	body      any    // sent as JSON when non-nil
	auth      bool   // send the bearer token
	cookie    string // raw Cookie header
	cdn       bool   // static file host: no API key, only network errors and 5xx are retried
	failOn429 bool   // report HTTP 429 as ErrDailyLimit instead of retrying
}

type response struct {
	status  int
	header  http.Header
	body    []byte
	cookies []*http.Cookie
}

// do sends r, refreshing the token on 401 and retrying rate limits, server
// errors and network failures. It returns a *StatusError for other non-2xx
// statuses, and ErrNoAccess, ErrCaptcha or ErrDailyLimit when they apply.
func (c *Client) do(ctx context.Context, r request) (*response, error) {
	for attempt := 1; ; attempt++ {
		gen, token := c.currentToken()
		resp, err := c.send(ctx, r, token)
		if err != nil && ctx.Err() != nil {
			return nil, ctx.Err()
		}
		retry, refresh := err != nil, false
		if err == nil {
			s := resp.status
			switch {
			case s >= 200 && s < 300:
				return resp, nil
			case r.cdn:
				err, retry = statusError(r, resp), s >= 500
			case s == http.StatusUnauthorized && r.auth:
				err = statusError(r, resp)
				if attempt <= c.maxRetries {
					if rerr := c.refresh(ctx, gen); rerr != nil {
						return resp, rerr
					}
					continue
				}
			case s == http.StatusForbidden && bytes.Contains(resp.body, []byte("do not have permission")):
				return resp, ErrNoAccess
			case s == http.StatusPreconditionRequired:
				return resp, ErrCaptcha
			case s == http.StatusTooManyRequests && r.failOn429:
				return resp, ErrDailyLimit
			case s == http.StatusForbidden, s == http.StatusTooManyRequests, s >= 500:
				err, retry = statusError(r, resp), true
				refresh = s == http.StatusForbidden && r.auth
			default:
				return resp, statusError(r, resp)
			}
		}
		if !retry {
			return resp, err
		}
		if attempt > c.maxRetries {
			return resp, fmt.Errorf("giving up after %d attempts: %w", attempt, err)
		}
		delay := c.retryDelay
		if resp != nil {
			if d, ok := retryAfter(resp.header); ok && d > delay && d <= 10*time.Minute {
				delay = d
			}
		}
		c.log.Warnf("%v -- sleeping for %s, server might be rate limiting! (retry %d/%d)", err, delay, attempt, c.maxRetries)
		if err := sleep(ctx, delay); err != nil {
			return nil, err
		}
		if refresh {
			if rerr := c.refresh(ctx, gen); rerr != nil {
				return resp, rerr
			}
		}
	}
}

// send performs one HTTP request and reads the whole response body.
func (c *Client) send(ctx context.Context, r request, token string) (*response, error) {
	ctx, cancel := context.WithTimeout(ctx, apiTimeout)
	defer cancel()

	var body io.Reader
	if r.body != nil {
		b, err := json.Marshal(r.body)
		if err != nil {
			return nil, err
		}
		body = bytes.NewReader(b)
	}
	method := r.method
	if method == "" {
		method = http.MethodGet
	}
	req, err := http.NewRequestWithContext(ctx, method, r.url, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Accept-Language", "en-us")
	if !r.cdn {
		req.Header.Set("X-Ine-Mobile", mobileKey)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if r.auth && token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if r.cookie != "" {
		req.Header.Set("Cookie", r.cookie)
	}

	res, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	data, err := io.ReadAll(io.LimitReader(res.Body, maxAPIBody))
	if err != nil {
		return nil, err
	}
	return &response{status: res.StatusCode, header: res.Header, body: data, cookies: res.Cookies()}, nil
}

func statusError(r request, resp *response) *StatusError {
	method := r.method
	if method == "" {
		method = http.MethodGet
	}
	return &StatusError{Method: method, URL: r.url, Status: resp.status, Body: resp.body}
}

// isStatus reports whether err is a *StatusError with the given status.
func isStatus(err error, status int) bool {
	var se *StatusError
	return errors.As(err, &se) && se.Status == status
}

func retryAfter(h http.Header) (time.Duration, bool) {
	v := h.Get("Retry-After")
	if v == "" {
		return 0, false
	}
	if secs, err := strconv.Atoi(v); err == nil && secs >= 0 {
		return time.Duration(secs) * time.Second, true
	}
	if t, err := http.ParseTime(v); err == nil {
		return time.Until(t), true
	}
	return 0, false
}

func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// stripQuery drops the query string, which holds signatures in signed URLs.
func stripQuery(u string) string {
	if i := strings.IndexByte(u, '?'); i >= 0 {
		return u[:i]
	}
	return u
}

func bodySnippet(b []byte) string {
	s := strings.Join(strings.Fields(string(b)), " ")
	if s == "" {
		return ""
	}
	if len(s) > 200 {
		s = s[:200] + "…"
	}
	return ": " + s
}
