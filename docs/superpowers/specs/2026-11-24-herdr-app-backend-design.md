# herdr-mobiled on herdr-app / herdr-core — design

Date: 2026-11-24. Status: draft for approval.

## Intent

This machine (qube) moved from the herdr TUI (`herdr server`, 0.7.1) to the
new herdr desktop app: `herdr-app` (0.1.17, the window: spaces > tabs > panes)
on top of `herdr-core` / `hc` (0.1.22, the terminals and their status). The old
server will be killed here. herdr-mobiled must keep working on qube against the
new stack, with the phone app unchanged.

elite (second host) stays on the old herdr and keeps running its current,
already-deployed herdr-mobiled build. So this branch **replaces** the old backend;
there is no dual support and no runtime switch.

## Goals

- Dashboard on the phone shows qube's spaces/tabs/terminals with live agent
  status (idle / working / blocked / done), as today.
- Blocked → push notification, as today.
- Quick reply (send text, send keys), read screen, terminal view, chat view,
  rename / close / create / split — all keep working.
- Phone protocol unchanged (Android app needs no update for this).

## Non-goals

- Exposing hc-only facts (status `error`, `kind: permission|question`,
  status `msg`/`title`, sub-agent `records`, remote machines) to the phone.
  Possible follow-up with a protocol bump.
- Supporting the old herdr socket in this build.
- Remote machines (`hc machine`, spaces with `machine` set): out of scope;
  their terminals may appear but nothing is promised for them.

## Anti-goals

- The companion must never resize or steal the person's desktop terminal just
  because the phone is looking (the old `mobile_width_threshold` focus storm).
- Must not spam the hc / herdr-app sockets (the app runs on a laptop).
- Must not type into a terminal while the person is mid-draft on the desktop,
  except when the phone user is explicitly answering a blocked prompt.

## Approaches considered

1. **Adapter inside the companion (chosen).** Rewrite `internal/herdr` to talk
   to hc's socket (JSON-RPC) for terminals + status, and the `herdr-app` CLI for
   window structure; map onto the existing `PaneInfo` / `WorkspaceInfo` /
   `TabInfo` shapes so `engine`, `state`, `wsserver`, `proto` barely change.
   Cheapest; phone keeps working against both hosts.
2. Native model + new phone protocol (spaces/terminals, richer status), with
   Android changes. Richer, but two-sided work and breaks app↔elite parity.
3. Shell out to `hc ls` / `herdr-app ls` and poll everything. Fastest to write,
   loses live events (slower notifications, more CPU). Strictly worse than 1.

The user picked 1.

## How the new stack works (facts found on qube)

- **hc socket**: `$HC_TERMINAL_SOCKET`, here `/run/user/1000/herdr-core/default.sock`.
  JSON-RPC 2.0, one message per line, no `hello` needed for line mode
  (`hello {framed:true}` switches to framed mode, needed for `terminal.attach`).
  Full schema: `hc schema` (OpenRPC). Errors carry `data.kind`.
- **Terminals** are addressed `t7` (stable for the life of the core). A terminal
  record has `address, argv, cwd, foreground{argv,cwd,name,pid}, labels, name,
  title, state (live|finished), status{app,state,kind?,msg?,title?}, records,
  reported, turn, cols, rows, ...`.
- **Window membership is in labels**: `herdr.space=<sp…>`, `herdr.tab=<tb…>`,
  `where="<space name> / <tab name>"`. Unlabeled terminals are hidden workers.
