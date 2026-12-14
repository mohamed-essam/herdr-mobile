package herdr

import (
	"sort"
	"strconv"
	"strings"
	"unicode"
)

func paneStatus(t Terminal) string {
	if t.Status == nil {
		return "unknown"
	}
	switch t.Status.State {
	case "done":
		if t.Labels["herdr.seen"] == strconv.Itoa(t.Turn) {
			return "idle"
		}
		return "done"
	case "error":
		return "blocked"
	case "":
		return "unknown"
	}
	return t.Status.State
}

func agentName(t Terminal, agents []string) string {
	if t.Status != nil && t.Status.App != "" {
		if t.Status.App == "claude-code" {
			return "claude"
		}
		return t.Status.App
	}
	if t.Foreground != nil {
		for _, a := range agents {
			if a == t.Foreground.Name {
				return a
			}
		}
	}
	return ""
}

// sessionName is a Claude pane's session name: Claude Code puts it in the
// terminal title. An unnamed session's title is "Claude Code", which gives
// "". A leading spinner glyph (✳, braille) is dropped. Other agents give "".
func sessionName(t Terminal, agent string) string {
	if agent != "claude" {
		return ""
	}
	name := strings.TrimSpace(strings.TrimLeftFunc(t.Title, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsSymbol(r) || (r >= 0x2800 && r <= 0x28FF) ||
			strings.ContainsRune("✳✶✻✽✢·*", r)
	}))
	if name == "Claude Code" {
		return ""
	}
	return name
}

func statusRank(s string) int {
	switch s {
	case "blocked":
		return 4
	case "working":
		return 3
	case "done":
		return 2
	case "idle":
		return 1
	}
	return 0
}

func rollup(cur, s string) string {
	if cur == "" || statusRank(s) > statusRank(cur) {
		return s
	}
	return cur
}

func addrNum(a string) int {
	n, err := strconv.Atoi(strings.TrimPrefix(a, "t"))
	if err != nil {
		return 1 << 30
	}
	return n
}

// splitWhere splits "space / tab" on the last " / ".
func splitWhere(w string) (string, string, bool) {
	i := strings.LastIndex(w, " / ")
	if i < 0 {
		return "", "", false
	}
	return w[:i], w[i+3:], true
}

