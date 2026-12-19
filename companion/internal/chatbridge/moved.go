package chatbridge

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"regexp"
)

// A Claude Code session sent to the background continues under a new session
// id in a daemon process. That process inherits the environment of whatever
// started the daemon, so its terminal id names the wrong pane, if any. The
// session it continues ends its transcript with a row
// {"type":"continued-in","continuedInSessionId":<new id>}; Claim follows that
// link back to the pane the old session synced from.

// sessionIDRe is a plain session id (a transcript file's name).
var sessionIDRe = regexp.MustCompile(`^[A-Za-z0-9-]{1,128}$`)

// tailBytes is how much of a transcript's end Claim reads: the continued-in
// row is among the last few.
const tailBytes = 64 << 10

// claudeConfigDir is CLAUDE_CONFIG_DIR, else ~/.claude ("" when unknown).
func claudeConfigDir() string {
	if d := os.Getenv("CLAUDE_CONFIG_DIR"); d != "" {
		return d
	}
	if home, err := os.UserHomeDir(); err == nil {
		return filepath.Join(home, ".claude")
	}
	return ""
}

// Claim returns the pane whose session continued in sessionID, or "" when
// none did. It links them: the old session's later syncs are answered
// "moved" (see SyncMoved), so the pane's own process, which still holds the
// old id, cannot take the pane back.
func (h *Hub) Claim(sessionID string) string {
	if !sessionIDRe.MatchString(sessionID) {
		return ""
	}
	h.mu.Lock()
	cands := map[string]string{} // old session id -> pane
	for id, p := range h.panes {
		if p.sessionID != "" && p.sessionID != sessionID && sessionIDRe.MatchString(p.sessionID) {
			cands[p.sessionID] = id
		}
	}
	h.mu.Unlock()
	dir := h.configDir()
	if dir == "" {
		return ""
	}
	for old, paneID := range cands {
		if continuedIn(dir, old) != sessionID {
			continue
		}
		h.mu.Lock()
		p := h.panes[paneID]
		ok := p != nil && p.sessionID == old
		if ok {
			if p.movedFrom == nil {
				p.movedFrom = map[string]bool{}
			}
			p.movedFrom[old] = true
		}
		h.mu.Unlock()
		if ok {
			return paneID
		}
	}
	return ""
}

// continuedIn reads the end of session old's transcript and returns the id
// its continued-in row names ("" when there is none).
func continuedIn(dir, old string) string {
	paths, _ := filepath.Glob(filepath.Join(dir, "projects", "*", old+".jsonl"))
	for _, path := range paths {
		if next := continuedInFile(path); next != "" {
			return next
		}
	}
	return ""
}

func continuedInFile(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	if fi, err := f.Stat(); err == nil && fi.Size() > tailBytes {
		if _, err := f.Seek(-tailBytes, io.SeekEnd); err != nil {
			return ""
		}
	}
	b, err := io.ReadAll(io.LimitReader(f, tailBytes))
	if err != nil {
		return ""
	}
	lines := bytes.Split(b, []byte("\n"))
	for i := len(lines) - 1; i >= 0; i-- {
		if !bytes.Contains(lines[i], []byte(`"continued-in"`)) {
			continue
		}
		var row struct {
			Type string `json:"type"`
			Next string `json:"continuedInSessionId"`
		}
		if json.Unmarshal(lines[i], &row) == nil && row.Type == "continued-in" {
			return row.Next
		}
	}
	return ""
}

// moved reports whether sessionID moved off the pane.
func (h *Hub) moved(paneID, sessionID string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	p := h.panes[paneID]
	return p != nil && sessionID != "" && p.movedFrom[sessionID]
}
