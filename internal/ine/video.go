package ine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// captchaHelp tells the user how to clear INE's captcha.
// The captcha is tied to the account, so any browser on any device will do.
const captchaHelp = "Open any course video on https://my.ine.com in a browser (logged in with the same account) and solve the captcha; ine-dl keeps checking and continues by itself"

type videoMedia struct {
	Playlist []playlist `json:"playlist"`
}

// playlist is one entry of the playlist array, shared by INE's media API and
// JW Player's CDN.
type playlist struct {
	Sources []videoSource `json:"sources"`
	Tracks  []videoTrack  `json:"tracks"`
}

type videoSource struct {
	File     string  `json:"file"`
	Type     string  `json:"type"`
	Width    flexInt `json:"width"`
	Height   flexInt `json:"height"`
	Filesize flexInt `json:"filesize"`
}

type videoTrack struct {
	File     string `json:"file"`
	Label    string `json:"label"`
	Kind     string `json:"kind"`
	Language string `json:"language"`
}

// flexInt accepts a JSON number or numeric string; anything else is 0.
type flexInt int64

func (f *flexInt) UnmarshalJSON(b []byte) error {
	s := strings.Trim(string(b), `"`)
	n, err := strconv.ParseFloat(s, 64)
	if err != nil {
		n = 0
	}
	*f = flexInt(n)
	return nil
}

// video downloads a video in its best quality and its English subtitles.
func (j *courseJob) video(ctx context.Context, id, dir, index string) error {
	if j.resume.has(id) {
		j.log.Infof("'%s' already downloaded -- skipping!", id)
		j.Stats.Skipped.Add(1)
		return nil
	}
	j.log.Infof("Fetching video and subs of '%s' from '%s'", id, j.course.Name)

	// The details call needs no token and does not count as watching the video.
	resp, err := j.c.do(ctx, request{url: j.c.ep.Video + "/api/v1/videos/" + url.PathEscape(id)})
	if err != nil {
		return fmt.Errorf("fetching video details: %w", err)
	}
	var details struct {
		Name       string `json:"name"`
		JWPlayerID string `json:"jwplayer_id"`
	}
	if err := json.Unmarshal(resp.body, &details); err != nil {
		return fmt.Errorf("parsing video details: %w", err)
	}
	if details.Name == "" {
		details.Name = id
	}
	base := filepath.Join(dir, index+" - "+sanitize(details.Name))
	videoPath := base + ".mp4"
	if fileExists(videoPath) {
		j.log.Warnf("%s already exists!", videoPath)
		j.Stats.Skipped.Add(1)
		return j.resume.add(id)
	}

	media, err := j.playlist(ctx, id, details.JWPlayerID)
	if err != nil {
		return err
	}
	if media == nil {
		j.Stats.Blocked.Add(1)
		return nil
	}
	src, ok := bestSource(media.Sources)
	if !ok {
		return errors.New("no downloadable video source in the playlist")
	}
	if err := j.c.downloadFile(ctx, src.File, videoPath); err != nil {
		return err
	}
	if track, ok := englishSubtitles(media.Tracks); ok {
		subsPath := base + subtitleExt(track.File)
		if fileExists(subsPath) {
			j.log.Warnf("%s already exists!", subsPath)
		} else if err := j.c.downloadFile(ctx, track.File, subsPath); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			j.log.Warnf("Could not download the subtitles of '%s': %v", details.Name, err)
		}
	}
	j.Stats.Downloaded.Add(1)
	return j.resume.add(id)
}

// playlist returns the sources and subtitle tracks of a video. With the
// default VideoSourceAuto it asks JW Player's public CDN first, which needs
// no INE token, has no captcha and no daily limit. INE's own media API is the
// fallback, and the only source with VideoSourceINE.
//
// A nil playlist means the video was skipped: INE asked for a captcha (and
// nobody could answer it in time) or the account hit its daily video limit.
func (j *courseJob) playlist(ctx context.Context, id, jwID string) (*playlist, error) {
	if j.c.videoSource != VideoSourceINE && jwID != "" {
		media, err := j.c.jwPlaylist(ctx, jwID)
		if err != nil {
			return nil, err
		}
		if media != nil {
			j.log.Debugf("Video '%s' is served by the JW Player CDN, no captcha needed", id)
			return media, nil
		}
	}
	if j.c.videoSource == VideoSourceJWPlayer {
		return nil, fmt.Errorf("JW Player has no playlist for the video %s", id)
	}
	return j.inePlaylist(ctx, id)
}

