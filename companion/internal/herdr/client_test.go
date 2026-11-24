package herdr

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"
)

func newTestClient(t *testing.T, mode string) (*Client, *fakeHC, string) {
	t.Helper()
	app, log := fakeApp(t, mode)
	hc := newFakeHC(t)
	hc.setResult("terminal.list", `{"terminals":[{"address":"t1","state":"live","labels":{"herdr.space":"sp1","herdr.tab":"tb1","where":"Space One / 1"},"status":{"app":"claude-code","state":"blocked"}},{"address":"t2","state":"live","labels":{"herdr.space":"sp1","herdr.tab":"tb2","where":"Space One / 2"},"status":{"app":"claude-code","state":"idle"}},{"address":"t3","state":"live","labels":{"herdr.space":"sp1","herdr.tab":"tb2","where":"Space One / 2"},"status":{"app":"codex","state":"error"}}]}`)
	hc.setResult("terminal.send", `{"turn":1}`)
	hc.setResult("terminal.keys", `{"turn":1}`)
	hc.setResult("terminal.read", `{"text":"hello","complete":true,"how":"screen"}`)
	c := New(hc.sock, app.bin, []string{"claude", "codex"})
	return c, hc, log
}

func lastParams(t *testing.T, hc *fakeHC, method string) map[string]any {
	t.Helper()
	var p map[string]any
	for _, c := range hc.recorded() {
		if c["method"] == method {
			p, _ = c["params"].(map[string]any)
		}
	}
	if p == nil {
		t.Fatalf("no %s call", method)
	}
	return p
}

func appLog(t *testing.T, log string) []string {
	t.Helper()
	b, _ := os.ReadFile(log)
	s := strings.TrimSpace(string(b))
	if s == "" {
		return nil
	}
	return strings.Split(s, "\n")
}

