package engine

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/mohamed-essam/herdr-mobile/companion/internal/herdr"
	"github.com/mohamed-essam/herdr-mobile/companion/internal/state"
)

func paneByID(t *testing.T, e *Engine, id string) state.Pane {
	t.Helper()
	for _, p := range e.store.Snapshot() {
		if p.PaneID == id {
			return p
		}
	}
	t.Fatalf("pane %s not in store", id)
	return state.Pane{}
}

func TestChatSummaryFlowsIntoPaneStateAndSurvivesPoll(t *testing.T) {
	f := newFakeHerdr(t)
	f.SetPanes([]herdr.PaneInfo{{PaneID: "t1", WorkspaceID: "w6", Agent: "claude", AgentStatus: "working"}})
	e := newEngine(f, Config{})
	e.pollOnce(context.Background())

	e.hub.Sync("t1", "s", []json.RawMessage{
		json.RawMessage(`{"type":"hello","sessionId":"s"}`),
		json.RawMessage(`{"type":"tool_use","uuid":"t","toolUseId":"t","tool":"Bash","summary":"npm run build","ts":5}`),
		json.RawMessage(`{"type":"question","uuid":"q","toolUseId":"q","questions":[{"question":"Layout?"}],"ts":6}`),
	})
	p := paneByID(t, e, "t1")
	if !p.Chat || p.Activity == nil || p.Activity.Kind != "question" || p.Activity.Text != "Layout?" || p.Ask == nil || p.Ask.ToolUseID != "q" {
		t.Fatalf("pane = %+v act=%+v ask=%+v", p, p.Activity, p.Ask)
	}

	e.pollOnce(context.Background()) // herdr's refresh must keep the summary
	if p := paneByID(t, e, "t1"); p.Activity == nil || p.Ask == nil {
		t.Fatalf("poll wiped the summary: %+v", p)
	}

	e.hub.Sync("t1", "s", []json.RawMessage{json.RawMessage(`{"type":"tool_result","toolUseId":"q","isError":false,"preview":"ok"}`)})
	if p := paneByID(t, e, "t1"); p.Ask != nil || p.Activity == nil {
		t.Fatalf("answered question still asked: %+v", p)
	}
}