// jwPlaylist fetches a playlist from JW Player's public CDN. A nil result
// means JW Player doesn't know the video or has no downloadable file for it.
func (c *Client) jwPlaylist(ctx context.Context, jwID string) (*playlist, error) {
	resp, err := c.do(ctx, request{url: c.ep.JWPlayer + "/v2/media/" + url.PathEscape(jwID), cdn: true})
	switch {
	case err != nil && ctx.Err() != nil:
		return nil, ctx.Err()
	case err != nil:
		c.log.Debugf("JW Player has no playlist for '%s' (%v), falling back to INE's media API", jwID, err)
		return nil, nil
	}
	var media videoMedia
	if err := json.Unmarshal(resp.body, &media); err != nil || len(media.Playlist) == 0 {
		c.log.Debugf("JW Player returned no playlist for '%s', falling back to INE's media API", jwID)
		return nil, nil
	}
	if _, ok := bestSource(media.Playlist[0].Sources); !ok {
		c.log.Debugf("JW Player has no downloadable file for '%s', falling back to INE's media API", jwID)
		return nil, nil
	}
	return &media.Playlist[0], nil
}

// inePlaylist fetches a playlist from INE's media API, waiting for the user
// to solve a captcha when INE asks for one. A nil result means the video was
// skipped because of a captcha or the daily limit.
func (j *courseJob) inePlaylist(ctx context.Context, id string) (*playlist, error) {
	if j.c.videoBlocked() != nil {
		return nil, nil
	}
	mediaURL := j.c.ep.Video + "/api/v1/videos/" + url.PathEscape(id) + "/media" + j.courseQuery()
	for {
		gen := j.c.captchaGeneration()
		reqURL := mediaURL
		if tok := j.c.recaptchaToken(); tok != "" {
			reqURL += "&recaptcha_token=" + url.QueryEscape(tok)
		}
		resp, err := j.c.do(ctx, request{url: reqURL, auth: true, failOn429: true})
		switch {
		case errors.Is(err, ErrCaptcha):
			j.c.nextRecaptchaToken()
			if j.c.waitForCaptcha(ctx, gen) {
				continue
			}
			return nil, nil
		case errors.Is(err, ErrDailyLimit):
			j.c.blockVideos(ErrDailyLimit, "Remaining videos are skipped; run the same command again later to continue.")
			return nil, nil
		case err != nil:
			return nil, err
		}
		var media videoMedia
		if err := json.Unmarshal(resp.body, &media); err != nil {
			return nil, fmt.Errorf("parsing video media: %w", err)
		}
		if len(media.Playlist) == 0 {
			return nil, errors.New("the video media response has no playlist")
		}
		j.c.captchaSolved()
		return &media.Playlist[0], nil
	}
}

// bestSource picks the progressive (non-streaming) source with the largest
// file size, or the highest resolution when sizes are missing.
func bestSource(sources []videoSource) (videoSource, bool) {
	var best videoSource
	found := false
	for _, s := range sources {
		if s.File == "" || isStreamingSource(s) || isAudioOnly(s) {
			continue
		}
		if !found || s.Filesize > best.Filesize ||
			(s.Filesize == best.Filesize && s.Width*s.Height > best.Width*best.Height) {
			best, found = s, true
		}
	}
	return best, found
}

func isStreamingSource(s videoSource) bool {
	t := strings.ToLower(s.Type)
	p := strings.ToLower(stripQuery(s.File))
	return strings.Contains(t, "mpegurl") || strings.Contains(t, "dash") ||
		strings.HasSuffix(p, ".m3u8") || strings.HasSuffix(p, ".mpd")
}

// isAudioOnly reports the AAC audio rendition JW Player lists among the sources.
func isAudioOnly(s videoSource) bool {
	return strings.HasPrefix(strings.ToLower(s.Type), "audio/") ||
		strings.HasSuffix(strings.ToLower(stripQuery(s.File)), ".m4a")
}