func (c *Client) primeSnapshot(t *testing.T) {
	t.Helper()
	if _, err := c.Snapshot(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestSendTextForceOnlyWhenBlocked(t *testing.T) {
	c, hc, _ := newTestClient(t, "ok")
	c.primeSnapshot(t)
	for pane, want := range map[string]bool{"t1": true, "t2": false, "t3": true} {
		if err := c.SendText(context.Background(), pane, "x"); err != nil {
			t.Fatal(err)
		}
		p := lastParams(t, hc, "terminal.send")
		if p["terminal"] != pane || p["text"] != "x" || p["force"] != want {
			t.Fatalf("%s: params = %v", pane, p)
		}
	}
}

func TestSendTextTimeoutBudget(t *testing.T) {
	c := New("/nonexistent", "x", nil)
	var got time.Duration
	c.hcCall = func(ctx context.Context, method string, _ any) (json.RawMessage, error) {
		dl, ok := ctx.Deadline()
		if !ok {
			t.Errorf("%s: no deadline", method)
		}
		got = time.Until(dl)
		return json.RawMessage(`{}`), nil
	}
	for name, call := range map[string]func() error{
		"send": func() error { return c.SendText(context.Background(), "t1", "x") },
		"keys": func() error { return c.SendKeys(context.Background(), "t1", "esc") },
	} {
		got = 0
		if err := call(); err != nil {
			t.Fatal(err)
		}
		if got < 75*time.Second {
			t.Fatalf("%s: deadline reaching hc = %v, want >= 75s", name, got)
		}
	}
}

func TestStaleWindowOpenBecomesNotOpen(t *testing.T) {
	c, _, _ := newTestClient(t, "ok")
	c.primeSnapshot(t) // cached layout, window believed open
	t.Setenv("FAKE_APP_MODE", "closed")
	err := c.CloseWorkspace(context.Background(), "sp1")
	if !errors.Is(err, ErrWindowNotOpen) {
		t.Fatalf("err = %v", err)
	}
}

func TestSendKeysSplitsAndTranslates(t *testing.T) {
	c, hc, _ := newTestClient(t, "ok")
	if err := c.SendKeys(context.Background(), "t1", "esc Enter  ctrl+c escape"); err != nil {
		t.Fatal(err)
	}
	p := lastParams(t, hc, "terminal.keys")
	keys, _ := p["keys"].([]any)
	got := []string{}
	for _, k := range keys {
		got = append(got, k.(string))
	}
	if p["terminal"] != "t1" || strings.Join(got, ",") != "esc,enter,ctrl+c,esc" {
		t.Fatalf("params = %v", p)
	}
}

func TestReadPane(t *testing.T) {
	c, hc, _ := newTestClient(t, "ok")
	txt, err := c.ReadPane(context.Background(), "t1", "detection", 40)
	if err != nil || txt != "hello" {
		t.Fatalf("%q %v", txt, err)
	}
	p := lastParams(t, hc, "terminal.read")
	if p["terminal"] != "t1" || p["lines"] != float64(40) {
		t.Fatalf("params = %v", p)
	}
}

func TestRenameCloseMapToApp(t *testing.T) {
	c, _, log := newTestClient(t, "ok")
	ctx := context.Background()
	for _, err := range []error{
		c.RenameWorkspace(ctx, "sp1", "A"), c.RenameTab(ctx, "tb1", "B"), c.RenamePane(ctx, "t2", "C"),
		c.CloseWorkspace(ctx, "sp1"), c.CloseTab(ctx, "tb1"), c.ClosePane(ctx, "t2"),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	var did []string
	for _, l := range appLog(t, log) {
		if strings.HasPrefix(l, "do ") {
			did = append(did, l)
		}
	}
	want := []string{
		`do space.rename {"id":"sp1","name":"A"}`,
		`do tab.rename {"id":"tb1","name":"B"}`,
		`do pane.rename {"name":"C","pane":"pB"}`,
		`do space.close {"confirmed":true,"id":"sp1"}`,
		`do tab.close {"confirmed":true,"id":"tb1"}`,
		`do pane.close {"pane":"pB"}`,
	}
	if strings.Join(did, "\n") != strings.Join(want, "\n") {
		t.Fatalf("got:\n%s", strings.Join(did, "\n"))
	}
}

func TestPaneNotFound(t *testing.T) {
	c, _, _ := newTestClient(t, "ok")
	err := c.ClosePane(context.Background(), "t99")
	var re *RPCError
	if !errors.As(err, &re) || re.Code != "not_found" {
		t.Fatalf("err = %v", err)
	}
}

func TestCreateReturnsTerminalAddress(t *testing.T) {
	c, _, log := newTestClient(t, "ok")
	ctx := context.Background()
	p, tm, err := c.CreateWorkspace(ctx)
	if err != nil || p != "tN" || tm != "tN" {
		t.Fatalf("%q %q %v", p, tm, err)
	}
	if _, _, err := c.CreateTab(ctx, "sp1"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := c.CreateTab(ctx, ""); err != nil {
		t.Fatal(err)
	}
	l := appLog(t, log)
	joined := strings.Join(l, "\n")
	for _, w := range []string{`do space.new {"focus":false}`, `do tab.new {"focus":false,"space":"sp1"}`, `do tab.new {"focus":false}`} {
		if !strings.Contains(joined, w) {
			t.Fatalf("missing %q in:\n%s", w, joined)
		}
	}
}

func TestSplitPane(t *testing.T) {
	c, _, log := newTestClient(t, "ok")
	ctx := context.Background()
	if _, _, err := c.SplitPane(ctx, "t2", "", "right"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := c.SplitPane(ctx, "", "sp1", "down"); err != nil {
		t.Fatal(err)
	}
	j := strings.Join(appLog(t, log), "\n")
	for _, w := range []string{`do pane.split {"direction":"right","pane":"pB"}`, `do pane.split {"direction":"down","pane":"pA"}`} {
		if !strings.Contains(j, w) {
			t.Fatalf("missing %q in:\n%s", w, j)
		}
	}
}

func TestStartAgentBranches(t *testing.T) {
	c, _, log := newTestClient(t, "ok")
	ctx := context.Background()
	calls := []struct {
		name           string
		argv           []string
		ws, tab, split string
	}{
		{"claude", nil, "", "", ""},
		{"claude", []string{"claude", "-c"}, "sp1", "", ""},
		{"codex", nil, "sp1", "tb2", "right"},
		{"codex", nil, "sp1", "", "down"},
	}
	for _, k := range calls {
		if _, _, err := c.StartAgent(ctx, k.name, k.argv, k.ws, k.tab, k.split); err != nil {
			t.Fatal(err)
		}
	}
	var did []string
	for _, l := range appLog(t, log) {
		if strings.HasPrefix(l, "do ") {
			did = append(did, l)
		}
	}
	want := []string{
		`do space.new {"argv":["claude"],"focus":false}`,
		`do tab.new {"argv":["claude","-c"],"focus":false,"space":"sp1"}`,
		`do pane.split {"argv":["codex"],"direction":"right","pane":"pB"}`,
		`do pane.split {"argv":["codex"],"direction":"down","pane":"pA"}`,
	}
	if strings.Join(did, "\n") != strings.Join(want, "\n") {
		t.Fatalf("got:\n%s", strings.Join(did, "\n"))
	}
}

func TestStructuralWindowNotOpen(t *testing.T) {
	c, _, log := newTestClient(t, "closed")
	ctx := context.Background()
	_, _, e1 := c.CreateWorkspace(ctx)
	_, _, e2 := c.CreateTab(ctx, "sp1")
	_, _, e3 := c.SplitPane(ctx, "t1", "", "down")
	_, _, e4 := c.StartAgent(ctx, "claude", nil, "", "", "")
	for i, err := range []error{
		e1, e2, e3, e4,
		c.RenameWorkspace(ctx, "sp1", "x"), c.RenameTab(ctx, "tb1", "x"), c.RenamePane(ctx, "t1", "x"),
		c.CloseWorkspace(ctx, "sp1"), c.CloseTab(ctx, "tb1"), c.ClosePane(ctx, "t1"),
	} {
		if !errors.Is(err, ErrWindowNotOpen) {
			t.Fatalf("call %d: err = %v", i, err)
		}
	}
	for _, l := range appLog(t, log) {
		if strings.HasPrefix(l, "do ") {
			t.Fatalf("Do called while closed: %s", l)
		}
	}
}

func TestMovePaneUnsupported(t *testing.T) {
	c, _, _ := newTestClient(t, "ok")
	err := c.MovePane(context.Background(), "t1", "tab", "tb1", "down")
	var re *RPCError
	if !errors.As(err, &re) || re.Code != "unsupported" {
		t.Fatalf("err = %v", err)
	}
}

func TestListAgentNamesAndWorktrees(t *testing.T) {
	c, _, _ := newTestClient(t, "ok")
	n, err := c.ListAgentNames(context.Background())
	if err != nil || strings.Join(n, ",") != "claude,codex" {
		t.Fatalf("%v %v", n, err)
	}
	n[0] = "zzz"
	n2, _ := c.ListAgentNames(context.Background())
	if n2[0] != "claude" {
		t.Fatal("ListAgentNames returned the internal slice")
	}
	w, err := c.ListWorktrees(context.Background(), "sp1")
	if w != nil || err != nil {
		t.Fatalf("%v %v", w, err)
	}
}

func TestSnapshotCachesLayout(t *testing.T) {
	c, hc, log := newTestClient(t, "ok")
	ctx := context.Background()
	for i := 0; i < 2; i++ {
		snap, err := c.Snapshot(ctx)
		if err != nil || len(snap.Panes) != 3 {
			t.Fatalf("%v %+v", err, snap)
		}
	}
	if n := len(appLog(t, log)); n != 1 {
		t.Fatalf("ls calls = %d, want 1", n)
	}
	if hc.countCalls("terminal.list") != 2 {
		t.Fatal("terminal.list should run every snapshot")
	}
}

func TestInfo(t *testing.T) {
	c, hc, _ := newTestClient(t, "ok")
	hc.setResult("server.status", `{"version":"1.2.3"}`)
	v, p := c.Info(context.Background())
	if v != "1.2.3" || p != 1 {
		t.Fatalf("%q %d", v, p)
	}
	c2 := New("/nonexistent", "x", nil)
	if v, p := c2.Info(context.Background()); v != "unknown" || p != 0 {
		t.Fatalf("%q %d", v, p)
	}
}
