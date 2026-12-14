package state

import (
	"bytes"
	"encoding/json"
	"reflect"
	"sync"
	"time"

	"github.com/mohamed-essam/herdr-mobile/companion/internal/herdr"
)

type Pane struct {
	PaneID      string `json:"paneId"`
	WorkspaceID string `json:"workspaceId"`
	TabID       string `json:"tabId"`
	TerminalID  string `json:"terminalId"`
	CWD         string `json:"cwd"`
	Focused     bool   `json:"focused"`
	// omitempty so non-agent panes send no agent/agentStatus at all; the app
	// then decodes them as null and renders "—" rather than a blank cell.
	Agent       string `json:"agent,omitempty"`
	AgentStatus string `json:"agentStatus,omitempty"`
	// Chat is true while the herdr-chat mod in this pane is syncing (the app
	// opens the chat view for it). omitempty keeps older apps unaffected.
	Chat bool `json:"chat,omitempty"`
	// Activity is the latest thing the pane's agent did, and Ask its newest
	// pending AskUserQuestion, both from the herdr-chat mod's events (nil
	// while no mod is live). omitempty keeps older apps unaffected.
	Activity *Activity `json:"activity,omitempty"`
	Ask      *Ask      `json:"ask,omitempty"`
	// BgRunning counts the pane's running background tasks (dashboard badge);
	// omitted at 0.
	BgRunning int `json:"bgRunning,omitempty"`
	// Context is the Claude session's context-window fill, from the
	// herdr-chat mod (nil while no mod is live). omitempty keeps older apps
	// unaffected.
	Context *Context `json:"context,omitempty"`
	// SessionName is the Claude session's name (from the terminal title);
	// empty for unnamed sessions and other panes. The app shows it instead
	// of the workspace label. omitempty keeps older apps unaffected.
	SessionName string `json:"sessionName,omitempty"`
}

// Activity is a one-line summary of a pane's latest chat event. Kind is
// "tool" | "text" | "user" | "question" | "notice"; Tool is set for "tool".
// TS is epoch milliseconds.
type Activity struct {
	Kind string `json:"kind"`
	Tool string `json:"tool,omitempty"`
	Text string `json:"text"`
	TS   int64  `json:"ts"`
}

// Ask is a pending AskUserQuestion: Questions is the question event's
// questions array, verbatim.
type Ask struct {
	ToolUseID string          `json:"toolUseId"`
	Questions json.RawMessage `json:"questions"`
}

// Context is a session's context-window fill: Percent of Window tokens used
// (Tokens when the engine reported them).
type Context struct {
	Percent int `json:"percent"`
	Tokens  int `json:"tokens,omitempty"`
	Window  int `json:"window"`
}

// Summary is what the herdr-chat mod reports for a pane's dashboard row.
type Summary struct {
	Activity  *Activity
	Ask       *Ask
	BgRunning int
	Context   *Context
}

func sameContext(a, b *Context) bool { return a == b || (a != nil && b != nil && *a == *b) }

func sameActivity(a, b *Activity) bool {
	return a == b || (a != nil && b != nil && *a == *b)
}

func sameAsk(a, b *Ask) bool {
	return a == b || (a != nil && b != nil && a.ToolUseID == b.ToolUseID && bytes.Equal(a.Questions, b.Questions))
}

type Worktree struct {
	RepoName         string `json:"repoName,omitempty"`
	IsLinkedWorktree bool   `json:"isLinkedWorktree,omitempty"`
}

type Workspace struct {
	WorkspaceID  string    `json:"workspaceId"`
	Label        string    `json:"label"`
	Number       int       `json:"number"`
	AgentStatus  string    `json:"agentStatus,omitempty"`
	Focused      bool      `json:"focused"`
	PaneCount    int       `json:"paneCount"`
	TabCount     int       `json:"tabCount"`
	LastActivity int64     `json:"lastActivity,omitempty"`
	Worktree     *Worktree `json:"worktree,omitempty"`
}

