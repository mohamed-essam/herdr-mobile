package herdr

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func fakeApp(t *testing.T, mode string) (*App, string) {
	t.Helper()
	bin, err := filepath.Abs("testdata/fake-herdr-app")
	if err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(t.TempDir(), "argv.log")
	t.Setenv("FAKE_APP_MODE", mode)
	t.Setenv("FAKE_APP_LOG", log)
	return NewApp(bin), log
}

func TestLsParses(t *testing.T) {
	a, _ := fakeApp(t, "ok")
	l, err := a.Ls(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(l.Spaces) != 1 || len(l.Spaces[0].Tabs) != 2 {
		t.Fatalf("layout = %+v", l)
	}
	sp := l.Spaces[0]
	if sp.ID != "sp1" || sp.Name != "Space One" || sp.Folder != "/tmp/x" || !sp.Active {
		t.Fatalf("space = %+v", sp)
	}
	if tm := sp.Tabs[0].Terminals[0]; tm.Terminal != "t1" || tm.Pane != "pA" {
		t.Fatalf("term = %+v", tm)
	}
}

func TestLsWindowClosed(t *testing.T) {
	a, _ := fakeApp(t, "closed")
	_, err := a.Ls(context.Background())
	if !errors.Is(err, ErrWindowNotOpen) {
		t.Fatalf("err = %v", err)
	}
}

func TestLsMissingBinary(t *testing.T) {
	a := NewApp(filepath.Join(t.TempDir(), "nope"))
	if _, err := a.Ls(context.Background()); !errors.Is(err, ErrWindowNotOpen) {
		t.Fatalf("err = %v", err)
	}
}

func TestDoPassesJSON(t *testing.T) {
	a, log := fakeApp(t, "ok")
	res, err := a.Do(context.Background(), "tab.new", map[string]any{"space": "sp1", "focus": false})
	if err != nil {
		t.Fatal(err)
	}
	if res.Terminal != "tN" || res.Pane != "pN" {
		t.Fatalf("res = %+v", res)
	}
	b, _ := os.ReadFile(log)
	if got := strings.TrimSpace(string(b)); got != `do tab.new {"focus":false,"space":"sp1"}` {
		t.Fatalf("log = %q", got)
	}
}

func TestDoError(t *testing.T) {
	a, _ := fakeApp(t, "error")
	_, err := a.Do(context.Background(), "tab.close", map[string]any{})
	var re *RPCError
	if !errors.As(err, &re) || re.Code != "app_error" || re.Message != "no such space" {
		t.Fatalf("err = %v", err)
	}
}

// A closed window is polled every few seconds: log only when it closes (with
// the reason) and when it opens again, not on every failed ls.
func TestLsLogsOnlyTransitions(t *testing.T) {
	a, _ := fakeApp(t, "closed")
	var logs []string
	a.logf = func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }
	ctx := context.Background()
	step := func(mode string, want int) {
		t.Helper()
		t.Setenv("FAKE_APP_MODE", mode)
		before := len(logs)
		a.Ls(ctx)
		if got := len(logs) - before; got != want {
			t.Fatalf("mode %s: %d new log lines, want %d (logs %q)", mode, got, want, logs)
		}
	}
	step("closed", 1)
	if !strings.Contains(logs[0], "window not open") {
		t.Fatalf("closing log lacks the reason: %q", logs[0])
	}
	step("closed", 0)
	step("closed", 0)
	step("ok", 1)
	if !strings.Contains(logs[1], "open") {
		t.Fatalf("opening log: %q", logs[1])
	}
	step("ok", 0)
	step("closed", 1)
	step("closed", 0)
}

func TestLsOpenAtStartIsQuiet(t *testing.T) {
	a, _ := fakeApp(t, "ok")
	var logs []string
	a.logf = func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }
	a.Ls(context.Background())
	a.Ls(context.Background())
	if len(logs) != 0 {
		t.Fatalf("logs: %q", logs)
	}
}

func TestDoTimeoutSaysTimedOut(t *testing.T) {
	a, _ := fakeApp(t, "hang")
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := a.Do(ctx, "tab.new", nil)
	if time.Since(start) > 5*time.Second {
		t.Fatal("Do did not stop at the deadline")
	}
	var re *RPCError
	if !errors.As(err, &re) || re.Code != "app_error" || re.Message != "herdr-app do tab.new timed out" {
		t.Fatalf("err = %v", err)
	}
}
