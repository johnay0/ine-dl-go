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
)

// captchaHelp tells the user how to clear INE's captcha.
// The captcha is tied to the account, so any browser on any device will do.
const captchaHelp = "Open any course video on https://my.ine.com in a browser on any device (logged in with the same account) and solve the captcha"

type videoMedia struct {
	Playlist []struct {
		Sources []videoSource `json:"sources"`
		Tracks  []videoTrack  `json:"tracks"`
	} `json:"playlist"`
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
	if j.c.videoBlocked() != nil {
		j.Stats.Blocked.Add(1)
		return nil
	}
	j.log.Infof("Fetching video and subs of '%s' from '%s'", id, j.course.Name)

	// The details call needs no token and does not count as watching the video.
	resp, err := j.c.do(ctx, request{url: j.c.ep.Video + "/api/v1/videos/" + url.PathEscape(id)})
	if err != nil {
		return fmt.Errorf("fetching video details: %w", err)
	}
	var details struct {
		Name string `json:"name"`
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

	mediaURL := j.c.ep.Video + "/api/v1/videos/" + url.PathEscape(id) + "/media" + j.courseQuery()
	for {
		gen := j.c.captchaGeneration()
		resp, err = j.c.do(ctx, request{url: mediaURL, auth: true, failOn429: true})
		switch {
		case errors.Is(err, ErrCaptcha):
			if j.c.waitForCaptcha(ctx, gen) {
				continue
			}
			j.Stats.Blocked.Add(1)
			return nil
		case errors.Is(err, ErrDailyLimit):
			j.c.blockVideos(ErrDailyLimit, "Remaining videos are skipped; run the same command again later to continue.")
			j.Stats.Blocked.Add(1)
			return nil
		case err != nil:
			return err
		}
		break
	}

	var media videoMedia
	if err := json.Unmarshal(resp.body, &media); err != nil {
		return fmt.Errorf("parsing video media: %w", err)
	}
	if len(media.Playlist) == 0 {
		return errors.New("the video media response has no playlist")
	}
	src, ok := bestSource(media.Playlist[0].Sources)
	if !ok {
		return errors.New("no downloadable video source in the media response")
	}
	if err := j.c.downloadFile(ctx, src.File, videoPath); err != nil {
		return err
	}
	if track, ok := englishSubtitles(media.Playlist[0].Tracks); ok {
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

// waitForCaptcha handles HTTP 428 for a request sent at captcha generation
// seenGen. It returns true when the request should be retried: another request
// already waited for the user, or the user confirms they solved the captcha.
// Without a Prompter it stops video downloads for this run instead.
func (c *Client) waitForCaptcha(ctx context.Context, seenGen int) bool {
	c.videoMu.Lock()
	defer c.videoMu.Unlock()
	if c.videoBlock != nil {
		return false
	}
	if c.captchaGen != seenGen {
		return true
	}
	if c.prompt == nil {
		c.videoBlock = ErrCaptcha
		c.log.Errorf("%v. %s, then run the same command again; videos are skipped for the rest of this run.", ErrCaptcha, captchaHelp)
		return false
	}
	c.log.Warnf("%v.", ErrCaptcha)
	if err := c.prompt.WaitForEnter(ctx, captchaHelp+", then press Enter to continue (Ctrl-C to stop)... "); err != nil {
		if ctx.Err() == nil {
			c.videoBlock = ErrCaptcha
			c.log.Errorf("Could not read the answer (%v); videos are skipped for the rest of this run.", err)
		}
		return false
	}
	c.captchaGen++
	c.log.Infof("Retrying the video downloads")
	return true
}
