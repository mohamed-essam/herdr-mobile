package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/mohamed-essam/herdr-mobile/companion/internal/chatbridge"
	"github.com/mohamed-essam/herdr-mobile/companion/internal/engine"
)

// defaultSocket is $XDG_RUNTIME_DIR/herdr-core/default.sock, else
// /run/user/<uid>/herdr-core/default.sock.
func defaultSocket() string {
	dir := os.Getenv("XDG_RUNTIME_DIR")
	if dir == "" {
		dir = fmt.Sprintf("/run/user/%d", os.Getuid())
	}
	return filepath.Join(dir, "herdr-core", "default.sock")
}

// parseAgents splits a comma list, trimming blanks and dropping empties.
func parseAgents(s string) []string {
	out := []string{}
	for _, a := range strings.Split(s, ",") {
		if a = strings.TrimSpace(a); a != "" {
			out = append(out, a)
		}
	}
	return out
}

// isNonLoopbackBind reports whether addr binds anything other than loopback,
// so we can warn (the v1 API is unauthenticated). Empty host and 0.0.0.0/::
// (all interfaces) count as non-loopback.
func isNonLoopbackBind(addr string) bool {
	host := addr
	if i := strings.LastIndex(addr, ":"); i >= 0 {
		host = addr[:i]
	}
	host = strings.Trim(host, "[]")
	switch host {
	case "127.0.0.1", "::1", "localhost":
		return false
	default:
		return true
	}
}

// defaultStateDir is $XDG_STATE_HOME/herdr-mobile, else
// ~/.local/state/herdr-mobile.
func defaultStateDir() string {
	if d := os.Getenv("XDG_STATE_HOME"); d != "" {
		return filepath.Join(d, "herdr-mobile")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".local", "state", "herdr-mobile")
}

func main() {
	socket := flag.String("socket", defaultSocket(), "path to the herdr-core socket")
	herdrApp := flag.String("herdr-app", "herdr-app", "herdr-app binary (window layout and structural commands)")
	hc := flag.String("hc", "herdr-core", "herdr-core binary (terminal attach)")
	agents := flag.String("agents", "claude,codex", "comma-separated agent names offered by the phone and matched against a terminal's foreground process")
	// Default to loopback: v1 has NO API auth and the API can inject terminal
	// input, so it must not be world-reachable out of the box. Bind it to your
	// Tailscale IP explicitly (the systemd unit does this) to reach it from the
	// phone over the tailnet.
	listen := flag.String("listen", "127.0.0.1:8787", "WS listen address (bind to your tailnet IP, e.g. `tailscale ip -4`, to reach it from the phone)")
	poll := flag.Duration("poll", 1500*time.Millisecond, "herdr-core poll interval")
	chatSock := flag.String("chat-socket", chatbridge.SocketPath(), "Unix socket for the herdr-chat Claude Code mod (empty disables the chat view)")
	stateDir := flag.String("state-dir", defaultStateDir(), "directory for state kept across restarts (the last rate-limit reading, the phone's push endpoint)")
	flag.Parse()

	e := engine.New(engine.Config{SocketPath: *socket, AppBin: *herdrApp, HCBin: *hc, Agents: parseAgents(*agents), ListenAddr: *listen, PollInterval: *poll, ChatSocket: *chatSock, StateDir: *stateDir})

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	if isNonLoopbackBind(*listen) {
		log.Printf("WARNING: listening on %s — the v1 API has no authentication and can send input to your terminals. Only bind to a private (e.g. Tailscale) address, never a public one.", *listen)
	}
	log.Printf("herdr-mobiled: socket=%s listen=%s chat=%s state=%s", *socket, *listen, *chatSock, *stateDir)
	if *stateDir == "" {
		log.Printf("herdr-mobiled: no state dir: limits persistence disabled")
	}
	if err := e.Run(ctx); err != nil {
		log.Fatal(err)
	}
}
