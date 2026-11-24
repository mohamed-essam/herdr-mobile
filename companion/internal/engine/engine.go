package engine

import (
	"context"
	"log"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/mohamed-essam/herdr-mobile/companion/internal/chatbridge"
	"github.com/mohamed-essam/herdr-mobile/companion/internal/herdr"
	"github.com/mohamed-essam/herdr-mobile/companion/internal/limits"
	"github.com/mohamed-essam/herdr-mobile/companion/internal/notify"
	"github.com/mohamed-essam/herdr-mobile/companion/internal/proto"
	"github.com/mohamed-essam/herdr-mobile/companion/internal/state"
	"github.com/mohamed-essam/herdr-mobile/companion/internal/wsserver"
)

type Config struct {
	SocketPath       string
	ListenAddr       string
	PollInterval     time.Duration
	DebounceFinished time.Duration
	// ChatSocket is the Unix socket the herdr-chat mod syncs over; empty
	// disables the chat view.
	ChatSocket string
	// StateDir holds what survives a restart (limits.json); empty keeps it
	// in memory only.
	StateDir string
	// AppBin, HCBin and Agents configure the herdr-app wrapper, the
	// herdr-core binary and the process names treated as agents.
	AppBin string
	HCBin  string
	Agents []string
}

// source is what the engine needs from herdr; *herdr.Client satisfies it.
type source interface {
	Snapshot(ctx context.Context) (herdr.Snapshot, error)
	ReadPane(ctx context.Context, paneID, source string, lines int) (string, error)
	Info(ctx context.Context) (string, int)
	Watch(ctx context.Context) <-chan struct{}
}

type Engine struct {
	cfg    Config
	src    source
	store  *state.Store
	srv    *wsserver.Server
	hub    *chatbridge.Hub
	limits *limits.Tracker

	mu           sync.Mutex
	endpoint     string
	endpointPath string // where endpoint is kept across restarts; "" = memory only

	trigger chan struct{}
	// helpers holds the addresses of helper terminals currently blocked;
	// poll goroutine only.
	helpers map[string]bool
	// helpersSeen is set by the first successful poll, which only records
	// the helpers already blocked (like panes on first sight) so a restart
	// does not push them again. Poll goroutine only.
	helpersSeen bool
	// pollTimeout bounds each poll's hc calls, so a core that accepts but
	// never answers cannot wedge polling and pushes.
	pollTimeout time.Duration
}

func New(cfg Config) *Engine {
	if cfg.PollInterval == 0 {
		cfg.PollInterval = 1500 * time.Millisecond
	}
	if cfg.DebounceFinished == 0 {
		cfg.DebounceFinished = 4 * time.Second
	}
	if cfg.AppBin == "" {
		cfg.AppBin = "herdr-app"
	}
	if cfg.HCBin == "" {
		cfg.HCBin = "herdr-core"
	}
	if cfg.Agents == nil {
		cfg.Agents = []string{"claude", "codex"}
	}
	c := herdr.New(cfg.SocketPath, cfg.AppBin, cfg.Agents)
	e := &Engine{cfg: cfg, src: c, store: state.NewStore(), helpers: map[string]bool{}, pollTimeout: defaultPollTimeout}
	e.srv = wsserver.NewServer(wsserver.AllowAll{}, c)
	e.srv.SetAttachArgv(wsserver.HCAttachArgv(cfg.HCBin))
	e.hub = chatbridge.NewHub(nil)
	path := ""
	if cfg.StateDir != "" {
		path = filepath.Join(cfg.StateDir, "limits.json")
	}
	e.limits = limits.New(path, nil)
	if cfg.StateDir != "" {
		e.endpointPath = filepath.Join(cfg.StateDir, "push-endpoint.json")
	}
	e.endpoint = loadEndpoint(e.endpointPath)
	// Runs under the tracker's lock: Broadcast is non-blocking.
	e.limits.SetOnChange(func(l limits.Limits) { e.srv.Broadcast(proto.Limits(l)) })
	e.hub.SetOnLimits(e.limits.Observe)
	e.srv.SetLimitsSnapshot(func() []byte {
		if l, ok := e.limits.Current(); ok {
			return proto.Limits(l)
		}
		return nil
	})
	// Liveness callbacks run serialized under the hub's lock while a mod sync
	// may be waiting: this must stay fast and non-blocking, and must never call
	// back into the hub (deadlock). SetChat + Broadcast (non-blocking) is safe.
	e.hub.SetOnLiveness(func(paneID string, live bool) {
		if p, changed := e.store.SetChat(paneID, live); changed {
			e.srv.Broadcast(proto.PaneUpdate(p))
		}
	})
	// Summary callbacks follow the same rules as liveness (serialized with
	// it, never call back into the hub). The hub delivers at most one per mod
	// sync (about once a second per pane) and only on a change.
	e.hub.SetOnSummary(func(paneID string, s chatbridge.Summary) {
		sum := state.Summary{Activity: (*state.Activity)(s.Activity), Ask: (*state.Ask)(s.Ask), BgRunning: s.BgRunning, Context: (*state.Context)(s.Context)}
		if p, changed := e.store.SetSummary(paneID, sum); changed {
			e.srv.Broadcast(proto.PaneUpdate(p))
		}
	})
	e.srv.SetChat(e.hub)
	e.srv.SetInitialSnapshot(e.store.Snapshot)
	e.srv.SetWorkspaceSnapshot(e.store.Workspaces)
	e.srv.SetTabSnapshot(e.store.Tabs)
	e.srv.SetPushEndpoint(e.setEndpoint)
	e.srv.SetPoke(e.Poke)
	e.trigger = make(chan struct{}, 1)
	return e
}

