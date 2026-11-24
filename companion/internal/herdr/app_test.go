package herdr

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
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
