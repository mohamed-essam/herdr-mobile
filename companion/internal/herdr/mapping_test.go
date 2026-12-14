package herdr

import (
	"strconv"
	"testing"
)

func sp(s string) *string { return &s }

func term(addr, space, tab string, st *Status) Terminal {
	l := map[string]string{}
	if space != "" {
		l["herdr.space"] = space
		l["herdr.tab"] = tab
	}
	return Terminal{Address: addr, State: "live", Labels: l, Status: st}
}

func TestPaneStatusMapping(t *testing.T) {
	mk := func(state, seen string, turn int) Terminal {
		return Terminal{Turn: turn, Labels: map[string]string{"herdr.seen": seen}, Status: &Status{State: state}}
	}
	cases := []struct {
		name string
		t    Terminal
		want string
	}{
		{"idle", mk("idle", "", 0), "idle"},
		{"working", mk("working", "", 0), "working"},
		{"blocked", mk("blocked", "", 0), "blocked"},
		{"error", mk("error", "", 0), "blocked"},
		{"done unseen", mk("done", "4", 5), "done"},
		{"done seen", mk("done", "5", 5), "idle"},
		{"nil", Terminal{}, "unknown"},
	}
	for _, c := range cases {
		if got := paneStatus(c.t); got != c.want {
			t.Errorf("%s: got %q want %q", c.name, got, c.want)
		}
	}
	_ = strconv.Itoa
}

func TestAgentName(t *testing.T) {
	agents := []string{"claude", "codex"}
	cases := []struct {
		name string
		t    Terminal
		want string
	}{
		{"claude-code", Terminal{Status: &Status{App: "claude-code"}}, "claude"},
		{"codex", Terminal{Status: &Status{App: "codex"}}, "codex"},
		{"fg", Terminal{Foreground: &Foreground{Name: "claude"}}, "claude"},
		{"zsh", Terminal{Foreground: &Foreground{Name: "zsh"}}, ""},
	}
	for _, c := range cases {
		if got := agentName(c.t, agents); got != c.want {
			t.Errorf("%s: got %q want %q", c.name, got, c.want)
		}
	}
}

func TestUnlabeledAndFinishedHidden(t *testing.T) {
	fin := term("t2", "sp1", "tb1", nil)
	fin.State = "finished"
	s := BuildSnapshot([]Terminal{term("t1", "", "", nil), fin}, nil, nil)
	if len(s.Panes) != 0 {
		t.Fatalf("panes: %+v", s.Panes)
	}
}

func TestSnapshotWithLayout(t *testing.T) {
	terms := []Terminal{
		term("t5", "spB", "tbB", &Status{State: "idle"}),
		term("t1", "spA", "tbA", &Status{State: "blocked"}),
		term("t2", "spA", "tbA", &Status{State: "working"}),
		term("t3", "spA", "tbA2", &Status{State: "idle"}),
		term("t9", "spZ", "tbZ", nil),
	}
	terms[1].Foreground = &Foreground{Name: "x", CWD: "/fg"}
	terms[1].CWD = "/c"
	terms[2].CWD = "/c2"
	l := &Layout{Spaces: []Space{
		{ID: "spA", Name: "alpha", Tabs: []LayoutTab{{ID: "tbA", Name: "one"}, {ID: "tbA2", Name: "two", Active: true}}},
		{ID: "spB", Name: "beta", Active: true, Tabs: []LayoutTab{{ID: "tbB", Name: "b", Active: true}}},
	}}
	s := BuildSnapshot(terms, l, nil)
	if len(s.Workspaces) != 3 {
		t.Fatalf("ws: %+v", s.Workspaces)
	}
	a, b, z := s.Workspaces[0], s.Workspaces[1], s.Workspaces[2]
	if a.WorkspaceID != "spA" || a.Label != "alpha" || a.Number != 1 || a.PaneCount != 3 || a.TabCount != 2 ||
		a.AgentStatus != "blocked" || a.Focused || a.ActiveTabID != "tbA2" {
		t.Errorf("a: %+v", a)
	}
	if b.Label != "beta" || b.Number != 2 || !b.Focused || b.ActiveTabID != "tbB" {
		t.Errorf("b: %+v", b)
	}
	if z.WorkspaceID != "spZ" || z.Label != "spZ" || z.Number != 3 || z.ActiveTabID != "" {
		t.Errorf("z: %+v", z)
	}
	if len(s.Tabs) != 4 {
		t.Fatalf("tabs: %+v", s.Tabs)
	}
	t0 := s.Tabs[0]
	if t0.TabID != "tbA" || t0.Label != "one" || t0.Number != 1 || t0.PaneCount != 2 || t0.AgentStatus != "blocked" || t0.Focused {
		t.Errorf("t0: %+v", t0)
	}
	if t1 := s.Tabs[1]; t1.Number != 2 || !t1.Focused || t1.WorkspaceID != "spA" {
		t.Errorf("t1: %+v", t1)
	}
	var p1 PaneInfo
	for _, p := range s.Panes {
		if p.PaneID == "t1" {
			p1 = p
		}
	}
	if p1.TerminalID != "t1" || p1.CWD != "/fg" || p1.WorkspaceID != "spA" || p1.TabID != "tbA" || p1.AgentStatus != "blocked" {
		t.Errorf("p1: %+v", p1)
	}
}

