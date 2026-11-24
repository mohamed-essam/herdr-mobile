package engine

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/mohamed-essam/herdr-mobile/companion/internal/herdr"
	"github.com/mohamed-essam/herdr-mobile/companion/internal/state"
	"github.com/mohamed-essam/herdr-mobile/companion/internal/wsserver"
)

// wsHarness spins up the server handler on an httptest server and returns a
// connected client conn.
func dialWS(t *testing.T, srv *httptest.Server) *websocket.Conn {
	t.Helper()
	url := "ws" + strings.TrimPrefix(srv.URL, "http")
	c, _, err := websocket.Dial(context.Background(), url, nil)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func readFrame(t *testing.T, c *websocket.Conn) map[string]any {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_, b, err := c.Read(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	json.Unmarshal(b, &m)
	return m
}

func TestServerSendsWelcomeThenSnapshotThenUpdate(t *testing.T) {
	// Build a store + server directly (engine's guts) to test the WS contract.
	store := state.NewStore()
	store.Apply([]herdr.PaneInfo{{PaneID: "t1", WorkspaceID: "w6", Agent: "claude", AgentStatus: "working"}})

	srvObj := wsserver.NewServer(wsserver.AllowAll{}, fakeRPC{})
	srvObj.SetInitialSnapshot(store.Snapshot) // see server API note below
	httpSrv := httptest.NewServer(srvObj.Handler())
	defer httpSrv.Close()

	c := dialWS(t, httpSrv)
	defer c.Close(websocket.StatusNormalClosure, "")

	if f := readFrame(t, c); f["t"] != "welcome" {
		t.Fatalf("want welcome, got %v", f["t"])
	}
	if f := readFrame(t, c); f["t"] != "panes" {
		t.Fatalf("want panes, got %v", f["t"])
	}
	if f := readFrame(t, c); f["t"] != "workspaces" {
		t.Fatalf("want workspaces, got %v", f["t"])
	}
	if f := readFrame(t, c); f["t"] != "tabs" {
		t.Fatalf("want tabs, got %v", f["t"])
	}

	// broadcast an update
	srvObj.Broadcast([]byte(`{"t":"pane_update","pane":{"paneId":"t1","agentStatus":"blocked"}}`))
	f := readFrame(t, c)
	if f["t"] != "pane_update" {
		t.Fatalf("want pane_update, got %v", f["t"])
	}
}

type fakeRPC struct{}

func (fakeRPC) ReadPane(context.Context, string, string, int) (string, error) { return "", nil }
func (fakeRPC) SendText(context.Context, string, string) error                { return nil }
func (fakeRPC) SendKeys(context.Context, string, string) error                { return nil }
func (fakeRPC) RenameWorkspace(context.Context, string, string) error         { return nil }
func (fakeRPC) RenameTab(context.Context, string, string) error               { return nil }
func (fakeRPC) RenamePane(context.Context, string, string) error              { return nil }
func (fakeRPC) CloseWorkspace(context.Context, string) error                  { return nil }
func (fakeRPC) CloseTab(context.Context, string) error                        { return nil }
func (fakeRPC) ClosePane(context.Context, string) error                       { return nil }

func (fakeRPC) CreateWorkspace(context.Context) (string, string, error)   { return "", "", nil }
func (fakeRPC) CreateTab(context.Context, string) (string, string, error) { return "", "", nil }
func (fakeRPC) SplitPane(context.Context, string, string, string) (string, string, error) {
	return "", "", nil
}
func (fakeRPC) StartAgent(context.Context, string, []string, string, string, string) (string, string, error) {
	return "", "", nil
}
func (fakeRPC) MovePane(context.Context, string, string, string, string) error { return nil }
func (fakeRPC) ListAgentNames(context.Context) ([]string, error)               { return nil, nil }
func (fakeRPC) ListWorktrees(context.Context, string) ([]herdr.WorktreeEntry, error) {
	return nil, nil
}

// fakeHerdr stands in for the herdr client: tests set the snapshot it
// returns and poke its watch channel.
type fakeHerdr struct {
	mu    sync.Mutex
	snap  herdr.Snapshot
	err   error
	watch chan struct{}
	calls int
	hang  bool // Snapshot blocks until its ctx ends

	readDeadline bool // the last ReadPane ctx had a deadline
}

func newFakeHerdr(t *testing.T) *fakeHerdr {
	t.Helper()
	return &fakeHerdr{watch: make(chan struct{}, 4)}
}

func (f *fakeHerdr) Snapshot(ctx context.Context) (herdr.Snapshot, error) {
	f.mu.Lock()
	f.calls++
	hang := f.hang
	f.mu.Unlock()
	if hang {
		// A core that accepts the call but never answers.
		<-ctx.Done()
		return herdr.Snapshot{}, ctx.Err()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.snap, f.err
}
func (f *fakeHerdr) ReadPane(ctx context.Context, _, _ string, _ int) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, f.readDeadline = ctx.Deadline()
	return "", nil
}
func (f *fakeHerdr) Info(context.Context) (string, int)    { return "0.1.0", 1 }
func (f *fakeHerdr) Watch(context.Context) <-chan struct{} { return f.watch }

func (f *fakeHerdr) Calls() int { f.mu.Lock(); defer f.mu.Unlock(); return f.calls }

func (f *fakeHerdr) SetPanes(p []herdr.PaneInfo) { f.mu.Lock(); f.snap.Panes = p; f.mu.Unlock() }

func (f *fakeHerdr) SetWorkspaces(w []herdr.WorkspaceInfo) {
	f.mu.Lock()
	f.snap.Workspaces = w
	f.mu.Unlock()
}

func (f *fakeHerdr) SetTabs(t []herdr.TabInfo) { f.mu.Lock(); f.snap.Tabs = t; f.mu.Unlock() }

func (f *fakeHerdr) SetHelpers(h []herdr.BlockedHelper) {
	f.mu.Lock()
	f.snap.Helpers = h
	f.mu.Unlock()
}

func (f *fakeHerdr) SetErr(err error) { f.mu.Lock(); f.err = err; f.mu.Unlock() }

// newEngine builds an engine reading from the fake.
func newEngine(f *fakeHerdr, cfg Config) *Engine {
	cfg.ListenAddr = "127.0.0.1:0"
	e := New(cfg)
	e.src = f
	return e
}

func TestEngineFiresBlockedPushToRegisteredEndpoint(t *testing.T) {
	f := newFakeHerdr(t)
	f.SetPanes([]herdr.PaneInfo{{PaneID: "t1", WorkspaceID: "w6", Agent: "claude", AgentStatus: "working"}})

	gotPush := make(chan map[string]any, 1)
	pushSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var m map[string]any
		json.NewDecoder(r.Body).Decode(&m)
		gotPush <- m
	}))
	defer pushSrv.Close()

	e := newEngine(f, Config{PollInterval: 100 * time.Millisecond})
	e.setEndpoint(pushSrv.URL)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go e.pollLoop(ctx)

	time.Sleep(200 * time.Millisecond) // first poll establishes "working"
	f.SetPanes([]herdr.PaneInfo{{PaneID: "t1", WorkspaceID: "w6", Agent: "claude", AgentStatus: "blocked"}})

	select {
	case m := <-gotPush:
		if m["kind"] != "blocked" || m["workspaceId"] != "w6" {
			t.Fatalf("bad push: %v", m)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no push fired")
	}
}

