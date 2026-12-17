package progress

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
	"unicode/utf8"
)

func start(t *testing.T, dir string, term *bytes.Buffer) *Run {
	t.Helper()
	env := map[string]string{EnvDir: dir, EnvParent: "parent", "CODEX_THREAD_ID": "abc"}
	o := Options{App: "demo", Title: "test", Getenv: func(k string) string { return env[k] }}
	if term != nil {
		o.Terminal = term
	}
	r, err := Start(o)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.End(End{State: Idle}) })
	return r
}

func TestTerminal(t *testing.T) {
	var out bytes.Buffer
	r := start(t, "", &out)
	if !r.Enabled() {
		t.Fatal("terminal disabled")
	}
	for _, v := range []Record{{ID: "child", State: Working}, {State: Working, Msg: "a\x1b\nb"}, {State: Working, Progress: new(0)}, {State: Working, Progress: new(100)}} {
		if err := r.Status(v); err != nil {
			t.Fatal(err)
		}
	}
	if err := r.End(End{State: Error, Exit: 1, Msg: "failed"}); err != nil {
		t.Fatal(err)
	}
	_ = r.End(End{State: Done})
	_ = r.Status(Record{State: Working})
	want := "\x1b]9;4;3;0\x07\x1b]7501;state=working:app=demo:msg=YSBi\x1b\\" +
		"\x1b]9;4;1;0\x07\x1b]7501;state=working:progress=0:app=demo\x1b\\" +
		"\x1b]9;4;1;100\x07\x1b]7501;state=working:progress=100:app=demo\x1b\\" +
		"\x1b]9;4;0;0\x07\x1b]7501;state=error:app=demo:msg=ZmFpbGVk\x1b\\"
	if out.String() != want {
		t.Fatalf("got %q, want %q", out.String(), want)
	}
}

func read(t *testing.T, dir string) []map[string]any {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(dir, "*.jsonl"))
	if err != nil || len(files) != 1 {
		t.Fatalf("files %v, %v", files, err)
	}
	data, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	var lines []map[string]any
	for line := range bytes.Lines(data) {
		var v map[string]any
		if len(line) > 8192 || line[len(line)-1] != '\n' || json.Unmarshal(line, &v) != nil || v["t"] == nil {
			t.Fatalf("invalid line %q", line)
		}
		lines = append(lines, v)
	}
	if len(lines) == 0 || lines[0]["run"] != strings.TrimSuffix(filepath.Base(files[0]), ".jsonl") {
		t.Fatal("missing run ID")
	}
	return lines
}

func TestFile(t *testing.T) {
	dir := t.TempDir()
	r := start(t, dir, nil)
	if err := r.Link(Link{Rel: "pr", Label: "PR", URL: "https://example.org/1"}); err != nil {
		t.Fatal(err)
	}
	_ = r.Status(Record{State: Working, Msg: "a\n\u202eb"})
	percent := 50
	_ = r.Status(Record{State: Working, Progress: new(20)})
	_ = r.Status(Record{State: Working, Progress: &percent})
	percent = 80
	_ = r.Status(Record{ID: "review/a", State: Done, Title: strings.Repeat("🐈", 100)})
	_ = r.End(End{State: Done, Msg: "finished", Outcome: map[string]string{"outcome": "approved"}})
	lines := read(t, dir)
	if len(lines) != 6 || lines[0]["feed"] != "1.0" || lines[0]["parent"] != "parent" || lines[0]["origin"].(map[string]any)["CODEX_THREAD_ID"] != "abc" ||
		lines[1]["rel"] != "pr" || lines[2]["msg"] != "a b" || lines[3]["id"] != "review/a" || lines[4]["progress"] != 50.0 || lines[5]["exit"] != 0.0 || lines[5]["outcome"].(map[string]any)["outcome"] != "approved" {
		t.Fatalf("unexpected feed %+v", lines)
	}
	title := lines[3]["title"].(string)
	if !utf8.ValidString(title) || len(title) > 192 || !strings.HasSuffix(title, "…") {
		t.Fatal(title)
	}
}

func TestInvalidReports(t *testing.T) {
	if _, err := Start(Options{App: "bad\x07"}); err == nil {
		t.Fatal("invalid app")
	}
	if start(t, "relative", nil).Enabled() {
		t.Fatal("relative directory")
	}
	var out bytes.Buffer
	r := start(t, filepath.Join(t.TempDir(), "missing"), &out)
	for _, v := range []Record{{State: Working, ID: "a//b"}, {State: Working, Progress: new(101)}, {State: Done, Progress: new(10)}, {State: "bad"}} {
		if r.Status(v) == nil {
			t.Fatal(v)
		}
	}
	if r.Link(Link{Label: "bad", URL: "https://example.org/\u200b"}) == nil || out.Len() != 0 {
		t.Fatal("invalid report accepted")
	}
	_ = r.Status(Record{State: Working})
	if out.Len() == 0 {
		t.Fatal("bad directory suppressed terminal")
	}
}

func TestConcurrentEnd(t *testing.T) {
	dir := t.TempDir()
	r := start(t, dir, nil)
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() { _ = r.Status(Record{State: Working}); _ = r.End(End{State: Idle, Exit: 130}) })
	}
	wg.Wait()
	lines := read(t, dir)
	if len(lines) < 3 || len(lines) > 4 || lines[len(lines)-1]["type"] != "end" || lines[len(lines)-2]["type"] != "status" {
		t.Fatal(lines)
	}
}

func TestCoalescing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		dir := t.TempDir()
		r := start(t, dir, nil)
		_ = r.Status(Record{State: Working, Msg: "first"})
		_ = r.Status(Record{State: Working, Msg: "second"})
		_ = r.Status(Record{State: Working, Msg: "third"})
		if lines := read(t, dir); len(lines) != 2 || lines[0]["run"] != r.ID() {
			t.Fatal(lines)
		}
		time.Sleep(time.Second)
		synctest.Wait()
		if lines := read(t, dir); len(lines) != 3 || lines[2]["msg"] != "third" {
			t.Fatal(lines)
		}
		_ = r.Status(Record{State: Working, Msg: "stale"})
		_ = r.Status(Record{State: Done})
		time.Sleep(time.Second)
		synctest.Wait()
		if lines := read(t, dir); len(lines) != 4 || lines[3]["state"] != "done" {
			t.Fatal(lines)
		}
	})
}

func TestFileFailureDoesNotSuppressTerminal(t *testing.T) {
	var out bytes.Buffer
	r := start(t, t.TempDir(), &out)
	if err := r.feed.file.Close(); err != nil {
		t.Fatal(err)
	}
	_ = r.Status(Record{State: Working})
	_ = r.End(End{State: Done})
	if r.feed.active() || !strings.Contains(out.String(), "state=done") {
		t.Fatal(out.String())
	}
}