type Tab struct {
	TabID       string `json:"tabId"`
	Label       string `json:"label"`
	Number      int    `json:"number"`
	WorkspaceID string `json:"workspaceId"`
	AgentStatus string `json:"agentStatus,omitempty"`
	Focused     bool   `json:"focused"`
	PaneCount   int    `json:"paneCount"`
}

type Change struct {
	Kind string `json:"-"` // "update" | "removed"
	// Pane is the pane as it is now; for a removal, as it was last seen.
	Pane   Pane   `json:"pane,omitempty"`
	PaneID string `json:"paneId,omitempty"`
}

type Transition struct {
	PaneID, WorkspaceID, From, To string
	// AgentGone: the pane's agent exited (the pane stays, e.g. as a shell).
	AgentGone bool
}

type Store struct {
	mu    sync.Mutex
	panes map[string]Pane
	chat  map[string]bool
	// summary holds each pane's Activity/Ask/BgRunning/Context, set by
	// SetSummary; the pointers are never mutated, so Pane values stay
	// comparable across polls.
	summary map[string]Summary

	workspaces   []Workspace
	tabs         []Tab
	lastActivity map[string]int64
	now          func() int64
}

func NewStore() *Store {
	return &Store{
		panes:        map[string]Pane{},
		chat:         map[string]bool{},
		summary:      map[string]Summary{},
		lastActivity: map[string]int64{},
		now:          func() int64 { return time.Now().UnixMilli() },
	}
}

func toPane(i herdr.PaneInfo) Pane {
	return Pane{PaneID: i.PaneID, WorkspaceID: i.WorkspaceID, TabID: i.TabID,
		TerminalID: i.TerminalID, CWD: i.CWD, Focused: i.Focused,
		Agent: i.Agent, AgentStatus: i.AgentStatus, SessionName: i.SessionName}
}

func (s *Store) Apply(infos []herdr.PaneInfo) ([]Change, []Transition) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var changes []Change
	var transitions []Transition
	seen := map[string]bool{}
	for _, i := range infos {
		np := toPane(i)
		np.Chat = s.chat[np.PaneID]
		sum := s.summary[np.PaneID]
		np.Activity, np.Ask, np.BgRunning, np.Context = sum.Activity, sum.Ask, sum.BgRunning, sum.Context
		seen[np.PaneID] = true
		old, existed := s.panes[np.PaneID]
		if !existed {
			s.panes[np.PaneID] = np
			changes = append(changes, Change{Kind: "update", Pane: np})
			s.lastActivity[np.WorkspaceID] = s.now() // created
			continue
		}
		if old != np {
			s.panes[np.PaneID] = np
			changes = append(changes, Change{Kind: "update", Pane: np})
		}
		gone := old.Agent != "" && np.Agent == ""
		if old.AgentStatus != np.AgentStatus || gone {
			transitions = append(transitions, Transition{PaneID: np.PaneID,
				WorkspaceID: np.WorkspaceID, From: old.AgentStatus, To: np.AgentStatus, AgentGone: gone})
			s.lastActivity[np.WorkspaceID] = s.now() // status transition
		}
	}
	for id := range s.panes {
		if !seen[id] {
			old := s.panes[id]
			ws := old.WorkspaceID
			delete(s.panes, id)
			delete(s.chat, id)
			delete(s.summary, id)
			changes = append(changes, Change{Kind: "removed", PaneID: id, Pane: old})
			s.lastActivity[ws] = s.now() // removed
		}
	}
	return changes, transitions
}

// SetChat records whether the pane's mod is live. It reports the updated pane
// and true only when a known pane's flag actually changed (so the caller
// broadcasts a pane_update). A flag set before herdr reports the pane is
// kept and applied when the pane appears.
func (s *Store) SetChat(paneID string, on bool) (Pane, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if on {
		s.chat[paneID] = true
	} else {
		delete(s.chat, paneID)
	}
	p, ok := s.panes[paneID]
	if !ok || p.Chat == on {
		return Pane{}, false
	}
	p.Chat = on
	s.panes[paneID] = p
	return p, true
}

