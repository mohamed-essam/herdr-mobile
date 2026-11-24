package herdr

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os/exec"
	"strings"
	"time"
)

// Layout is the open herdr-app window's structure (spaces > tabs > terminals).
type Layout struct {
	Spaces []Space `json:"spaces"`
}

type Space struct {
	ID     string      `json:"id"`
	Name   string      `json:"name"`
	Folder string      `json:"folder"`
	Active bool        `json:"active"`
	Tabs   []LayoutTab `json:"tabs"`
}

type LayoutTab struct {
	ID        string       `json:"id"`
	Name      string       `json:"name"`
	Active    bool         `json:"active"`
	Terminals []LayoutTerm `json:"terminals"`
}

type LayoutTerm struct {
	Terminal string `json:"terminal"`
	Pane     string `json:"pane"`
}

// DoResult carries the ids created by a structural command.
type DoResult struct {
	Pane     string `json:"pane"`
	Terminal string `json:"terminal"`
}

var ErrWindowNotOpen = &RPCError{Code: "window_not_open", Message: "the herdr-app window is not open"}

// App wraps the herdr-app CLI.
type App struct{ bin string }

func NewApp(bin string) *App { return &App{bin: bin} }

func (a *App) run(ctx context.Context, timeout time.Duration, args ...string) (stdout []byte, stderr string, err error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var out, errb bytes.Buffer
	cmd := exec.CommandContext(ctx, a.bin, args...)
	cmd.Stdout, cmd.Stderr = &out, &errb
	err = cmd.Run()
	return out.Bytes(), strings.TrimSpace(errb.String()), err
}

// Ls returns the window layout; any failure means the window is not open.
func (a *App) Ls(ctx context.Context) (*Layout, error) {
	out, stderr, err := a.run(ctx, 5*time.Second, "ls")
	if err != nil {
		log.Printf("herdr-app ls: %v: %s", err, stderr)
		return nil, ErrWindowNotOpen
	}
	var probe struct {
		Error string `json:"error"`
	}
	_ = json.Unmarshal(out, &probe)
	if probe.Error != "" {
		log.Printf("herdr-app ls: %s", probe.Error)
		return nil, ErrWindowNotOpen
	}
	var l Layout
	if err := json.Unmarshal(out, &l); err != nil {
		log.Printf("herdr-app ls: bad json: %v", err)
		return nil, ErrWindowNotOpen
	}
	return &l, nil
}

// Do runs a structural command: herdr-app do <cmd> '<json>'.
func (a *App) Do(ctx context.Context, cmd string, args map[string]any) (DoResult, error) {
	if args == nil {
		args = map[string]any{}
	}
	payload, err := json.Marshal(args)
	if err != nil {
		return DoResult{}, err
	}
	out, stderr, runErr := a.run(ctx, 10*time.Second, "do", cmd, string(payload))
	var res struct {
		DoResult
		Error string `json:"error"`
	}
	jsonErr := json.Unmarshal(out, &res)
	if jsonErr == nil && res.Error != "" {
		return DoResult{}, &RPCError{Code: "app_error", Message: res.Error}
	}
	if runErr != nil {
		msg := stderr
		if msg == "" {
			msg = runErr.Error()
		}
		return DoResult{}, &RPCError{Code: "app_error", Message: msg}
	}
	if jsonErr != nil {
		return DoResult{}, &RPCError{Code: "app_error", Message: fmt.Sprintf("unparseable output: %v", jsonErr)}
	}
	return res.DoResult, nil
}