// englishSubtitles finds the English subtitle track, as the Python version did.
func englishSubtitles(tracks []videoTrack) (videoTrack, bool) {
	for _, t := range tracks {
		if t.File != "" && t.Label != "" && (t.Label == "English" || t.Language == "en") {
			return t, true
		}
	}
	return videoTrack{}, false
}

// subtitleExt keeps the subtitle format's extension (.vtt or .srt), using
// .srt, as the Python version did, when the URL doesn't tell.
func subtitleExt(fileURL string) string {
	switch ext := strings.ToLower(path.Ext(stripQuery(fileURL))); ext {
	case ".vtt", ".srt":
		return ext
	}
	return ".srt"
}

func (c *Client) captchaGeneration() int {
	c.videoMu.Lock()
	defer c.videoMu.Unlock()
	return c.captchaGen
}

// videoBlocked reports why videos can't be downloaded any more in this run.
// While a captcha prompt is open it waits for the user to answer it.
func (c *Client) videoBlocked() error {
	c.videoMu.Lock()
	defer c.videoMu.Unlock()
	return c.videoBlock
}

// blockVideos stops video downloads for the rest of the run.
func (c *Client) blockVideos(reason error, hint string) {
	c.videoMu.Lock()
	defer c.videoMu.Unlock()
	if c.videoBlock == nil {
		c.videoBlock = reason
		c.log.Errorf("%v. %s", reason, hint)
	}
}

// recaptchaToken returns the token to send with the next media request, if any.
func (c *Client) recaptchaToken() string {
	c.videoMu.Lock()
	defer c.videoMu.Unlock()
	if c.recaptchaIdx < len(c.recaptchaTokens) {
		return c.recaptchaTokens[c.recaptchaIdx]
	}
	return ""
}

// captchaSolved records that the API answered, so a later captcha starts a
// new wait and videos that were waiting stop waiting.
func (c *Client) captchaSolved() {
	c.videoMu.Lock()
	defer c.videoMu.Unlock()
	c.captchaGen++
	c.captchaSince = time.Time{}
}

// nextRecaptchaToken moves on after the current token was rejected.
func (c *Client) nextRecaptchaToken() {
	c.videoMu.Lock()
	defer c.videoMu.Unlock()
	if c.recaptchaIdx < len(c.recaptchaTokens) {
		c.recaptchaIdx++
	}
}

// waitForCaptcha handles HTTP 428 for a request sent at captcha generation
// seenGen. It tells the user what to do, waits c.captchaPoll and returns true
// so the request is retried; once the captcha has been solved, the retry
// succeeds and the other videos stop waiting too. After c.captchaWait it gives
// up on videos for the rest of the run and returns false.
func (c *Client) waitForCaptcha(ctx context.Context, seenGen int) bool {
	c.videoMu.Lock()
	now := time.Now()
	switch {
	case c.videoBlock != nil:
		c.videoMu.Unlock()
		return false
	case c.captchaGen != seenGen:
		// Another video already waited or the captcha was already solved.
		c.videoMu.Unlock()
		return true
	case c.captchaSince.IsZero():
		c.captchaSince, c.captchaLog = now, now
		c.log.Warnf("%v. %s.", ErrCaptcha, captchaHelp)
	case now.Sub(c.captchaLog) >= time.Minute:
		c.captchaLog = now
		c.log.Warnf("Still waiting for the captcha (%s). %s.", now.Sub(c.captchaSince).Round(time.Second), captchaHelp)
	}
	gaveUp := c.captchaWait > 0 && now.Sub(c.captchaSince) >= c.captchaWait
	if gaveUp {
		c.videoBlock = ErrCaptcha
		c.captchaSince = time.Time{}
	}
	c.videoMu.Unlock()

	if gaveUp {
		c.log.Errorf("The captcha was not solved within %s; remaining videos are skipped. Run the same command again later to continue.", c.captchaWait)
		return false
	}
	if err := sleep(ctx, c.captchaPoll); err != nil {
		return false
	}
	return true
}