// pushRecorder collects the pushes the engine posts.
func pushRecorder(t *testing.T) (*httptest.Server, chan map[string]any) {
	t.Helper()
	got := make(chan map[string]any, 8)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var m map[string]any
		json.NewDecoder(r.Body).Decode(&m)
		got <- m
	}))
	t.Cleanup(srv.Close)
	return srv, got
}

func TestClosedPaneFiresClearPush(t *testing.T) {
	f := newFakeHerdr(t)
	f.SetPanes([]herdr.PaneInfo{{PaneID: "t1", WorkspaceID: "w6", Agent: "claude", AgentStatus: "blocked"}})
	pushSrv, gotPush := pushRecorder(t)

	e := newEngine(f, Config{PollInterval: 100 * time.Millisecond})
	e.setEndpoint(pushSrv.URL)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go e.pollLoop(ctx)

	time.Sleep(200 * time.Millisecond) // first poll establishes the pane
	f.SetPanes(nil)

	select {
	case m := <-gotPush:
		if m["kind"] != "clear" || m["paneId"] != "t1" || m["workspaceId"] != "w6" {
			t.Fatalf("bad push for a closed pane: %v", m)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no clear push fired when the pane closed")
	}
}

func TestFinishedIsSuppressedWhenPaneClosesDuringDebounce(t *testing.T) {
	f := newFakeHerdr(t)
	f.SetPanes([]herdr.PaneInfo{{PaneID: "t1", WorkspaceID: "w6", Agent: "claude", AgentStatus: "working"}})
	pushSrv, gotPush := pushRecorder(t)

	e := newEngine(f, Config{PollInterval: 100 * time.Millisecond, DebounceFinished: 500 * time.Millisecond})
	e.setEndpoint(pushSrv.URL)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go e.pollLoop(ctx)

	time.Sleep(200 * time.Millisecond)
	f.SetPanes([]herdr.PaneInfo{{PaneID: "t1", WorkspaceID: "w6", Agent: "claude", AgentStatus: "idle"}})
	time.Sleep(200 * time.Millisecond) // working -> idle seen; finished is debouncing
	f.SetPanes(nil)

	deadline := time.After(1500 * time.Millisecond)
	for {
		select {
		case m := <-gotPush:
			if m["kind"] == "finished" {
				t.Fatalf("finished fired for a pane closed during the debounce: %v", m)
			}
		case <-deadline:
			return
		}
	}
}

func TestResumeFiresClearPush(t *testing.T) {
	f := newFakeHerdr(t)
	f.SetPanes([]herdr.PaneInfo{{PaneID: "t1", WorkspaceID: "w6", Agent: "claude", AgentStatus: "blocked"}})

	gotPush := make(chan map[string]any, 4)
	pushSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var m map[string]any
		json.NewDecoder(r.Body).Decode(&m)
		gotPush <- m
	}))
	defer pushSrv.Close()

	e := newEngine(f, Config{PollInterval: 100 * time.Millisecond})
	e.setEndpoint(pushSrv.URL)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go e.pollLoop(ctx)

	time.Sleep(200 * time.Millisecond) // first poll establishes "blocked"
	f.SetPanes([]herdr.PaneInfo{{PaneID: "t1", WorkspaceID: "w6", Agent: "claude", AgentStatus: "working"}})

	deadline := time.After(2 * time.Second)
	for {
		select {
		case m := <-gotPush:
			if m["kind"] == "clear" {
				if m["paneId"] != "t1" || m["workspaceId"] != "w6" {
					t.Fatalf("bad clear push: %v", m)
				}
				return
			}
			// ignore any other push the harness delivers first
		case <-deadline:
			t.Fatal("no clear push fired on resume to working")
		}
	}
}

