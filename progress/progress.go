// Package progress reports a command's progress to a terminal and optionally
// to a host via the status feed 1.0 file protocol. Use only public metadata.
package progress

import (
	"encoding/base64"
	"fmt"
	"io"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"
)

const (
	EnvDir    = "STATUS_FEED_DIR"
	EnvParent = "STATUS_FEED_PARENT"
)

type State string

const (
	Working State = "working"
	Done    State = "done"
	Error   State = "error"
	Idle    State = "idle"
)

// Options.Terminal should be an interactive stderr, or nil for redirected
// or machine-readable output. The file feed is independent of this choice.
type Options struct {
	App, Version, Title string
	Terminal            io.Writer
	Getenv              func(string) string
}

// Record describes the entire command (empty ID) or a file-only child.
// Progress is nil for indeterminate work, otherwise a percentage from 0 to 100.
type Record struct {
	ID       string `json:"id,omitempty"`
	State    State  `json:"state"`
	Progress *int   `json:"progress,omitempty"`
	Title    string `json:"title,omitempty"`
	Msg      string `json:"msg,omitempty"`
}

type Link struct {
	Rel   string `json:"rel,omitempty"`
	Label string `json:"label"`
	URL   string `json:"url"`
}

type End struct {
	Exit    int               `json:"exit"`
	State   State             `json:"state"`
	Msg     string            `json:"msg"`
	Outcome map[string]string `json:"outcome,omitempty"`
}

// Run serializes concurrent reports. Call End on all exit paths.
type Run struct {
	mu       sync.Mutex
	app      string
	terminal io.Writer
	feed     *fileFeed
	ended    bool
}

var segment = regexp.MustCompile(`^[a-zA-Z0-9_.+-]{1,32}$`)

// Start disables unavailable destinations independently.
func Start(o Options) (*Run, error) {
	if !segment.MatchString(o.App) {
		return nil, fmt.Errorf("invalid progress app %q", o.App)
	}
	if o.Getenv == nil {
		o.Getenv = os.Getenv
	}
	return &Run{app: o.App, terminal: o.Terminal, feed: openFeed(o)}, nil
}

// Enabled reports whether either output is active.
func (r *Run) Enabled() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return !r.ended && (r.terminal != nil || r.feed.active())
}

func clean(s string, n int) string {
	s = strings.Map(func(c rune) rune {
		switch {
		case unicode.IsControl(c):
			return ' '
		case c >= 0x202a && c <= 0x202e || c >= 0x2066 && c <= 0x2069:
			return -1
		}
		return c
	}, s)
	s = strings.Join(strings.Fields(s), " ")
	if len(s) <= n {
		return s
	}
	end := n - len("…")
	for !utf8.RuneStart(s[end]) {
		end--
	}
	return s[:end] + "…"
}

func validID(id string) bool {
	if id == "" {
		return true
	}
	if len(id) > 128 || strings.Count(id, "/") >= 8 {
		return false
	}
	for part := range strings.SplitSeq(id, "/") {
		if !segment.MatchString(part) {
			return false
		}
	}
	return true
}

func final(s State) bool { return s == Done || s == Idle || s == Error }

// Status replaces the current record. Invalid reports are rejected before output.
func (r *Run) Status(v Record) error {
	if !validID(v.ID) || (v.State != Working && !final(v.State)) {
		return fmt.Errorf("invalid progress record")
	}
	if v.Progress != nil {
		p := *v.Progress
		if v.State != Working || p < 0 || p > 100 {
			return fmt.Errorf("invalid progress percentage")
		}
		v.Progress = &p
	}
	v.Msg = clean(v.Msg, 2048)
	v.Title = clean(v.Title, 192)
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.ended {
		return nil
	}
	if v.ID == "" {
		r.display(v)
	}
	if r.feed.active() {
		r.update(v)
	}
	return nil
}

// End flushes pending records and closes the feed. The first end wins.
func (r *Run) End(e End) error {
	if !final(e.State) {
		return fmt.Errorf("invalid end state")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.ended {
		return nil
	}
	r.ended = true
	e.Msg = clean(e.Msg, 2048)
	if e.Msg == "" {
		e.Msg = string(e.State)
	}
	r.display(Record{State: e.State, Msg: e.Msg})
	if r.feed.active() {
		r.feed.finish(e)
	}
	return nil
}

// Send both reports together. OSC 9;4 carries the bar, OSC 7501 adds
// the application, text and final outcome. Clear the bar on every exit.
func (r *Run) display(v Record) {
	if r.terminal == nil {
		return
	}
	bar := "0;0"
	rich := "state=" + string(v.State)
	if v.State == Working {
		bar = "3;0"
		if v.Progress != nil {
			value := strconv.Itoa(*v.Progress)
			bar = "1;" + value
			rich += ":progress=" + value
		}
	}
	rich += ":app=" + r.app
	if v.Title != "" {
		rich += ":title=" + base64.StdEncoding.EncodeToString([]byte(v.Title))
	}
	if v.Msg != "" {
		rich += ":msg=" + base64.StdEncoding.EncodeToString([]byte(v.Msg))
	}
	_, _ = io.WriteString(r.terminal, "\x1b]9;4;"+bar+"\x07\x1b]7501;"+rich+"\x1b\\")
}
