package ine

import (
	"fmt"
	"strings"
)

// VideoSource says where video playlists are fetched from.
type VideoSource int

const (
	// VideoSourceAuto asks JW Player's public CDN first and only falls back
	// to INE's media API, the one that asks for captchas and has a daily
	// limit, when JW Player has no playlist for the video.
	VideoSourceAuto VideoSource = iota
	// VideoSourceJWPlayer uses only JW Player's CDN.
	VideoSourceJWPlayer
	// VideoSourceINE uses only INE's media API.
	VideoSourceINE
)

func (v VideoSource) String() string {
	switch v {
	case VideoSourceJWPlayer:
		return "jwp"
	case VideoSourceINE:
		return "ine"
	default:
		return "auto"
	}
}

// ParseVideoSource parses "auto", "jwp" or "ine".
func ParseVideoSource(s string) (VideoSource, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "", "auto":
		return VideoSourceAuto, nil
	case "jwp", "jwplayer":
		return VideoSourceJWPlayer, nil
	case "ine":
		return VideoSourceINE, nil
	}
	return VideoSourceAuto, fmt.Errorf("unknown video source %q (use auto, jwp or ine)", s)
}
