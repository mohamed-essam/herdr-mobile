package herdr

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"time"
)

const (
	layoutTTL = 5 * time.Second
	// sendBudget bounds terminal.send/keys. herdr-core may hold a send for up
	// to 60 s while the person has a draft on the desktop; the budget must
	// outlast that.
	sendBudget = 90 * time.Second
)

// Client is the companion's view of herdr: terminals and status from
// herdr-core (hc), structure and names from the herdr-app window.
type Client struct {
	hc     *HC
	hcCall func(ctx context.Context, method string, params any) (json.RawMessage, error) // test seam; defaults to hc.Call
	app    *App
	agents []string

	mu         sync.Mutex
	layout     *Layout   // last good layout (kept for names when the window closes)
	layoutAt   time.Time // time of the last Ls attempt
	layoutOK   bool      // last Ls succeeded
	layoutDirt bool      // invalidated by a structural change
	status     map[string]string
}

func New(socketPath, appBin string, agents []string) *Client {
	hc := NewHC(socketPath)
	return &Client{
		hc:     hc,
		hcCall: hc.Call,
		app:    NewApp(appBin),
		agents: append([]string(nil), agents...),
		status: map[string]string{},
	}
}

// refreshLayout runs Ls and records the outcome. Callers hold no lock.
func (c *Client) refreshLayout(ctx context.Context) error {
	l, err := c.app.Ls(ctx)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.layoutAt = time.Now()
	c.layoutDirt = false
	if err != nil {
		c.layoutOK = false
		return err
	}
	c.layout, c.layoutOK = l, true
	return nil
}

func (c *Client) layoutStale() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.layoutDirt || c.layoutAt.IsZero() || time.Since(c.layoutAt) > layoutTTL
}

func (c *Client) invalidate() {
	c.mu.Lock()
	c.layoutDirt = true
	c.mu.Unlock()
}

// Snapshot lists terminals from hc and maps them with the cached layout.
func (c *Client) Snapshot(ctx context.Context) (Snapshot, error) {
	terms, err := c.hc.List(ctx)
	if err != nil {
		return Snapshot{}, err
	}
	if c.layoutStale() {
		_ = c.refreshLayout(ctx) // failure keeps the last good layout
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.status = make(map[string]string, len(terms))
	for _, t := range terms {
		c.status[t.Address] = paneStatus(t)
	}
	return BuildSnapshot(terms, c.layout, c.agents), nil
}

func (c *Client) Info(ctx context.Context) (string, int) {
	v, err := c.hc.Version(ctx)
	if err != nil {
		return "unknown", 0
	}
	return v, 1
}

func (c *Client) Watch(ctx context.Context) <-chan struct{} { return c.hc.Watch(ctx) }

// requireWindow fails with ErrWindowNotOpen unless the window answers Ls; when
// the last Ls failed it tries one fresh Ls first.
func (c *Client) requireWindow(ctx context.Context) error {
	c.mu.Lock()
	ok := c.layoutOK
	c.mu.Unlock()
	if ok {
		return nil
	}
	return c.refreshLayout(ctx)
}

func (c *Client) lookup(f func(*Layout) (string, bool)) (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.layout == nil {
		return "", false
	}
	return f(c.layout)
}

// resolve finds a value in the layout, refreshing once on a miss.
func (c *Client) resolve(ctx context.Context, what string, f func(*Layout) (string, bool)) (string, error) {
	if v, ok := c.lookup(f); ok && !c.layoutStaleDirty() {
		return v, nil
	}
	if err := c.refreshLayout(ctx); err != nil {
		return "", err
	}
	if v, ok := c.lookup(f); ok {
		return v, nil
	}
	return "", &RPCError{Code: "not_found", Message: what + " not found in the herdr-app window"}
}

func (c *Client) layoutStaleDirty() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.layoutDirt
}

// appPane maps a terminal address to the herdr-app pane id.
func (c *Client) appPane(ctx context.Context, term string) (string, error) {
	return c.resolve(ctx, "pane "+term, func(l *Layout) (string, bool) {
		for _, s := range l.Spaces {
			for _, tb := range s.Tabs {
				for _, tm := range tb.Terminals {
					if tm.Terminal == term {
						return tm.Pane, true
					}
				}
			}
		}
		return "", false
	})
}