- **Status** is the program's own OSC 7501 word: `idle, working, done, blocked,
  error`; `status.app` names the program (`claude-code`). `null` = never said.
- **`events.subscribe {}`** returns a snapshot of all terminals + `seq`, then
  every change (created, lost, restarted, finished, removed, status, turn,
  title, labels, …) on the same connection. One connection covers everything.
- **send/keys**: `terminal.send` pastes + Enter after the person's draft settles
  (≤60 s) or ~3 s of quiet, and **refuses when the program is blocked** unless
  `force: true`. `terminal.keys` presses named keys after ~3 s of quiet.
- **read**: `terminal.read {terminal, lines}` → screen + history text.
- **attach**: `hc attach <t> [--observe] [--history N]` (ctrl+\ detaches);
  socket-level `terminal.attach` on a framed connection.
- **Window structure**: `herdr-app ls` (JSON: spaces[] > tabs[] > terminals[]
  with `terminal`, `pane`, `status`, `app`, `name`; plus `active` flags) and
  `herdr-app do <cmd> '<json>'` for `space.new/close/rename`, `tab.new/close/
  rename`, `pane.split/close/rename`, `terminal.open`, `agent.focus`, …
  (`herdr-app commands` lists all). The app's socket protocol
  (`~/.config/herdr-app/herdr-app.sock`) is undocumented; the CLI is the API.
- The herdr-chat mod currently keys sessions by `HERDR_PANE_ID`, which hc
  terminals don't set; they set `HC_TERMINAL_ID=t13` and
  `HC_TERMINAL_SOCKET`. So the chat view is broken on qube today.

## Design

### Identity mapping

| Phone protocol | Old herdr | New |
|---|---|---|
| workspace id / label | `workspace_id` / label | space `id` (`sp…`) / `name` |
| tab id / label | `tab_id` / label | tab `id` (`tb…`) / `name` |
| pane id | `w6:p1` | **terminal address `t7`** |
| terminal id | `terminal_id` | same `t7` |
| agent | `agent` (`claude`) | `status.app` mapped: `claude-code`→`claude`, `codex`→`codex`, else the app word; fallback `foreground.name` when it is a known agent; else empty |
| agent_status | idle/working/blocked/done/unknown | `status.state`: idle/working/blocked pass through; `done` → `idle` when label `herdr.seen` == `turn` (seen on the desktop, matching what `herdr-app ls` shows), else `done`; `error`→`blocked` (needs a human); `null`→`unknown` (or empty when no agent) |

*Builder-check call (mine):* the seen rule is derived from hc, not taken from
`herdr-app ls`, so status stays live and works without the window. The phone
never writes `herdr.seen` (opening a pane on the phone does not mark it seen),
as today.

Pane id = terminal address because everything the companion does to a pane
(read, send, keys, attach, chat) is a terminal operation, and the chat mod can
learn its own `HC_TERMINAL_ID` without asking anyone. App pane ids (`p…`) are
kept internally (from `herdr-app ls`) only to call `pane.split/close/rename`.

Only terminals with a `herdr.space` label are shown (the window's own view).
Finished terminals are dropped from the pane list.

**Window closed (user decision 1a).** hc alone must drive the dashboard and
blocked pushes. When `herdr-app ls` fails (window not open), keep serving
panes from the hc table; space/tab ids come from the `herdr.space` /
`herdr.tab` labels and names from the `where="<space> / <tab>"` label (split on
the last ` / `; keep the last good names from `ls` when known, they win).
Create / split / rename / close / start-agent return an error
`window_not_open`. The fake `herdr-app` in tests must cover "not running".

**Hidden helpers (user decision 2a).** A live terminal with no `herdr.space`
label but with a `parent` chain reaching a shown terminal is not listed, but
its `blocked` (or `error`) status raises a push attributed to that ancestor's
pane id, with the helper's name (`name`, else `title`, else address) in the
push text. Tapping opens the ancestor pane. The ancestor's own status is not
changed by it. Helpers with no shown ancestor are ignored.

### Components

- **`internal/herdr` (rewritten, package name kept)**
  - `hcClient`: line-mode JSON-RPC 2.0 over the hc socket; one request per
    connection like today's `Call`, plus one long-lived `events.subscribe`
    connection that keeps an in-memory terminal table (snapshot, then apply
    events by `seq`; on disconnect or a `seq` gap, resubscribe for a fresh
    snapshot, with backoff).
  - `appClient`: runs `herdr-app ls` / `herdr-app do` (exec, timeout, JSON
    parse, `{error}` → Go error). `ls` is polled at the engine's interval
    (1.5 s default) **only while the hc table changed or every N s** to refresh
    space/tab names and pane ids — builder picks N (suggest 5 s) and may cache.
  - The public `Client` keeps today's method set (`ListPanes`, `ListWorkspaces`,
    `ListTabs`, `ReadPane`, `SendText`, `SendKeys`, `Rename*`, `Close*`,
    `Create*`, `SplitPane`, `StartAgent`, `Subscribe`, …) and builds the old
    `PaneInfo` / `WorkspaceInfo` / `TabInfo` values from hc table + app `ls`.
    Workspace/tab `agent_status` is the aggregate the old herdr computed:
    blocked > working > done > idle.
- **Method mapping**
  - `ReadPane(p, source, lines)` → `terminal.read {terminal:p, lines}`.
  - `SendText(p, text)` → `terminal.send {terminal:p, text, force: <status==blocked>}`.
    Rationale: the phone user is explicitly answering; outside blocked, keep
    hc's draft protection.
  - `SendKeys(p, keys)` → `terminal.keys {terminal:p, keys:[…]}`; translate the
    old key-string syntax to hc key names (builder: inventory what the phone
    sends; `hc keys --help` has the names).
  - `Rename/Close/Create/Split` → `herdr-app do space.*/tab.*/pane.*` with ids
    from the last `ls`; created ids come back as `{pane, terminal}`.
    Pass `focus:false` where supported (`space.new`, `tab.new`; `pane.split`
    and `terminal.open` don't take it — `pane.split` takes an explicit pane)
    so phone actions don't yank the desktop window. `space.close` /
    `tab.close` take `confirmed:true` so the desktop doesn't pop a dialog.
  - `StartAgent(name, argv, ws, tab, split)` → `herdr-app do tab.new` /
    `pane.split` / `terminal.open` with `argv`.
  - `Subscribe(pane, "pane.agent_status_changed")` → served from the single hc
    event stream (fan out per pane); engine's per-pane subscription loop can
    stay or be simplified to one stream — builder's call.
- **Features without an equivalent** (phone shows them hidden / empty):
  - `ListWorktrees` → empty list; `WorkspaceInfo.Worktree` nil. (Possible later:
    derive from `git worktree list` in the space folder.)
  - `MovePane` → error `unsupported` (only `pane.swap` within a tab, `tab.move`
    exist). Builder: check the phone handles the error gracefully.
  - `ListAgentNames` → fixed list from a companion flag
    `--agents claude,codex,…` (default `claude,codex`), since hc has no
    configured templates here.
- **Terminal view (`wsserver` attach)**: argv becomes
  `hc attach <t>` (resolve `herdr-core`/`hc` binary on PATH) in the existing
  PTY. **Open risk:** whether a non-`--observe` attach resizes the shared
  terminal to the phone's size. Builder must verify on qube first; if it
  resizes, default to `--observe` for viewing and only drop it while the
  phone is typing, or use socket `terminal.attach` with `display`/`resized`
  options. The anti-goal above decides.
- **hello / version**: companion's `herdrVer`/`herdrProt` filled from
  `server.status.version` and hc protocol generation (1).
- **Flags**: `--socket` now defaults to `$HC_TERMINAL_SOCKET`, else
  `$XDG_RUNTIME_DIR/herdr-core/default.sock`. New `--herdr-app` (path to the
  CLI, default from PATH) and `--agents`. systemd unit: PATH must include
  `~/.local/bin` (it already does since the elite fix).
- **herdr-chat mod** (`mod/herdr-chat/hooks/register.ts`): pane id =
  `HC_TERMINAL_ID`, falling back to `HERDR_PANE_ID` (keeps the mod working on
  elite, since the mod is shared). The bg-session guard from c14e74b stays.
  Mod tests updated. herdr-hermes: same one-line fallback in `__init__.py`
  (cheap; it is not used on qube).
- **fake-companion / goldens**: recorder and scenario types follow the
  interface; the frame goldens must not change (protocol unchanged). If they
  change, that is a bug.

### Testing

- Unit: a fake hc socket (snapshot + scripted events, method recorder) and a
  fake `herdr-app` script, replacing `fakeherdr_test.go`. Cover mapping
  (labels → space/tab, status words, app → agent, hidden/finished terminals),
  resubscribe on gap, send-force-when-blocked, key translation.
- Existing engine/wsserver/state/chatbridge/proto tests keep passing.
- Live on qube, after killing the old server: phone dashboard, a blocked Claude
  → push, quick reply unblocks it, read screen, terminal view (check the
  desktop pane is not resized), chat view, rename/close/create a tab.
- Deploy: build, back up `~/.local/bin/herdr-mobiled` as
  `herdr-mobiled.bak-pre-herdr-app`, swap, `systemctl --user restart
  herdr-mobiled`. elite untouched.

## Left to the builder

- `ls` refresh cadence and caching; one stream vs per-pane fan-out in engine.
- Exact key-name translation table.
- Attach resize mitigation, per the open risk above.
- Whether `done` should still notify like today (keep current behavior).