// SetSummary records the pane's latest summary (zero fields clear). Like
// SetChat it reports the updated pane and true only when a known pane's
// summary actually changed, and keeps a summary set before herdr reports
// the pane.
func (s *Store) SetSummary(paneID string, sum Summary) (Pane, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	// Keep the stored pointers when the value is unchanged, so Apply's pane
	// comparison sees no change.
	old := s.summary[paneID]
	if sameActivity(old.Activity, sum.Activity) {
		sum.Activity = old.Activity
	}
	if sameAsk(old.Ask, sum.Ask) {
		sum.Ask = old.Ask
	}
	if sameContext(old.Context, sum.Context) {
		sum.Context = old.Context
	}
	if sum.Activity == nil && sum.Ask == nil && sum.BgRunning == 0 && sum.Context == nil {
		delete(s.summary, paneID)
	} else {
		s.summary[paneID] = sum
	}
	p, ok := s.panes[paneID]
	if !ok || (sameActivity(p.Activity, sum.Activity) && sameAsk(p.Ask, sum.Ask) && p.BgRunning == sum.BgRunning && sameContext(p.Context, sum.Context)) {
		return Pane{}, false
	}
	p.Activity, p.Ask, p.BgRunning, p.Context = sum.Activity, sum.Ask, sum.BgRunning, sum.Context
	s.panes[paneID] = p
	return p, true
}

func (s *Store) Snapshot() []Pane {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Pane, 0, len(s.panes))
	for _, p := range s.panes {
		out = append(out, p)
	}
	return out
}

func toWorkspace(i herdr.WorkspaceInfo) Workspace {
	var wt *Worktree
	if i.Worktree != nil && i.Worktree.IsLinkedWorktree {
		wt = &Worktree{RepoName: i.Worktree.RepoName, IsLinkedWorktree: true}
	}
	return Workspace{WorkspaceID: i.WorkspaceID, Label: i.Label, Number: i.Number,
		AgentStatus: i.AgentStatus, Focused: i.Focused, PaneCount: i.PaneCount,
		TabCount: i.TabCount, Worktree: wt}
}

func toTab(i herdr.TabInfo) Tab {
	return Tab{TabID: i.TabID, Label: i.Label, Number: i.Number, WorkspaceID: i.WorkspaceID,
		AgentStatus: i.AgentStatus, Focused: i.Focused, PaneCount: i.PaneCount}
}

// ApplyWorkspaces stores the list and reports whether it changed from the prior one.
func (s *Store) ApplyWorkspaces(infos []herdr.WorkspaceInfo) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := make([]Workspace, 0, len(infos))
	present := make(map[string]bool, len(infos))
	for _, i := range infos {
		w := toWorkspace(i)
		w.LastActivity = s.lastActivity[w.WorkspaceID]
		next = append(next, w)
		present[i.WorkspaceID] = true
	}
	// Prune recency for workspaces herdr no longer reports, so lastActivity
	// doesn't grow unbounded over a long-running companion.
	for id := range s.lastActivity {
		if !present[id] {
			delete(s.lastActivity, id)
		}
	}
	if reflect.DeepEqual(s.workspaces, next) {
		return false
	}
	s.workspaces = next
	return true
}

func (s *Store) ApplyTabs(infos []herdr.TabInfo) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := make([]Tab, 0, len(infos))
	for _, i := range infos {
		next = append(next, toTab(i))
	}
	if reflect.DeepEqual(s.tabs, next) {
		return false
	}
	s.tabs = next
	return true
}

func (s *Store) Workspaces() []Workspace {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Workspace, len(s.workspaces))
	copy(out, s.workspaces)
	return out
}

func (s *Store) Tabs() []Tab {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Tab, len(s.tabs))
	copy(out, s.tabs)
	return out
}
