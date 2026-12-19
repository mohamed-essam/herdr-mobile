package chatbridge

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// A backgrounded session continues under a new id in a daemon process that
// does not know its pane. The old transcript's last row names the new id.
func movedHub(t *testing.T) (*Hub, string) {
	t.Helper()
	dir := t.TempDir()
	proj := filepath.Join(dir, "projects", "-home-x")
	os.MkdirAll(proj, 0o700)
	os.WriteFile(filepath.Join(proj, "old.jsonl"), []byte(
		`{"type":"user","sessionId":"old"}`+"\n"+
			`{"type":"continued-in","sessionId":"old","continuedInSessionId":"new"}`+"\n"), 0o600)
	os.WriteFile(filepath.Join(proj, "other.jsonl"), []byte(`{"type":"user","sessionId":"other"}`+"\n"), 0o600)
	h := NewHub(nil)
	h.configDir = func() string { return dir }
	return h, dir
}

func TestClaimLinksAMovedSessionToItsPane(t *testing.T) {
	h, _ := movedHub(t)
	h.Sync("t1", "old", []json.RawMessage{json.RawMessage(`{"type":"hello","sessionId":"old","cwd":"/x"}`)})
	h.Sync("t2", "other", []json.RawMessage{json.RawMessage(`{"type":"hello","sessionId":"other","cwd":"/x"}`)})

	if got := h.Claim("new"); got != "t1" {
		t.Fatalf("claim new = %q, want t1", got)
	}
	if got := h.Claim("stranger"); got != "" {
		t.Fatalf("claim stranger = %q, want none", got)
	}
}

func TestClaimRejectsBadIDs(t *testing.T) {
	h, _ := movedHub(t)
	h.Sync("t1", "old", []json.RawMessage{json.RawMessage(`{"type":"hello","sessionId":"old","cwd":"/x"}`)})
	for _, id := range []string{"", "../old", "a/b", "*"} {
		if got := h.Claim(id); got != "" {
			t.Fatalf("claim %q = %q", id, got)
		}
	}
}

// Once moved, the old session (still heartbeating from the pane's own
// process) must not take the pane back: its syncs are answered "moved" and
// change nothing, so the new session's history stays.
func TestOldSessionIsIgnoredAfterTheMove(t *testing.T) {
	h, _ := movedHub(t)
	h.Sync("t1", "old", []json.RawMessage{json.RawMessage(`{"type":"hello","sessionId":"old","cwd":"/x"}`)})
	if h.Claim("new") != "t1" {
		t.Fatal("no link")
	}
	h.Sync("t1", "new", []json.RawMessage{
		json.RawMessage(`{"type":"hello","sessionId":"new","cwd":"/x"}`),
		json.RawMessage(`{"type":"snapshot","events":[{"type":"user_text","uuid":"u1","text":"hi"}]}`),
	})
	snapshot := func() Snapshot {
		snap, _, cancel := h.Subscribe("t1", "")
		cancel()
		return snap
	}
	snap := snapshot()
	epoch := snap.Epoch

	_, resync, moved := h.SyncMoved("t1", "old", []json.RawMessage{
		json.RawMessage(`{"type":"hello","sessionId":"old","cwd":"/x"}`),
		json.RawMessage(`{"type":"snapshot","events":[]}`),
	}, nil)
	if !moved || resync {
		t.Fatalf("moved=%v resync=%v, want moved and no resync", moved, resync)
	}
	snap = snapshot()
	if snap.Epoch != epoch || len(snap.Events) != 1 {
		t.Fatalf("old session changed the pane: epoch %d→%d, %d events", epoch, snap.Epoch, len(snap.Events))
	}
	// The new session syncs on without being asked to resync.
	if _, resync, moved := h.SyncMoved("t1", "new", nil, nil); resync || moved {
		t.Fatalf("new session: resync=%v moved=%v", resync, moved)
	}
}

func TestClaimEndpoint(t *testing.T) {
	h, _ := movedHub(t)
	h.Sync("t1", "old", []json.RawMessage{json.RawMessage(`{"type":"hello","sessionId":"old","cwd":"/x"}`)})
	_, c := serve(t, h)
	post := func(path, body string) map[string]any {
		res, err := c.Post("http://chat"+path, "application/json", bytes.NewBufferString(body))
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var m map[string]any
		json.NewDecoder(res.Body).Decode(&m)
		return m
	}
	if m := post("/claim", `{"sessionId":"new"}`); m["paneId"] != "t1" {
		t.Fatalf("claim: %v", m)
	}
	if m := post("/claim", `{"sessionId":"nope"}`); m["paneId"] != "" {
		t.Fatalf("claim nope: %v", m)
	}
	if m := post("/sync", `{"paneId":"t1","sessionId":"old","events":[]}`); m["moved"] != true {
		t.Fatalf("old sync: %v", m)
	}
}