func TestEngineWatchTriggersFastPoll(t *testing.T) {
	f := newFakeHerdr(t)
	f.SetPanes([]herdr.PaneInfo{{PaneID: "t1", WorkspaceID: "w6", Agent: "claude", AgentStatus: "working"}})

	gotPush := make(chan map[string]any, 1)
	pushSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var m map[string]any
		json.NewDecoder(r.Body).Decode(&m)
		select {
		case gotPush <- m:
		default:
		}
	}))
	defer pushSrv.Close()

	// Poll interval long enough that the TICKER cannot be what delivers the push.
	e := newEngine(f, Config{PollInterval: 5 * time.Second})
	e.setEndpoint(pushSrv.URL)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go e.pollLoop(ctx)

	// Let the immediate first poll establish "working".
	time.Sleep(300 * time.Millisecond)

	// Flip to blocked and notify via the watch (not the ticker).
	f.SetPanes([]herdr.PaneInfo{{PaneID: "t1", WorkspaceID: "w6", Agent: "claude", AgentStatus: "blocked"}})
	f.watch <- struct{}{}

	select {
	case m := <-gotPush:
		if m["kind"] != "blocked" {
			t.Fatalf("want blocked push, got %v", m)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("watch did not trigger a fast poll/push within 2s (ticker is 5s)")
	}
}

func TestPollOncePopulatesWorkspacesAndTabs(t *testing.T) {
	f := newFakeHerdr(t)
	f.SetWorkspaces([]herdr.WorkspaceInfo{
		{WorkspaceID: "w7", Label: "omega3", Number: 4, PaneCount: 2, TabCount: 2},
	})
	f.SetTabs([]herdr.TabInfo{
		{TabID: "t1", Label: "1", Number: 1, WorkspaceID: "w7"},
	})

	e := newEngine(f, Config{})
	e.pollOnce(context.Background())

	ws := e.store.Workspaces()
	if len(ws) != 1 || ws[0].Label != "omega3" {
		t.Fatalf("workspaces not populated: %+v", ws)
	}
	tabs := e.store.Tabs()
	if len(tabs) != 1 || tabs[0].TabID != "t1" {
		t.Fatalf("tabs not populated: %+v", tabs)
	}
}

