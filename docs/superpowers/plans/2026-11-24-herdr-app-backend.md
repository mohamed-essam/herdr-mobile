# herdr-mobiled on herdr-app / herdr-core Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** herdr-mobiled drives herdr-core (`hc`) + herdr-app instead of the old herdr server, with the phone protocol unchanged.

**Architecture:** `companion/internal/herdr` is rewritten behind the same public `Client` method set: an hc JSON-RPC 2.0 client (terminals, status, an event stream used only as a poll trigger), a `herdr-app` CLI wrapper (window layout and structural commands), and a pure mapping layer that turns hc terminals + the last good layout into the existing `PaneInfo` / `WorkspaceInfo` / `TabInfo` values. The engine polls one `Snapshot` per tick (like today's `pane.list` poll) and is poked by hc events. The chat mod and the Hermes plugin learn their pane id from `HC_TERMINAL_ID`.

**Tech Stack:** Go (companion), TypeScript (Claude Code mod, `bun test`), Python (herdr-hermes, `pytest`).

**Spec:** `docs/superpowers/specs/2026-11-24-herdr-app-backend-design.md`

## Global Constraints

- Phone protocol unchanged: `go test ./internal/proto/...` goldens must pass **without regeneration**. A golden diff is a bug.
- No support for the old herdr socket in this build.
- Pane id = hc terminal address (`t7`); terminal id = the same address.
- Only live terminals with a `herdr.space` label are panes. Finished terminals are dropped.
- Status mapping: `idle`/`working`/`blocked` pass through; `done` → `idle` when label `herdr.seen` equals `turn` (as decimal string), else `done`; `error` → `blocked`; `status == null` → `unknown`.
- Agent: `status.app` `claude-code` → `claude`, other non-empty app words pass through; else `foreground.name` if it is in the `--agents` list; else `""`.
- Workspace/tab `agent_status` rollup: blocked > working > done > idle.
- The companion never writes `herdr.seen` or any label.
- `space.new` / `tab.new` get `focus:false`; `space.close` / `tab.close` get `confirmed:true`; `pane.split` always gets an explicit `pane`.
- Window closed (`herdr-app ls` fails): panes, status and pushes keep working from hc; structural commands fail with code `window_not_open`.
- Blocked helper (live, no `herdr.space`, `parent` chain reaches a shown terminal, status `blocked` or `error`): one push per blocked episode, attributed to the ancestor pane, body names the helper (`name`, else `title`, else address). The ancestor's status is unchanged.
- `ListWorktrees` → empty; `MovePane` → error code `unsupported`; `ListAgentNames` → the `--agents` flag (default `claude,codex`).
- hc socket default: `$XDG_RUNTIME_DIR/herdr-core/default.sock`, else `/run/user/<uid>/herdr-core/default.sock`. Binaries default to `herdr-core` and `herdr-app` on PATH.
- The chat mod and Hermes plugin read `HC_TERMINAL_ID`, falling back to `HERDR_PANE_ID`.
- Never stop, restart, or signal the person's herdr-app, herdr-core, or old herdr server. Live tests use throwaway terminals you created and remove.

## Review Focus

1. **Window closes while the companion runs** — panes keep their space/tab names (last good layout, else the `where` label) and status; pushes still fire; rename/close/create answer `window_not_open`. Test: Task 3 `TestSnapshotWindowClosedUsesLabels`, Task 4 `TestStructuralWindowNotOpen`.
2. **Space or tab name containing " / "** — the last good layout name wins; without one, `where` splits on the **last** " / ". Test: Task 3 `TestWhereLabelSplitsOnLast`.
3. **herdr-core restarts (update, `hc server restart`)** — the event watcher reconnects with backoff and the engine keeps the last store until the next good poll. Test: Task 1 `TestWatchReconnects`.
4. **Phone replies while the person has a draft on the desktop** — `terminal.send` may hold for up to 60 s; the send must not fail with a context timeout first. Test: Task 4 `TestSendTextTimeoutBudget` (asserts the ctx passed to hc has ≥ 75 s), plus raising wsserver's send_text/send_keys deadline if it is shorter.
5. **A helper stays blocked across many polls** — exactly one push; a new push only after it leaves `blocked` and re-enters. Test: Task 5 `TestHelperBlockedPushesOnce`.

---

### Task 0: Spike — does `hc attach` resize the shared terminal?

Throwaway; no code kept. Decides the attach argv used in Task 6.

- [ ] **Step 1:** `herdr-core run --bg --name attach-probe bash` (unlabeled, so the window does not show it). Note its address `tX` and `cols/rows` from `herdr-core get tX --json`.
- [ ] **Step 2:** In a pty of 60x20 (`script -qc "stty cols 60 rows 20; timeout 3 herdr-core attach tX" /dev/null`), then `herdr-core get tX --json` again. Repeat with `--observe`.
- [ ] **Step 3:** `herdr-core kill tX && herdr-core rm tX`.
- [x] **Step 4:** Record the result in the plan's Task 6 note: if the plain attach changed cols/rows, Task 6 uses `--observe` by default; otherwise plain attach. Either way pass `--history 1000`.

**Result (2026-11-24, run by the controller on t16/t17):** `--observe` at 60x20 left the terminal at 200x120. A plain attach at 60x20 resized it to 60x20, and it **stayed** 60x20 after detaching. Also, when the attach's stdin hit EOF (`script` with no tty), the EOF went to the program as ctrl+D and bash exited. So Task 6 attaches with `--observe` by default (spec: "default to `--observe` for viewing and only drop it while the phone is typing"), and closing the phone's terminal view must never forward EOF/ctrl+D to the program.

### Task 1: hc JSON-RPC client and event watcher

**Files:**
- Create: `companion/internal/herdr/hc.go`, `companion/internal/herdr/hc_test.go`, `companion/internal/herdr/fakehc_test.go`
- Delete: `companion/internal/herdr/fakeherdr_test.go`, `subscribe_test.go`, `types_test.go`, `client_test.go` (old-protocol tests; replaced across Tasks 1–4)

**Interfaces:**
- Produces:
  - `type Terminal struct { Address string; Name *string; Title string; State string; Parent *string; Labels map[string]string; Status *Status; Turn int; CWD string; Foreground *Foreground }` (JSON tags as in `hc schema`: `address,name,title,state,parent,labels,status,turn,cwd,foreground`)
  - `type Status struct { App, State, Kind, Msg, Title string }`; `type Foreground struct { Name, CWD string }`
  - `type HC struct{...}`; `func NewHC(socketPath string) *HC`
  - `func (h *HC) Call(ctx context.Context, method string, params any) (json.RawMessage, error)` — JSON-RPC 2.0, one connection per call, newline framed; an error reply becomes `*RPCError{Code: error.data.kind (else "rpc_error"), Message: error.message}`.
  - `func (h *HC) List(ctx context.Context) ([]Terminal, error)` — `terminal.list {}` (live only). Check the result envelope with `herdr-core ls --json`.
  - `func (h *HC) Version(ctx context.Context) (string, error)` — `server.status` → `version`.
  - `func (h *HC) Watch(ctx context.Context) <-chan struct{}` — one `events.subscribe {}` connection; skip the first (id-bearing) reply; every later line sends a non-blocking poke (heartbeats included is fine). On EOF/error: poke once, redial with backoff 1 s doubling to 30 s, reset after a successful subscribe. Channel cap 1, closed when ctx ends.
- `RPCError` stays in `types.go` (keep the struct, drop old result types as they become unused).

- [ ] **Step 1: Write the fake and failing tests.** `fakehc_test.go`: a unix-socket server with a scripted method→result map, a call recorder, and `pushEvent()` / `dropSubscribers()`. Tests:
  - `TestCallJSONRPC`: request has `"jsonrpc":"2.0"`, numeric/string `id`, `method`, `params:{}` when nil; result returned.
  - `TestCallErrorKind`: reply `{"error":{"code":-32000,"message":"not_found","data":{"kind":"not_found"}}}` → `errors.As(*RPCError)` with `Code=="not_found"`.
  - `TestListDecodes`: a captured `terminal.list` reply with one labeled claude terminal → `Address=="t1"`, `Labels["herdr.space"]`, `Status.App=="claude-code"`, `Turn==5`.
  - `TestWatchPokesOnEvent`: after subscribe, `pushEvent()` → a value on the channel within 1 s.
  - `TestWatchReconnects`: `dropSubscribers()` → poke, then a second `events.subscribe` call recorded within 3 s (inject a short backoff via an unexported field).
- [ ] **Step 2:** `cd companion && go test ./internal/herdr/ -run 'TestCall|TestList|TestWatch'` — FAIL (undefined).
- [ ] **Step 3:** Implement `hc.go`.
- [ ] **Step 4:** Same command — PASS.
- [ ] **Step 5:** Commit `feat(companion): hc JSON-RPC client and event watcher`.

### Task 2: herdr-app CLI wrapper

**Files:**
- Create: `companion/internal/herdr/app.go`, `companion/internal/herdr/app_test.go`, `companion/internal/herdr/testdata/fake-herdr-app` (sh script)

**Interfaces:**
- Produces:
  - `type Layout struct { Spaces []Space }`; `type Space struct { ID, Name, Folder string; Active bool; Tabs []LayoutTab }`; `type LayoutTab struct { ID, Name string; Active bool; Terminals []LayoutTerm }`; `type LayoutTerm struct { Terminal, Pane string }` (JSON from `herdr-app ls`: `spaces[].{id,name,folder,active,tabs[].{id,name,active,terminals[].{terminal,pane}}}`).
  - `var ErrWindowNotOpen = &RPCError{Code: "window_not_open", Message: "the herdr-app window is not open"}`
  - `type App struct{...}`; `func NewApp(bin string) *App`
  - `func (a *App) Ls(ctx context.Context) (*Layout, error)` — any exec failure, non-zero exit, or `{"error":…}` → `ErrWindowNotOpen` (wrapped detail in logs only). Timeout 5 s.
  - `func (a *App) Do(ctx context.Context, cmd string, args map[string]any) (DoResult, error)` — runs `herdr-app do <cmd> '<json>'`; `type DoResult struct { Pane, Terminal string }`; `{"error":"…"}` → `&RPCError{Code: "app_error", Message: …}`. Timeout 10 s.
- The fake script reads `$FAKE_APP_MODE` (`ok` | `closed` | `error`), prints a fixture for `ls`, echoes `{"pane":"pN","terminal":"tN"}` for `do`, and appends its argv to `$FAKE_APP_LOG`.

- [ ] **Step 1: Failing tests:** `TestLsParses` (fixture with 1 space, 2 tabs, terminal `t1`→pane `pA`), `TestLsWindowClosed` (mode `closed`, exit 1 → `errors.Is(err, ErrWindowNotOpen)`), `TestDoPassesJSON` (log shows `do tab.new {"focus":false,"space":"sp1"}`, result `Terminal=="tN"`), `TestDoError` (mode `error` → `RPCError.Code=="app_error"`).
- [ ] **Step 2:** `go test ./internal/herdr/ -run 'TestLs|TestDo'` — FAIL.
- [ ] **Step 3:** Implement `app.go` with `exec.CommandContext`.
- [ ] **Step 4:** PASS.
- [ ] **Step 5:** Commit `feat(companion): herdr-app CLI wrapper`.

### Task 3: Mapping hc terminals + layout to the phone's shapes

**Files:**
- Create: `companion/internal/herdr/mapping.go`, `companion/internal/herdr/mapping_test.go`
- Modify: `companion/internal/herdr/types.go` (keep `PaneInfo`, `WorkspaceInfo`, `TabInfo`, `WorktreeEntry`, `RPCError`; add the types below)

**Interfaces:**
- Consumes: `Terminal`, `Layout` (Tasks 1–2).
- Produces:
  - `type Snapshot struct { Panes []PaneInfo; Workspaces []WorkspaceInfo; Tabs []TabInfo; Helpers []BlockedHelper }`
  - `type BlockedHelper struct { Address, AncestorPaneID, Name string }`
  - `func BuildSnapshot(terms []Terminal, layout *Layout, agents []string) Snapshot` — `layout` is the last good one (nil if never). Pure.
  - unexported `paneStatus(Terminal) string`, `agentName(Terminal, []string) string`.
- Rules (beyond Global Constraints): workspace/tab ids from labels; names from `layout` when it has the id, else `where` split on the last " / " (space = left, tab = right), else the id. Order: layout order, then unknown ids by lowest terminal address number. `Number` = 1-based position. `Focused`/`ActiveTabID` from layout `active` (false/"" without layout). `PaneCount`/`TabCount` counted from panes. `PaneInfo.TerminalID == PaneID == Address`; `CWD` = `foreground.cwd`, else `cwd`. Shell panes (agent `""`): `AgentStatus` = the value the old herdr gave shell panes — read it from `internal/state` tests / fixtures and keep it identical. Helper ancestor = walk `parent` until a terminal with `herdr.space`; cycles or missing parents → ignored.

- [ ] **Step 1: Failing table tests** (fixtures built in Go):
  - `TestPaneStatusMapping`: idle→idle, working→working, blocked→blocked, error→blocked, done(turn 5, seen "4")→done, done(turn 5, seen "5")→idle, nil status→unknown.
  - `TestAgentName`: app `claude-code`→`claude`; app `codex`→`codex`; no status, foreground `claude` with agents `[claude codex]`→`claude`; foreground `zsh`→`""`.
  - `TestUnlabeledAndFinishedHidden`: unlabeled live terminal and labeled finished terminal → not in `Panes`.
  - `TestSnapshotWithLayout`: names, order, `Number`, `Focused`, `ActiveTabID`, counts, rollup (tab with one blocked + one working → `blocked`).
  - `TestSnapshotWindowClosedUsesLabels`: `layout=nil`, `where="api / fix login"` → workspace label `api`, tab label `fix login`.
  - `TestWhereLabelSplitsOnLast`: `where="a / b / c"`, no layout → space `a / b`, tab `c`; with a layout naming the space `a / b`, layout wins.
  - `TestBlockedHelpers`: helper t9 (no space, parent t8 no space, parent t1 shown) blocked, `name` nil, `title` "lint" → `{Address:"t9", AncestorPaneID:"t1", Name:"lint"}`; idle helper → none; helper whose chain has no shown ancestor → none; parent cycle → none, no hang.
- [ ] **Step 2:** `go test ./internal/herdr/ -run 'TestPaneStatus|TestAgentName|TestUnlabeled|TestSnapshot|TestWhere|TestBlockedHelpers'` — FAIL.
- [ ] **Step 3:** Implement `mapping.go`.
- [ ] **Step 4:** PASS.
- [ ] **Step 5:** Commit `feat(companion): map hc terminals and app layout to panes, workspaces, tabs`.

### Task 4: `Client` facade with the existing method set

**Files:**
- Modify (rewrite): `companion/internal/herdr/client.go`
- Create: `companion/internal/herdr/client_test.go` (new), using `fakehc_test.go` + the fake app script
- Modify: `companion/internal/wsserver/server.go` only if its send deadline is < 75 s (see Review Focus 4)

**Interfaces:**
- Consumes: `HC`, `App`, `BuildSnapshot`.
- Produces:
  - `func New(socketPath, appBin string, agents []string) *Client`
  - `func (c *Client) Snapshot(ctx context.Context) (Snapshot, error)` — `terminal.list` every call; `Ls` when the cached layout is older than 5 s or invalidated; a failed `Ls` keeps the last good layout for names but marks the window closed; stores the last terminals for status lookups.
  - `func (c *Client) Info(ctx context.Context) (version string, protocol int)` — `hc.Version`, protocol `1`; `"unknown", 0` on error.
  - `func (c *Client) Watch(ctx context.Context) <-chan struct{}` — `hc.Watch`.
  - The `wsserver.HerdrRPC` methods with unchanged signatures:
    - `ReadPane(p, _, lines)` → `terminal.read {terminal:p, lines}` → result text field.
    - `SendText(p, text)` → `terminal.send {terminal:p, text, force: lastStatus(p)=="blocked"}` where `lastStatus` uses the mapped status (so `error` counts as blocked).
    - `SendKeys(p, keys)` → `terminal.keys {terminal:p, keys: strings.Fields(keys)}` after translating old herdr key names to hc names (table built from `herdr-core keys --help` vs the old herdr names; at minimum `esc`, `enter`, `tab`, arrows, `ctrl+c` identical or mapped).
    - `RenameWorkspace` → `space.rename {id, name}`; `RenameTab` → `tab.rename {id, name}`; `RenamePane` → `pane.rename {pane: appPane(p), name}`.
    - `CloseWorkspace` → `space.close {id, confirmed:true}`; `CloseTab` → `tab.close {id, confirmed:true}`; `ClosePane` → `pane.close {pane: appPane(p)}`.
    - `CreateWorkspace` → `space.new {focus:false}`; `CreateTab(ws)` → `tab.new {space: ws, focus:false}` (omit `space` when ws ""); returns `(res.Terminal, res.Terminal)`.
    - `SplitPane(target, ws, dir)` → `pane.split {pane: appPane(target) or first pane of ws's active tab, direction: dir}`.
    - `StartAgent(name, argv, ws, tab, split)` → argv defaults to `[name]`; `split != ""` → `pane.split {pane: first pane of tab (or ws's active tab), direction: split, argv}`; else `ws != ""` → `tab.new {space: ws, argv, focus:false}`; else `space.new {argv, focus:false}`. Before writing, read `wsserver` create tests to confirm these are the cases the phone sends; adjust the branch conditions to match, not the phone.
    - `MovePane` → `&RPCError{Code:"unsupported", Message:"moving panes is not supported by herdr-app"}`; `ListWorktrees` → `nil, nil`; `ListAgentNames` → copy of `agents`.
    - Every structural call returns `ErrWindowNotOpen` when the last `Ls` failed (try one fresh `Ls` first), and invalidates the layout cache after success. `appPane(t)` looks up the layout, refreshing once on a miss; still missing → `&RPCError{Code:"not_found"}`.
  - Delete old `Call`-based methods, `Subscribe`, `ListPanes/ListWorkspaces/ListTabs`, old result types.

- [ ] **Step 1: Failing tests:** `TestSendTextForceOnlyWhenBlocked` (blocked → `force:true`; idle → `force:false`; error → `force:true`), `TestSendTextTimeoutBudget`, `TestSendKeysSplitsAndTranslates`, `TestReadPane`, `TestRenameCloseMapToApp` (log shows `confirmed:true` on closes and the app pane id on pane ops), `TestCreateReturnsTerminalAddress`, `TestStartAgentBranches`, `TestStructuralWindowNotOpen` (mode `closed` → `errors.Is(err, ErrWindowNotOpen)` for rename/close/create/split/start), `TestMovePaneUnsupported`, `TestListAgentNames`, `TestSnapshotCachesLayout` (two Snapshots within 5 s → one `ls` in the log).
- [ ] **Step 2:** `go test ./internal/herdr/` — FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** `go test ./internal/herdr/ && go vet ./internal/herdr/` — PASS. (`go build ./...` may fail until Task 5; that's expected.)
- [ ] **Step 5:** Commit `feat(companion): herdr Client on hc + herdr-app`.

### Task 5: Engine on Snapshot + Watch, helper pushes

**Files:**
- Modify: `companion/internal/engine/engine.go`, `companion/internal/engine/engine_test.go`, `companion/internal/engine/summary_test.go` (if it builds a fake client), `companion/internal/notify/notifier.go`, `companion/internal/notify/notifier_test.go`

**Interfaces:**
- Consumes: `Client.Snapshot`, `Client.Info`, `Client.Watch`, `BlockedHelper`.
- Produces:
  - `Config` gains `AppBin string; HCBin string; Agents []string`.
  - `func notify.HelperBlocked(paneID, workspaceID, displayName, helperName string) Push` → `Kind:"blocked"`, `Title: displayName+" needs you"` (workspace id when displayName empty, as `ShouldNotify`), `Body: helperName+" needs you"`.
- Engine changes: `Run` uses `Info` for `SetHerdrInfo`. `pollLoop` drops `reconcileSubs`/`subs`/`drainSub`/`cancelAllSubs`; a goroutine forwards `Watch` pokes to `e.trigger`. `pollOnce` calls `Snapshot` once and applies panes → workspaces → transitions → tabs in today's order (error → return, store untouched), then `handleHelpers(ctx, snap.Helpers)`: an `e.helpers map[string]bool` (poll goroutine only) of currently blocked addresses; new address → `fire(HelperBlocked(...))` with the ancestor's workspace id and `displayName(ancestor)`; addresses no longer present are deleted (no clear push). Engine tests use an interface the engine depends on (`Snapshot`, `ReadPane`, `Info`, `Watch`) so a fake can replace `*herdr.Client`; wsserver keeps receiving the real client.

- [ ] **Step 1: Failing tests:** `TestHelperBlockedPushesOnce` (three polls with t9 blocked under t1 → one push `{kind:"blocked", paneId:"t1"}` with body `"lint needs you"`; t9 idle then blocked again → second push), `TestWatchPokeTriggersPoll`, `TestPollErrorKeepsStore`, notifier `TestHelperBlockedPush`. Port existing engine tests to the fake (same assertions, new fixtures with `t…` ids).
- [ ] **Step 2:** `go test ./internal/engine/ ./internal/notify/` — FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** `go build ./... && go test ./...` — PASS, **including `./internal/proto` goldens unchanged** (`git status` shows no golden edits).
- [ ] **Step 5:** Commit `feat(companion): engine polls hc snapshots and pushes for blocked helpers`.

### Task 6: Terminal attach, flags, deploy docs

**Files:**
- Modify: `companion/internal/wsserver/server.go` (`attachArgv`), `companion/internal/wsserver/server_test.go`, `companion/cmd/herdr-mobiled/main.go`, `companion/deploy/README.md`, `README.md` (setup section), `CHANGELOG.md`

**Interfaces:**
- `func (s *Server) SetAttachArgv(f func(target string, observe bool) []string)`; engine sets it to `[]string{cfg.HCBin, "attach", "--history", "1000", target}` plus `"--observe"` when `observe`. Default in `NewServer` = same with `herdr-core`.
- Per Task 0: a `term_open` session starts with an **observe** attach. The first `term_input` on that session swaps it for a writer attach (close the observer PTY, start the non-observe argv at the session's last `term_resize` size, then write the input). It stays a writer until `term_close`. Closing a session (either kind) must end the attach process by closing the PTY / signal — never by writing EOF or `\x04` to it.
- Flags: `--socket` (default per Global Constraints, help "path to the herdr-core socket"), `--herdr-app` (default `herdr-app`), `--hc` (default `herdr-core`), `--agents` (default `claude,codex`, comma-split, trimmed, empties dropped).

- [ ] **Step 1: Failing tests:** wsserver `TestAttachArgvUsesHC` (term_open on `t7` spawns the configured argv with `observe=true`; use the existing fake-pty seam), `TestTermInputSwapsToWriter` (first `term_input` → observer closed, writer argv spawned with `observe=false`, input bytes written to the writer; a second input does not respawn), `TestTermCloseNoEOF` (closing either session writes no `\x04`); main `TestDefaultSocket` (with `XDG_RUNTIME_DIR=/x` → `/x/herdr-core/default.sock`; unset → `/run/user/<uid>/herdr-core/default.sock`) and `TestParseAgents` (`" claude, ,codex"` → `[claude codex]`).
- [ ] **Step 2:** `go test ./internal/wsserver/ ./cmd/herdr-mobiled/` — FAIL.
- [ ] **Step 3:** Implement; update docs (requirements: herdr-app ≥ 0.1.17, herdr-core ≥ 0.1.22; the unit's PATH already includes `~/.local/bin`; the old herdr is no longer supported — use a pre-change release for it).
- [ ] **Step 4:** `go test ./... && go vet ./...` — PASS.
- [ ] **Step 5:** Commit `feat(companion): attach via hc, new flags and docs`.

### Task 7: Chat mod and Hermes plugin read `HC_TERMINAL_ID`

**Files:**
- Modify: `mod/herdr-chat/hooks/register.ts:864-872`, `mod/herdr-chat/tests/register.test.ts`, `hermes/herdr-hermes/herdr_hermes/__init__.py:57-59`, `hermes/herdr-hermes/tests/test_register.py`

**Interfaces:**
- Mod: `s.paneId = (await $.env.get('HC_TERMINAL_ID')) || (await $.env.get('HERDR_PANE_ID'))`; update the neighbouring comment to name both. Interactive and `bg` guards unchanged.
- Hermes: `pane_id = os.environ.get("HC_TERMINAL_ID") or os.environ.get("HERDR_PANE_ID") or ""`; debug message names both.

- [ ] **Step 1: Failing tests:** mod — `HC_TERMINAL_ID=t13` only → session registers with paneId `t13`; both set → `t13` wins; only `HERDR_PANE_ID` → old behaviour. Hermes — the same three cases.
- [ ] **Step 2:** `cd mod/herdr-chat && bun test` and `cd hermes/herdr-hermes && python -m pytest -q` — new tests FAIL. (The mid-turn task-notice test in `register.test.ts` is already flaky on master; ignore it if it alone fails, and say so.)
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Same commands — PASS.
- [ ] **Step 5:** Commit `feat(mod,hermes): take the pane id from HC_TERMINAL_ID`.

### Task 8: Live verification on qube (no deploy without the user)

- [ ] **Step 1:** `cd companion && go build -o /tmp/herdr-mobiled-new ./cmd/herdr-mobiled` (or the scratchpad), then run it on a spare port: `/tmp/herdr-mobiled-new --listen 127.0.0.1:8799 --chat-socket <scratch>/chat.sock`. The production service keeps running.
- [ ] **Step 2:** Point the fake-companion's recorder-free client, or `websocat ws://127.0.0.1:8799/…` with a hello frame, at it: the snapshot lists qube's spaces/tabs, `t…` panes, claude panes with `agent:"claude"` and sensible status.
- [ ] **Step 3:** Create a throwaway helper: `herdr-core run --bg --name probe-helper bash`, check it does not appear; kill and `rm` it.
- [ ] **Step 4:** Stop the test daemon. Report results. **Ask the user** before: swapping `~/.local/bin/herdr-mobiled` (backup as `herdr-mobiled.bak-pre-herdr-app`), restarting `herdr-mobiled.service`, installing the mod change, or killing the old herdr server (the user said they will do that).
- [ ] **Step 5:** After the user's go-ahead and swap: phone checks — dashboard, blocked push from a real claude prompt, quick reply unblocks it, read screen, terminal view (desktop pane size unchanged), chat view, create/rename/close a tab, and the same with the herdr-app window closed.
