# Deploying the companion

```bash
cd companion
go build -o ~/.local/bin/herdr-mobiled ./cmd/herdr-mobiled

# Find your tailnet IP:
TS_IP=$(tailscale ip -4)

# Install the user service, templated with your tailnet IP:
mkdir -p ~/.config/systemd/user
sed "s/%i/$TS_IP/" deploy/herdr-mobiled.service > ~/.config/systemd/user/herdr-mobiled.service
systemctl --user daemon-reload
systemctl --user enable --now herdr-mobiled
systemctl --user status herdr-mobiled
```

Requirements: `herdr-app` 0.1.17 or newer and `herdr-core` 0.1.22 or newer. The daemon
reads terminals through `herdr-core` (`--socket`, default
`$XDG_RUNTIME_DIR/herdr-core/default.sock`) and drives the window layout through
`herdr-app` (`--herdr-app`, default `herdr-app` on `PATH`). Opening a terminal from the
phone runs `herdr-core attach` (`--hc`, default `herdr-core` on `PATH`): it starts
read-only (`--observe`) and switches to a writer on the first key you type. Typing in
the phone's terminal view resizes the desktop terminal to the phone's size while the
phone is attached; closing the view gives it back. Just viewing does not resize it.
`--agents` (default `claude,codex`) lists the agent names the phone offers.

The unit puts `~/.local/bin` on `PATH`, because the systemd user manager's default
`PATH` doesn't include it. If the binaries are installed somewhere else
(`command -v herdr-core herdr-app`), add that directory to the unit's
`Environment=PATH=` line, or pass `--hc` / `--herdr-app` with full paths. Otherwise
opening a terminal from the phone fails with `executable file not found in $PATH`.

The old herdr server (`herdr.sock`) is no longer supported by this build. To run
against it, build from commit `c14e74b`, the last commit that supports it:

```bash
git checkout c14e74b && cd companion && go build ./cmd/herdr-mobiled
```

Verify from a laptop on the tailnet:

```bash
# expects welcome + panes frames
websocat ws://$TS_IP:8787/
```