func firstPane(tb LayoutTab) (string, bool) {
	if len(tb.Terminals) == 0 {
		return "", false
	}
	return tb.Terminals[0].Pane, true
}

// spacePane is the first pane of a space's active tab (else its first tab).
func (c *Client) spacePane(ctx context.Context, space string) (string, error) {
	return c.resolve(ctx, "space "+space, func(l *Layout) (string, bool) {
		for _, s := range l.Spaces {
			if s.ID != space {
				continue
			}
			for _, tb := range s.Tabs {
				if tb.Active {
					if p, ok := firstPane(tb); ok {
						return p, true
					}
				}
			}
			for _, tb := range s.Tabs {
				if p, ok := firstPane(tb); ok {
					return p, true
				}
			}
		}
		return "", false
	})
}

// tabPane is the first pane of the tab with the given id.
func (c *Client) tabPane(ctx context.Context, tab string) (string, error) {
	return c.resolve(ctx, "tab "+tab, func(l *Layout) (string, bool) {
		for _, s := range l.Spaces {
			for _, tb := range s.Tabs {
				if tb.ID == tab {
					return firstPane(tb)
				}
			}
		}
		return "", false
	})
}

// do runs a structural command: window check, command, cache invalidation.
func (c *Client) do(ctx context.Context, cmd string, args map[string]any) (DoResult, error) {
	if err := c.requireWindow(ctx); err != nil {
		return DoResult{}, err
	}
	res, err := c.app.Do(ctx, cmd, args)
	if err == nil {
		c.invalidate()
		return res, nil
	}
	// The cached "window open" may be stale; if the window is gone, say so
	// instead of surfacing Do's generic failure.
	if lsErr := c.refreshLayout(ctx); lsErr != nil {
		return DoResult{}, ErrWindowNotOpen
	}
	return DoResult{}, err
}

func (c *Client) doErr(ctx context.Context, cmd string, args map[string]any) error {
	_, err := c.do(ctx, cmd, args)
	return err
}

// sendCtx derives the hc-call context for send_text/send_keys.
func (c *Client) sendCtx(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, sendBudget)
}