func TestSnapshotWindowClosedUsesLabels(t *testing.T) {
	tm := term("t1", "sp1", "tb1", nil)
	tm.Labels["where"] = "api / fix login"
	s := BuildSnapshot([]Terminal{tm}, nil, nil)
	if s.Workspaces[0].Label != "api" || s.Tabs[0].Label != "fix login" {
		t.Fatalf("%+v %+v", s.Workspaces, s.Tabs)
	}
	if s.Workspaces[0].Focused || s.Workspaces[0].ActiveTabID != "" {
		t.Fatalf("%+v", s.Workspaces[0])
	}
}

func TestWhereLabelSplitsOnLast(t *testing.T) {
	tm := term("t1", "sp1", "tb1", nil)
	tm.Labels["where"] = "a / b / c"
	s := BuildSnapshot([]Terminal{tm}, nil, nil)
	if s.Workspaces[0].Label != "a / b" || s.Tabs[0].Label != "c" {
		t.Fatalf("%+v %+v", s.Workspaces, s.Tabs)
	}
	l := &Layout{Spaces: []Space{{ID: "sp1", Name: "a / b", Tabs: []LayoutTab{{ID: "tb1", Name: "named"}}}}}
	s = BuildSnapshot([]Terminal{tm}, l, nil)
	if s.Workspaces[0].Label != "a / b" || s.Tabs[0].Label != "named" {
		t.Fatalf("%+v %+v", s.Workspaces, s.Tabs)
	}
}

func TestBlockedHelpers(t *testing.T) {
	blocked := &Status{State: "blocked"}
	t1 := term("t1", "sp1", "tb1", &Status{State: "idle"})
	t8 := term("t8", "", "", nil)
	t8.Parent = sp("t1")
	t9 := term("t9", "", "", blocked)
	t9.Parent = sp("t8")
	t9.Title = "lint"
	s := BuildSnapshot([]Terminal{t1, t8, t9}, nil, nil)
	if len(s.Helpers) != 1 || s.Helpers[0] != (BlockedHelper{Address: "t9", AncestorPaneID: "t1", Name: "lint"}) {
		t.Fatalf("%+v", s.Helpers)
	}
	if s.Panes[0].AgentStatus != "idle" {
		t.Errorf("ancestor status changed")
	}
	// name wins over title
	t9n := t9
	t9n.Name = sp("nm")
	if h := BuildSnapshot([]Terminal{t1, t8, t9n}, nil, nil).Helpers; h[0].Name != "nm" {
		t.Errorf("%+v", h)
	}
	// idle helper
	t9i := t9
	t9i.Status = &Status{State: "idle"}
	if h := BuildSnapshot([]Terminal{t1, t8, t9i}, nil, nil).Helpers; len(h) != 0 {
		t.Errorf("idle: %+v", h)
	}
	// no shown ancestor
	t8x := t8
	t8x.Parent = nil
	if h := BuildSnapshot([]Terminal{t1, t8x, t9}, nil, nil).Helpers; len(h) != 0 {
		t.Errorf("orphan: %+v", h)
	}
	// cycle
	c1 := term("t10", "", "", blocked)
	c1.Parent = sp("t11")
	c2 := term("t11", "", "", nil)
	c2.Parent = sp("t10")
	if h := BuildSnapshot([]Terminal{t1, c1, c2}, nil, nil).Helpers; len(h) != 0 {
		t.Errorf("cycle: %+v", h)
	}
}

func TestSessionName(t *testing.T) {
	claude := &Status{App: "claude-code"}
	cases := []struct {
		name string
		t    Terminal
		want string
	}{
		{"named", Terminal{Title: "Quantum-Istio", Status: claude}, "Quantum-Istio"},
		{"default title", Terminal{Title: "Claude Code", Status: claude}, ""},
		{"spinner prefix", Terminal{Title: "✳ Fix login", Status: claude}, "Fix login"},
		{"braille spinner", Terminal{Title: "⠂ Fix login", Status: claude}, "Fix login"},
		{"empty", Terminal{Title: "  ", Status: claude}, ""},
		{"foreground claude", Terminal{Title: "Docs", Foreground: &Foreground{Name: "claude"}}, "Docs"},
		{"shell", Terminal{Title: "messam@qube:~"}, ""},
		{"codex", Terminal{Title: "codex task", Status: &Status{App: "codex"}}, ""},
	}
	for _, c := range cases {
		if got := sessionName(c.t, agentName(c.t, []string{"claude"})); got != c.want {
			t.Errorf("%s: got %q want %q", c.name, got, c.want)
		}
	}
}

func TestSnapshotCarriesSessionName(t *testing.T) {
	a := term("t1", "s1", "b1", &Status{App: "claude-code", State: "idle"})
	a.Title = "Quantum-Mesh"
	b := term("t2", "s1", "b1", nil)
	b.Title = "zsh"
	snap := BuildSnapshot([]Terminal{a, b}, nil, nil)
	if got := snap.Panes[0].SessionName; got != "Quantum-Mesh" {
		t.Errorf("claude pane: got %q", got)
	}
	if got := snap.Panes[1].SessionName; got != "" {
		t.Errorf("shell pane: got %q", got)
	}
}