func (e *Engine) setEndpoint(ep string) {
	e.mu.Lock()
	changed := ep != e.endpoint
	e.endpoint = ep
	e.mu.Unlock()
	if changed {
		saveEndpoint(e.endpointPath, ep)
	}
}

// Poke requests an immediate poll (coalesced with the ticker). Used by the
// wsserver after a successful structural action so the tree refreshes fast.
func (e *Engine) Poke() {
	select {
	case e.trigger <- struct{}{}:
	default:
	}
}

func (e *Engine) Run(ctx context.Context) error {
	// herdr version for the welcome frame (best-effort)
	if v, proto := e.src.Info(ctx); v != "" || proto != 0 {
		e.srv.SetHerdrInfo(v, proto)
	}

	go e.pollLoop(ctx)

	if e.cfg.ChatSocket == "" {
		log.Printf("chat bridge disabled: no private socket path (set --chat-socket, HERDR_MOBILE_CHAT_SOCK or XDG_RUNTIME_DIR)")
	} else if l, err := chatbridge.Listen(e.cfg.ChatSocket); err != nil {
		log.Printf("chat bridge disabled: cannot listen on %s: %v", e.cfg.ChatSocket, err)
	} else {
		go e.serveChat(ctx, l)
	}

	httpSrv := &http.Server{Addr: e.cfg.ListenAddr, Handler: e.srv.Handler()}
	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		httpSrv.Shutdown(shutdownCtx)
	}()
	err := httpSrv.ListenAndServe()
	if err == http.ErrServerClosed {
		return nil
	}
	return err
}

// serveChat serves the herdr-chat mods' /sync and /answer endpoints and
// expires mods that stop syncing, until ctx ends.
func (e *Engine) serveChat(ctx context.Context, l net.Listener) {
	srv := &http.Server{Handler: e.hub.Handler()}
	go func() {
		t := time.NewTicker(time.Second)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				srv.Close()
				return
			case <-t.C:
				e.hub.Tick()
			}
		}
	}()
	_ = srv.Serve(l)
}

func (e *Engine) pollLoop(ctx context.Context) {
	t := time.NewTicker(e.cfg.PollInterval)
	defer t.Stop()
	// Watch pokes (hc events) request an immediate poll; the store stays the
	// single transition source, so notifications never double-fire.
	go func() {
		w := e.src.Watch(ctx)
		for {
			select {
			case <-ctx.Done():
				return
			case _, ok := <-w:
				if !ok {
					return
				}
				e.Poke()
			}
		}
	}()
	e.pollOnce(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			e.pollOnce(ctx)
		case <-e.trigger:
			e.pollOnce(ctx)
		}
	}
}

const defaultPollTimeout = 10 * time.Second