// BuildSnapshot maps hc terminals plus the last good app layout (nil if none)
// to the phone's panes, workspaces and tabs.
func BuildSnapshot(terms []Terminal, layout *Layout, agents []string) Snapshot {
	sorted := append([]Terminal(nil), terms...)
	sort.SliceStable(sorted, func(i, j int) bool { return addrNum(sorted[i].Address) < addrNum(sorted[j].Address) })

	var snap Snapshot
	byAddr := map[string]Terminal{}
	for _, t := range sorted {
		byAddr[t.Address] = t
	}
	shown := func(t Terminal) bool { return t.State == "live" && t.Labels["herdr.space"] != "" }

	type tabAgg struct {
		ws, label, status string
		count             int
	}
	type wsAgg struct {
		label, status string
		panes         int
		tabs          []string
	}
	tabs := map[string]*tabAgg{}
	wss := map[string]*wsAgg{}
	var wsSeen, tabSeen []string // first-seen (lowest address) order

	for _, t := range sorted {
		if !shown(t) {
			continue
		}
		sid, tid := t.Labels["herdr.space"], t.Labels["herdr.tab"]
		st := paneStatus(t)
		cwd := t.CWD
		if t.Foreground != nil && t.Foreground.CWD != "" {
			cwd = t.Foreground.CWD
		}
		agent := agentName(t, agents)
		snap.Panes = append(snap.Panes, PaneInfo{
			PaneID: t.Address, WorkspaceID: sid, TabID: tid, CWD: cwd,
			Agent: agent, AgentStatus: st, TerminalID: t.Address,
			SessionName: sessionName(t, agent),
		})
		w, ok := wss[sid]
		if !ok {
			w = &wsAgg{}
			wss[sid] = w
			wsSeen = append(wsSeen, sid)
			w.label = sid
			if sp, _, ok := splitWhere(t.Labels["where"]); ok {
				w.label = sp
			}
		}
		w.panes++
		w.status = rollup(w.status, st)
		tb, ok := tabs[tid]
		if !ok {
			tb = &tabAgg{ws: sid, label: tid}
			tabs[tid] = tb
			tabSeen = append(tabSeen, tid)
			w.tabs = append(w.tabs, tid)
			if _, tl, ok := splitWhere(t.Labels["where"]); ok {
				tb.label = tl
			}
		}
		tb.count++
		tb.status = rollup(tb.status, st)
	}

	// Ordering and names: layout first, then unknown ids in first-seen order.
	type tabInfoL struct {
		name   string
		active bool
	}
	spaceL := map[string]Space{}
	tabL := map[string]tabInfoL{}
	var wsOrder []string
	tabOrder := map[string][]string{}
	inWS := map[string]bool{}
	if layout != nil {
		for _, s := range layout.Spaces {
			spaceL[s.ID] = s
			if _, ok := wss[s.ID]; ok && !inWS[s.ID] {
				inWS[s.ID] = true
				wsOrder = append(wsOrder, s.ID)
			}
			for _, tb := range s.Tabs {
				tabL[tb.ID] = tabInfoL{tb.Name, tb.Active}
				if a, ok := tabs[tb.ID]; ok && a.ws == s.ID {
					tabOrder[s.ID] = append(tabOrder[s.ID], tb.ID)
				}
			}
		}
	}
	for _, id := range wsSeen {
		if !inWS[id] {
			wsOrder = append(wsOrder, id)
		}
	}
	for _, id := range tabSeen {
		a := tabs[id]
		found := false
		for _, x := range tabOrder[a.ws] {
			if x == id {
				found = true
			}
		}
		if !found {
			tabOrder[a.ws] = append(tabOrder[a.ws], id)
		}
	}

	for i, id := range wsOrder {
		w := wss[id]
		label, focused, active := w.label, false, ""
		if s, ok := spaceL[id]; ok {
			label, focused = s.Name, s.Active
			for _, tb := range s.Tabs {
				if tb.Active {
					active = tb.ID
				}
			}
		}
		snap.Workspaces = append(snap.Workspaces, WorkspaceInfo{
			WorkspaceID: id, Label: label, Number: i + 1, ActiveTabID: active,
			AgentStatus: w.status, Focused: focused, PaneCount: w.panes, TabCount: len(w.tabs),
		})
		for j, tid := range tabOrder[id] {
			a := tabs[tid]
			tl, hasL := tabL[tid]
			tlabel := a.label
			if hasL {
				tlabel = tl.name
			}
			snap.Tabs = append(snap.Tabs, TabInfo{
				TabID: tid, Label: tlabel, Number: j + 1, WorkspaceID: id,
				AgentStatus: a.status, Focused: hasL && tl.active, PaneCount: a.count,
			})
		}
	}

	// Blocked helpers: live, unspaced, blocked/error, with a shown ancestor.
	for _, t := range sorted {
		if t.State != "live" || t.Labels["herdr.space"] != "" || t.Status == nil {
			continue
		}
		if t.Status.State != "blocked" && t.Status.State != "error" {
			continue
		}
		anc := ""
		seen := map[string]bool{t.Address: true}
		for cur := t; cur.Parent != nil; {
			p, ok := byAddr[*cur.Parent]
			if !ok || seen[p.Address] {
				break
			}
			seen[p.Address] = true
			if p.Labels["herdr.space"] != "" {
				if shown(p) {
					anc = p.Address
				}
				break
			}
			cur = p
		}
		if anc == "" {
			continue
		}
		name := t.Title
		if t.Name != nil && *t.Name != "" {
			name = *t.Name
		}
		if name == "" {
			name = t.Address
		}
		snap.Helpers = append(snap.Helpers, BlockedHelper{Address: t.Address, AncestorPaneID: anc, Name: name})
	}
	return snap
}