func (c *Client) ReadPane(ctx context.Context, paneID, _ string, lines int) (string, error) {
	raw, err := c.hcCall(ctx, "terminal.read", map[string]any{"terminal": paneID, "lines": lines})
	if err != nil {
		return "", err
	}
	var res struct {
		Text string `json:"text"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		return "", err
	}
	return res.Text, nil
}

func (c *Client) SendText(ctx context.Context, paneID, text string) error {
	c.mu.Lock()
	force := c.status[paneID] == "blocked"
	c.mu.Unlock()
	ctx, cancel := c.sendCtx(ctx)
	defer cancel()
	_, err := c.hcCall(ctx, "terminal.send", map[string]any{"terminal": paneID, "text": text, "force": force})
	return err
}

// hcKeyAliases maps key spellings that differ from herdr-core's names
// (`herdr-core keys --help`: enter, esc, tab, up, ctrl+c, alt+x, f5, a ...).
// herdr's own names (esc, enter, tab, up/down/left/right, ctrl+c) are already
// hc names; the phone today sends only "esc". Keys are lowercased first.
var hcKeyAliases = map[string]string{
	"escape": "esc",
	"return": "enter",
}

func translateKeys(keys string) []string {
	fields := strings.Fields(keys)
	for i, k := range fields {
		k = strings.ToLower(k)
		if a, ok := hcKeyAliases[k]; ok {
			k = a
		}
		fields[i] = k
	}
	return fields
}

func (c *Client) SendKeys(ctx context.Context, paneID, keys string) error {
	ctx, cancel := c.sendCtx(ctx)
	defer cancel()
	_, err := c.hcCall(ctx, "terminal.keys", map[string]any{"terminal": paneID, "keys": translateKeys(keys)})
	return err
}

func (c *Client) RenameWorkspace(ctx context.Context, id, label string) error {
	return c.doErr(ctx, "space.rename", map[string]any{"id": id, "name": label})
}

func (c *Client) RenameTab(ctx context.Context, id, label string) error {
	return c.doErr(ctx, "tab.rename", map[string]any{"id": id, "name": label})
}

func (c *Client) RenamePane(ctx context.Context, id, label string) error {
	if err := c.requireWindow(ctx); err != nil {
		return err
	}
	p, err := c.appPane(ctx, id)
	if err != nil {
		return err
	}
	return c.doErr(ctx, "pane.rename", map[string]any{"pane": p, "name": label})
}

func (c *Client) CloseWorkspace(ctx context.Context, id string) error {
	return c.doErr(ctx, "space.close", map[string]any{"id": id, "confirmed": true})
}

func (c *Client) CloseTab(ctx context.Context, id string) error {
	return c.doErr(ctx, "tab.close", map[string]any{"id": id, "confirmed": true})
}

func (c *Client) ClosePane(ctx context.Context, id string) error {
	if err := c.requireWindow(ctx); err != nil {
		return err
	}
	p, err := c.appPane(ctx, id)
	if err != nil {
		return err
	}
	return c.doErr(ctx, "pane.close", map[string]any{"pane": p})
}

func (c *Client) CreateWorkspace(ctx context.Context) (string, string, error) {
	res, err := c.do(ctx, "space.new", map[string]any{"focus": false})
	return res.Terminal, res.Terminal, err
}

func (c *Client) CreateTab(ctx context.Context, workspaceID string) (string, string, error) {
	args := map[string]any{"focus": false}
	if workspaceID != "" {
		args["space"] = workspaceID
	}
	res, err := c.do(ctx, "tab.new", args)
	return res.Terminal, res.Terminal, err
}

func (c *Client) SplitPane(ctx context.Context, targetPaneID, workspaceID, direction string) (string, string, error) {
	if err := c.requireWindow(ctx); err != nil {
		return "", "", err
	}
	var pane string
	var err error
	if targetPaneID != "" {
		pane, err = c.appPane(ctx, targetPaneID)
	} else {
		pane, err = c.spacePane(ctx, workspaceID)
	}
	if err != nil {
		return "", "", err
	}
	res, err := c.do(ctx, "pane.split", map[string]any{"pane": pane, "direction": direction})
	return res.Terminal, res.Terminal, err
}

// StartAgent: a split direction splits the first pane of the given tab (else
// of the workspace's active tab); otherwise a workspace id opens a new tab in
// it; otherwise a new space.
func (c *Client) StartAgent(ctx context.Context, name string, argv []string, workspaceID, tabID, split string) (string, string, error) {
	if len(argv) == 0 {
		argv = []string{name}
	}
	if err := c.requireWindow(ctx); err != nil {
		return "", "", err
	}
	var res DoResult
	var err error
	switch {
	case split != "":
		var pane string
		if tabID != "" {
			pane, err = c.tabPane(ctx, tabID)
		} else {
			pane, err = c.spacePane(ctx, workspaceID)
		}
		if err != nil {
			return "", "", err
		}
		res, err = c.do(ctx, "pane.split", map[string]any{"pane": pane, "direction": split, "argv": argv})
	case workspaceID != "":
		res, err = c.do(ctx, "tab.new", map[string]any{"space": workspaceID, "argv": argv, "focus": false})
	default:
		res, err = c.do(ctx, "space.new", map[string]any{"argv": argv, "focus": false})
	}
	return res.Terminal, res.Terminal, err
}

func (c *Client) MovePane(context.Context, string, string, string, string) error {
	return &RPCError{Code: "unsupported", Message: "moving panes is not supported by herdr-app"}
}

func (c *Client) ListAgentNames(context.Context) ([]string, error) {
	return append([]string(nil), c.agents...), nil
}

func (c *Client) ListWorktrees(context.Context, string) ([]WorktreeEntry, error) { return nil, nil }
