package progress

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode"
)

const maxLine = 8192

type fileFeed struct {
	id          string
	file        *os.File
	size, links int
	records     map[string]*slot
}

type slot struct {
	state   State
	last    time.Time
	pending *Record
	timer   *time.Timer
}

func (f *fileFeed) active() bool { return f != nil && f.file != nil }

// ID returns the run ID for a child's STATUS_FEED_PARENT, or an empty
// string when no host feed was opened.
func (r *Run) ID() string {
	if r.feed == nil {
		return ""
	}
	return r.feed.id
}

var parentID = regexp.MustCompile(`^[a-zA-Z0-9_-][a-zA-Z0-9_.-]{0,63}$`)

func openFeed(o Options) *fileFeed {
	dir := o.Getenv(EnvDir)
	if !filepath.IsAbs(dir) {
		return nil
	}
	pid := os.Getpid()
	var file *os.File
	var id string
	for {
		var suffix [8]byte
		rand.Read(suffix[:])
		id = fmt.Sprintf("%s-%.20s-%d-%x", time.Now().UTC().Format("20060102T150405Z"), strings.ReplaceAll(o.App, "+", "_"), pid, suffix)
		var err error
		// #nosec G304 -- host chooses the directory, we generate the basename and require exclusive creation.
		file, err = os.OpenFile(filepath.Join(dir, id+".jsonl"), os.O_CREATE|os.O_EXCL|os.O_APPEND|os.O_WRONLY, 0600)
		if os.IsExist(err) {
			continue
		}
		if err != nil {
			return nil
		}
		break
	}
	return startFeed(file, id, pid, o)
}

func startFeed(file *os.File, id string, pid int, o Options) *fileFeed {
	// Reserve one of the 256 records for the root, even if children report first.
	f := &fileFeed{id: id, file: file, records: map[string]*slot{"": {}}}
	header := map[string]any{"feed": "1.0", "run": id, "pid": pid, "app": o.App, "title": clean(o.Title, 192), "version": clean(o.Version, 64)}
	if parent := o.Getenv(EnvParent); parentID.MatchString(parent) {
		header["parent"] = parent
	}
	origin := map[string]string{}
	for _, key := range []string{"TRACEPARENT", "CLAUDE_CODE_SESSION_ID", "CODEX_THREAD_ID", "CODEX_TOOL_CALL_ID"} {
		if value := clean(o.Getenv(key), 256); value != "" {
			origin[key] = value
		}
	}
	if len(origin) > 0 {
		header["origin"] = origin
	}
	boot, ns := host()
	for key, raw := range map[string]string{"boot": boot, "pidns": ns} {
		if raw != "" {
			sum := sha256.Sum256([]byte("status-feed/" + key + "/" + raw))
			header[key] = hex.EncodeToString(sum[:8])
		}
	}
	f.write("run", header)
	if !f.active() {
		return nil
	}
	return f
}

type envelope struct {
	Type string `json:"type"`
	Time string `json:"t"`
}

// Encode the entire line before writing it, including the trailing newline.
func (f *fileFeed) write(kind string, payload any) {
	if !f.active() {
		return
	}
	meta := envelope{kind, time.Now().UTC().Format("2006-01-02T15:04:05.000Z")}
	var lineValue any
	switch v := payload.(type) {
	case map[string]any:
		v["type"], v["t"] = meta.Type, meta.Time
		lineValue = v
	case Link:
		lineValue = struct {
			envelope
			Link
		}{meta, v}
	case Record:
		lineValue = struct {
			envelope
			Record
		}{meta, v}
	case End:
		lineValue = struct {
			envelope
			End
		}{meta, v}
	default:
		return
	}
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if enc.Encode(lineValue) != nil {
		return
	}
	line := b.Bytes()
	if len(line) > maxLine {
		if e, ok := payload.(End); ok && e.Outcome != nil {
			e.Outcome = nil
			f.write(kind, e)
		}
		return
	}
	if kind != "end" && f.size+len(line) > (16<<20)-maxLine {
		return
	}
	if _, err := f.file.Write(line); err != nil {
		f.close()
		return
	}
	f.size += len(line)
}

func (f *fileFeed) close() {
	if f.active() {
		_ = f.file.Close()
		f.file = nil
	}
}

var relation = regexp.MustCompile(`^[a-z0-9_-]{1,32}$`)

// Link attaches an HTTP(S) URL to the run in the file feed.
func (r *Run) Link(l Link) error {
	l.Label = clean(l.Label, 192)
	u, err := url.Parse(l.URL)
	if err != nil || u.User != nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https") || len(l.URL) > 2048 ||
		strings.ContainsFunc(l.URL, func(c rune) bool { return unicode.IsControl(c) || unicode.IsSpace(c) || unicode.Is(unicode.Cf, c) }) ||
		l.Label == "" || (l.Rel != "" && !relation.MatchString(l.Rel)) {
		return fmt.Errorf("invalid progress link")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.ended && r.feed.active() && r.feed.links < 256 && r.feed.size < 15<<20 {
		r.feed.write("link", l)
		r.feed.links++
	}
	return nil
}

// State transitions are immediate. Repeated updates for the same record
// share one delayed write, even if no further events arrive.
func (r *Run) update(v Record) {
	f := r.feed
	s := f.records[v.ID]
	if s == nil {
		if len(f.records) >= 256 {
			return
		}
		s = &slot{}
		f.records[v.ID] = s
	}
	if s.state == v.State {
		if f.size >= 15<<20 {
			return
		}
		if wait := time.Until(s.last.Add(time.Second)); wait > 0 {
			s.pending = &v
			if s.timer == nil {
				s.timer = time.AfterFunc(wait, func() {
					r.mu.Lock()
					defer r.mu.Unlock()
					if s.pending != nil && time.Since(s.last) >= time.Second {
						f.publish(s, *s.pending)
					}
				})
			}
			return
		}
	}
	f.publish(s, v)
}

func (f *fileFeed) publish(s *slot, v Record) {
	if s.timer != nil {
		s.timer.Stop()
	}
	*s = slot{state: v.State, last: time.Now()}
	f.write("status", v)
}

var outcomeKey = regexp.MustCompile(`^[a-z0-9_]{1,32}$`)

func (f *fileFeed) finish(e End) {
	defer f.close()
	for _, s := range f.records {
		if s.pending != nil {
			f.publish(s, *s.pending)
		}
	}
	facts := make(map[string]string)
	for k, v := range e.Outcome {
		if len(facts) < 32 && outcomeKey.MatchString(k) {
			facts[k] = clean(v, 256)
		}
	}
	e.Outcome = facts
	f.write("end", e)
}