func TestDisplayNamePrefersWorkspaceLabel(t *testing.T) {
	f := newFakeHerdr(t)
	f.SetPanes([]herdr.PaneInfo{
		{PaneID: "t1", WorkspaceID: "w7", CWD: "/home/me/work/herdr-mobile"},
		{PaneID: "t2", WorkspaceID: "w8", CWD: "/home/me/work/omega3"},
		{PaneID: "t3", WorkspaceID: "w9"},
	})
	f.SetWorkspaces([]herdr.WorkspaceInfo{{WorkspaceID: "w7", Label: "mobile chat"}})

	e := newEngine(f, Config{})
	e.pollOnce(context.Background())

	for pane, want := range map[string]string{
		"t1": "mobile chat", // the workspace label, not the repo folder
		"t2": "omega3",      // no label: the cwd basename
		"t3": "w9",          // neither: the raw id
	} {
		if got := e.displayName(pane); got != want {
			t.Errorf("displayName(%s) = %q, want %q", pane, got, want)
		}
	}
}

func TestWatchPokeTriggersPoll(t *testing.T) {
	f := newFakeHerdr(t)
	e := newEngine(f, Config{PollInterval: time.Hour})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go e.pollLoop(ctx)
	waitCalls := func(n int) {
		t.Helper()
		deadline := time.Now().Add(2 * time.Second)
		for f.Calls() < n {
			if time.Now().After(deadline) {
				t.Fatalf("snapshot calls = %d, want >= %d", f.Calls(), n)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	waitCalls(1)
	f.watch <- struct{}{}
	waitCalls(2)
}

func TestPollErrorKeepsStore(t *testing.T) {
	f := newFakeHerdr(t)
	f.SetPanes([]herdr.PaneInfo{{PaneID: "t1", WorkspaceID: "w1", Agent: "claude", AgentStatus: "working"}})
	e := newEngine(f, Config{})
	e.pollOnce(context.Background())
	f.SetErr(errors.New("hc down"))
	f.SetPanes(nil)
	e.pollOnce(context.Background())
	if got := e.store.Snapshot(); len(got) != 1 || got[0].PaneID != "t1" {
		t.Fatalf("store changed on a failed poll: %+v", got)
	}
}

func TestHelperBlockedPushesOnce(t *testing.T) {
	f := newFakeHerdr(t)
	f.SetPanes([]herdr.PaneInfo{{PaneID: "t1", WorkspaceID: "w1", Agent: "claude", AgentStatus: "working"}})
	f.SetWorkspaces([]herdr.WorkspaceInfo{{WorkspaceID: "w1", Label: "proj"}})
	pushSrv, got := pushRecorder(t)
	e := newEngine(f, Config{})
	e.setEndpoint(pushSrv.URL)
	ctx := context.Background()
	e.pollOnce(ctx) // first poll: nothing blocked yet

	f.SetHelpers([]herdr.BlockedHelper{{Address: "t9", AncestorPaneID: "t1", Name: "lint"}})
	for i := 0; i < 3; i++ {
		e.pollOnce(ctx)
	}
	check := func() {
		t.Helper()
		select {
		case m := <-got:
			if m["kind"] != "blocked" || m["paneId"] != "t1" || m["body"] != "lint needs you" || m["title"] != "proj needs you" {
				t.Fatalf("bad helper push: %v", m)
			}
		case <-time.After(time.Second):
			t.Fatal("no helper push")
		}
	}
	check()
	select {
	case m := <-got:
		t.Fatalf("duplicate push: %v", m)
	case <-time.After(150 * time.Millisecond):
	}

	f.SetHelpers(nil)
	e.pollOnce(ctx)
	f.SetHelpers([]herdr.BlockedHelper{{Address: "t9", AncestorPaneID: "t1", Name: "lint"}})
	e.pollOnce(ctx)
	check()
}

// A helper already blocked when the companion starts was pushed by the
// previous run (or the person is looking at it): the first poll only records
// it, like panes on first sight. Leaving and re-blocking pushes again.
func TestHelperBlockedAtStartupDoesNotPush(t *testing.T) {
	f := newFakeHerdr(t)
	f.SetPanes([]herdr.PaneInfo{{PaneID: "t1", WorkspaceID: "w1", Agent: "claude", AgentStatus: "working"}})
	pushSrv, got := pushRecorder(t)
	e := newEngine(f, Config{})
	e.setEndpoint(pushSrv.URL)
	ctx := context.Background()

	f.SetHelpers([]herdr.BlockedHelper{{Address: "t9", AncestorPaneID: "t1", Name: "lint"}})
	e.pollOnce(ctx)
	e.pollOnce(ctx)
	select {
	case m := <-got:
		t.Fatalf("startup push for an already-blocked helper: %v", m)
	case <-time.After(150 * time.Millisecond):
	}

	f.SetHelpers(nil)
	e.pollOnce(ctx)
	f.SetHelpers([]herdr.BlockedHelper{{Address: "t9", AncestorPaneID: "t1", Name: "lint"}})
	e.pollOnce(ctx)
	select {
	case m := <-got:
		if m["kind"] != "blocked" || m["paneId"] != "t1" {
			t.Fatalf("bad helper push: %v", m)
		}
	case <-time.After(time.Second):
		t.Fatal("no push after re-block")
	}
}

// A failed first poll does not count as the startup sighting.
func TestHelperStartupSightingNeedsSuccessfulPoll(t *testing.T) {
	f := newFakeHerdr(t)
	pushSrv, got := pushRecorder(t)
	e := newEngine(f, Config{})
	e.setEndpoint(pushSrv.URL)
	ctx := context.Background()

	f.SetErr(errors.New("hc down"))
	e.pollOnce(ctx)
	f.SetErr(nil)
	f.SetHelpers([]herdr.BlockedHelper{{Address: "t9", AncestorPaneID: "t1", Name: "lint"}})
	e.pollOnce(ctx)
	select {
	case m := <-got:
		t.Fatalf("push on the first successful poll: %v", m)
	case <-time.After(150 * time.Millisecond):
	}
}

// A core that never answers must not wedge polling: each poll gives up after
// its timeout.
func TestPollOnceTimesOut(t *testing.T) {
	f := newFakeHerdr(t)
	f.mu.Lock()
	f.hang = true
	f.mu.Unlock()
	e := newEngine(f, Config{})
	e.pollTimeout = 100 * time.Millisecond
	done := make(chan struct{})
	go func() { e.pollOnce(context.Background()); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("pollOnce wedged on a core that never answers")
	}
}

func TestPollOnceReadPaneHasDeadline(t *testing.T) {
	f := newFakeHerdr(t)
	f.SetPanes([]herdr.PaneInfo{{PaneID: "t1", WorkspaceID: "w1", Agent: "claude", AgentStatus: "working"}})
	e := newEngine(f, Config{})
	ctx := context.Background()
	e.pollOnce(ctx)
	f.SetPanes([]herdr.PaneInfo{{PaneID: "t1", WorkspaceID: "w1", Agent: "claude", AgentStatus: "blocked"}})
	e.pollOnce(ctx)
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.readDeadline {
		t.Fatal("ReadPane for a blocked transition ran without a deadline")
	}
}

// The finished debounce outlives the poll that started it: it must not run
// under the poll's short-lived context.
func TestFinishedFiresAfterDebounce(t *testing.T) {
	f := newFakeHerdr(t)
	f.SetPanes([]herdr.PaneInfo{{PaneID: "t1", WorkspaceID: "w1", Agent: "claude", AgentStatus: "working"}})
	pushSrv, got := pushRecorder(t)
	e := newEngine(f, Config{DebounceFinished: 100 * time.Millisecond})
	e.setEndpoint(pushSrv.URL)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	e.pollOnce(ctx)
	f.SetPanes([]herdr.PaneInfo{{PaneID: "t1", WorkspaceID: "w1", Agent: "claude", AgentStatus: "idle"}})
	e.pollOnce(ctx)
	select {
	case m := <-got:
		if m["kind"] != "finished" {
			t.Fatalf("push: %v", m)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no finished push after the debounce")
	}
}
