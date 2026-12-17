// Package logx is a small leveled logger whose output mirrors the loguru
// format used by the original Python version of ine-dl:
//
//	2026-01-02 15:04:05 | INFO    | message
package logx

import (
	"fmt"
	"io"
	"sync"
	"time"
)

type level int

const (
	levelDebug level = iota
	levelInfo
	levelSuccess
	levelWarning
	levelError
)

var levelNames = [...]string{"DEBUG", "INFO", "SUCCESS", "WARNING", "ERROR"}

// ANSI colors matching loguru's defaults.
var levelColors = [...]string{"\033[1;34m", "\033[1m", "\033[1;32m", "\033[1;33m", "\033[1;31m"}

const (
	ansiReset = "\033[0m"
	ansiGreen = "\033[32m"
)

// Logger writes timestamped, leveled lines. It is safe for concurrent use.
type Logger struct {
	mu    sync.Mutex
	out   io.Writer
	color bool
	file  io.Writer
	now   func() time.Time
}

// New returns a Logger writing to out, with ANSI colors when color is true.
func New(out io.Writer, color bool) *Logger {
	return &Logger{out: out, color: color, now: time.Now}
}

// SetFile mirrors every line, without colors, to w (nil disables it).
func (l *Logger) SetFile(w io.Writer) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.file = w
}

func (l *Logger) Debugf(format string, args ...any)   { l.log(levelDebug, format, args...) }
func (l *Logger) Infof(format string, args ...any)    { l.log(levelInfo, format, args...) }
func (l *Logger) Successf(format string, args ...any) { l.log(levelSuccess, format, args...) }
func (l *Logger) Warnf(format string, args ...any)    { l.log(levelWarning, format, args...) }
func (l *Logger) Errorf(format string, args ...any)   { l.log(levelError, format, args...) }

func (l *Logger) log(lv level, format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	l.mu.Lock()
	defer l.mu.Unlock()
	ts := l.now().Format("2006-01-02 15:04:05")
	name := levelNames[lv]
	if l.color {
		c := levelColors[lv]
		fmt.Fprintf(l.out, "%s%s%s | %s%-7s%s | %s%s%s\n", ansiGreen, ts, ansiReset, c, name, ansiReset, c, msg, ansiReset)
	} else {
		fmt.Fprintf(l.out, "%s | %-7s | %s\n", ts, name, msg)
	}
	if l.file != nil {
		fmt.Fprintf(l.file, "%s | %-7s | %s\n", ts, name, msg)
	}
}
