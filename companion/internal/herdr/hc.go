package herdr

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"sync/atomic"
	"time"
)

// Terminal is a herdr-core terminal as returned by terminal.list.
type Terminal struct {
	Address    string            `json:"address"`
	Name       *string           `json:"name"`
	Title      string            `json:"title"`
	State      string            `json:"state"`
	Parent     *string           `json:"parent"`
	Labels     map[string]string `json:"labels"`
	Status     *Status           `json:"status"`
	Turn       int               `json:"turn"`
	CWD        string            `json:"cwd"`
	Foreground *Foreground       `json:"foreground"`
}

type Status struct {
	App   string `json:"app"`
	State string `json:"state"`
	Kind  string `json:"kind"`
	Msg   string `json:"msg"`
	Title string `json:"title"`
}

type Foreground struct {
	Name string `json:"name"`
	CWD  string `json:"cwd"`
}

// HC is a JSON-RPC 2.0 client for herdr-core's unix socket.
type HC struct {
	socket     string
	nextID     atomic.Int64
	backoffMin time.Duration
	backoffMax time.Duration
}

func NewHC(socketPath string) *HC {
	return &HC{socket: socketPath, backoffMin: time.Second, backoffMax: 30 * time.Second}
}

type hcReply struct {
	ID    json.RawMessage `json:"id"`
	Error *struct {
		Message string `json:"message"`
		Data    struct {
			Kind string `json:"kind"`
		} `json:"data"`
	} `json:"error"`
	Result json.RawMessage `json:"result"`
}

func (r *hcReply) err() error {
	if r.Error == nil {
		return nil
	}
	code := r.Error.Data.Kind
	if code == "" {
		code = "rpc_error"
	}
	return &RPCError{Code: code, Message: r.Error.Message}
}

// dial connects, sends one request line and returns the connection and reader
// positioned at the first reply line. The connection is closed if ctx ends.
func (h *HC) dial(ctx context.Context, method string, params any) (net.Conn, *bufio.Reader, func(), error) {
	if params == nil {
		params = struct{}{}
	}
	req, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": h.nextID.Add(1), "method": method, "params": params,
	})
	if err != nil {
		return nil, nil, nil, err
	}
	var d net.Dialer
	conn, err := d.DialContext(ctx, "unix", h.socket)
	if err != nil {
		return nil, nil, nil, err
	}
	if dl, ok := ctx.Deadline(); ok {
		conn.SetDeadline(dl)
	}
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	release := func() { stop(); conn.Close() }
	if _, err := conn.Write(append(req, '\n')); err != nil {
		release()
		return nil, nil, nil, err
	}
	return conn, bufio.NewReader(conn), release, nil
}

func readReply(ctx context.Context, r *bufio.Reader) (*hcReply, error) {
	line, err := r.ReadBytes('\n')
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, err
	}
	var rep hcReply
	if err := json.Unmarshal(line, &rep); err != nil {
		return nil, fmt.Errorf("hc: bad reply: %w", err)
	}
	return &rep, nil
}

// Call performs one JSON-RPC request on a fresh connection.
func (h *HC) Call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	_, r, release, err := h.dial(ctx, method, params)
	if err != nil {
		return nil, err
	}
	defer release()
	rep, err := readReply(ctx, r)
	if err != nil {
		return nil, err
	}
	if err := rep.err(); err != nil {
		return nil, err
	}
	return rep.Result, nil
}

// List returns the live terminals.
func (h *HC) List(ctx context.Context) ([]Terminal, error) {
	raw, err := h.Call(ctx, "terminal.list", nil)
	if err != nil {
		return nil, err
	}
	var out struct {
		Terminals []Terminal `json:"terminals"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("hc: decode terminal.list: %w", err)
	}
	return out.Terminals, nil
}

// Version returns the herdr-core version.
func (h *HC) Version(ctx context.Context) (string, error) {
	raw, err := h.Call(ctx, "server.status", nil)
	if err != nil {
		return "", err
	}
	var out struct {
		Version string `json:"version"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return "", fmt.Errorf("hc: decode server.status: %w", err)
	}
	return out.Version, nil
}

// Watch subscribes to events and pokes the returned channel (cap 1,
// non-blocking) on every event line. When the connection drops it pokes once
// and redials with exponential backoff. The channel closes when ctx ends.
func (h *HC) Watch(ctx context.Context) <-chan struct{} {
	ch := make(chan struct{}, 1)
	poke := func() {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
	go func() {
		defer close(ch)
		backoff := h.backoffMin
		for ctx.Err() == nil {
			subscribed, _ := h.watchOnce(ctx, poke)
			if ctx.Err() != nil {
				return
			}
			if subscribed {
				backoff = h.backoffMin
			}
			poke()
			select {
			case <-ctx.Done():
				return
			case <-time.After(backoff):
			}
			backoff = min(backoff*2, h.backoffMax)
		}
	}()
	return ch
}

// watchOnce runs one subscription until it fails. It reports whether the
// subscribe reply was received.
func (h *HC) watchOnce(ctx context.Context, poke func()) (bool, error) {
	_, r, release, err := h.dial(ctx, "events.subscribe", nil)
	if err != nil {
		return false, err
	}
	defer release()
	rep, err := readReply(ctx, r)
	if err != nil {
		return false, err
	}
	if err := rep.err(); err != nil {
		return false, err
	}
	// Events between a drop and this resubscribe are lost; have the
	// consumer re-poll once.
	poke()
	for {
		if _, err := r.ReadBytes('\n'); err != nil {
			return true, err
		}
		poke()
	}
}