// pollOnce runs one poll. Its hc calls and pushes share a pollTimeout
// deadline; the finished debounce it may start keeps the long-lived ctx.
func (e *Engine) pollOnce(ctx context.Context) {
	pctx, cancel := context.WithTimeout(ctx, e.pollTimeout)
	defer cancel()
	snap, err := e.src.Snapshot(pctx)
	if err != nil {
		return
	}
	changes, transitions := e.store.Apply(snap.Panes)
	for _, ch := range changes {
		if ch.Kind == "removed" {
			e.hub.Drop(ch.PaneID)
			e.srv.Broadcast(proto.PaneRemoved(ch.PaneID))
			// A closed pane's notification would only lead nowhere.
			e.fire(pctx, notify.Clear(ch.PaneID, ch.Pane.WorkspaceID))
		} else {
			e.srv.Broadcast(proto.PaneUpdate(ch.Pane))
		}
	}
	// Workspaces before transitions, so a notification title uses this poll's
	// workspace label.
	if e.store.ApplyWorkspaces(snap.Workspaces) {
		e.srv.Broadcast(proto.WorkspacesSnapshot(e.store.Workspaces()))
	}
	for _, tr := range transitions {
		e.handleTransition(pctx, ctx, tr)
	}
	if e.store.ApplyTabs(snap.Tabs) {
		e.srv.Broadcast(proto.TabsSnapshot(e.store.Tabs()))
	}
	e.handleHelpers(pctx, snap.Helpers)
}

// handleHelpers pushes once per blocked episode of a helper terminal,
// attributed to its ancestor pane. A helper that leaves the list is
// forgotten so a later re-block pushes again. The first call only records.
func (e *Engine) handleHelpers(ctx context.Context, helpers []herdr.BlockedHelper) {
	now := map[string]bool{}
	first := !e.helpersSeen
	e.helpersSeen = true
	for _, h := range helpers {
		now[h.Address] = true
		if first || e.helpers[h.Address] {
			continue
		}
		ws := ""
		for _, p := range e.store.Snapshot() {
			if p.PaneID == h.AncestorPaneID {
				ws = p.WorkspaceID
				break
			}
		}
		e.fire(ctx, notify.HelperBlocked(h.AncestorPaneID, ws, e.displayName(h.AncestorPaneID), h.Name))
	}
	e.helpers = now
}

// handleTransition pushes for one transition. pctx is the poll's short
// deadline; ctx is the long-lived one the finished debounce waits under.
func (e *Engine) handleTransition(pctx, ctx context.Context, tr state.Transition) {
	body := ""
	if tr.To == "blocked" {
		if txt, err := e.src.ReadPane(pctx, tr.PaneID, "detection", 40); err == nil {
			body = lastNonEmptyLine(txt)
		}
	}
	push, ok := notify.ShouldNotify(tr, e.displayName(tr.PaneID), body)
	if !ok {
		return
	}
	if push.Kind == "finished" {
		// debounce: only fire if still not working after the window
		go func() {
			select {
			case <-ctx.Done():
			case <-time.After(e.cfg.DebounceFinished):
				for _, p := range e.store.Snapshot() {
					if p.PaneID != tr.PaneID {
						continue
					}
					if p.AgentStatus == "working" {
						return // resumed; suppress
					}
					e.fire(ctx, push)
					return
				}
				// The pane closed meanwhile: nothing to tell.
			}
		}()
		return
	}
	e.fire(pctx, push)
}

// displayName returns the friendly pane name for notification titles: the
// pane's workspace label, else the cwd basename (the project folder, e.g.
// "omega3"), else the workspace id. Read from the store since a Transition
// carries only the ids.
func (e *Engine) displayName(paneID string) string {
	for _, p := range e.store.Snapshot() {
		if p.PaneID == paneID {
			for _, w := range e.store.Workspaces() {
				if w.WorkspaceID == p.WorkspaceID && w.Label != "" {
					return w.Label
				}
			}
			if b := filepath.Base(p.CWD); b != "" && b != "." && b != string(filepath.Separator) {
				return b
			}
			return p.WorkspaceID
		}
	}
	return ""
}

func (e *Engine) fire(ctx context.Context, p notify.Push) {
	e.mu.Lock()
	ep := e.endpoint
	e.mu.Unlock()
	if ep == "" {
		return
	}
	n := notify.NewHTTPNotifier(ep, http.DefaultClient)
	_ = n.Notify(ctx, p)
}

func lastNonEmptyLine(s string) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if strings.TrimSpace(lines[i]) != "" {
			return strings.TrimSpace(lines[i])
		}
	}
	return ""
}
