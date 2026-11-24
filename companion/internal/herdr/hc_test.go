package herdr

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestCallJSONRPC(t *testing.T) {
	f := newFakeHC(t)
	f.setResult("server.status", `{"version":"0.1.22"}`)
	h := NewHC(f.sock)
	res, err := h.Call(context.Background(), "server.status", nil)
	if err != nil {
		t.Fatal(err)
	}
	if string(res) != `{"version":"0.1.22"}` {
		t.Fatalf("result = %s", res)
	}
	calls := f.recorded()
	if len(calls) != 1 {
		t.Fatalf("calls = %d", len(calls))
	}
	c := calls[0]
	if c["jsonrpc"] != "2.0" || c["method"] != "server.status" || c["id"] == nil {
		t.Fatalf("bad request: %v", c)
	}
	p, ok := c["params"].(map[string]any)
	if !ok || len(p) != 0 {
		t.Fatalf("params = %v, want {}", c["params"])
	}
}

func TestCallErrorKind(t *testing.T) {
	f := newFakeHC(t)
	f.setError("terminal.get", `{"code":-32000,"message":"not_found","data":{"kind":"not_found"}}`)
	h := NewHC(f.sock)
	_, err := h.Call(context.Background(), "terminal.get", map[string]string{"terminal": "t9"})
	var re *RPCError
	if !errors.As(err, &re) {
		t.Fatalf("err = %v, want *RPCError", err)
	}
	if re.Code != "not_found" || re.Message != "not_found" {
		t.Fatalf("got %+v", re)
	}
}

func TestCallErrorWithoutKind(t *testing.T) {
	f := newFakeHC(t)
	f.setError("x", `{"code":-32602,"message":"bad params"}`)
	_, err := NewHC(f.sock).Call(context.Background(), "x", nil)
	var re *RPCError
	if !errors.As(err, &re) || re.Code != "rpc_error" || re.Message != "bad params" {
		t.Fatalf("err = %v", err)
	}
}

func TestListDecodes(t *testing.T) {
	f := newFakeHC(t)
	f.setResult("terminal.list", `{"hidden_finished":0,"machines":[],"terminals":[{"address":"t1","cwd":"/home/m","state":"live","name":null,"parent":null,"title":"T","turn":5,"labels":{"herdr.space":"sp1","herdr.seen":"5"},"foreground":{"name":"claude","cwd":"/x"},"status":{"app":"claude-code","state":"done"}}]}`)
	ts, err := NewHC(f.sock).List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(ts) != 1 {
		t.Fatalf("len = %d", len(ts))
	}
	tm := ts[0]
	if tm.Address != "t1" || tm.Labels["herdr.space"] != "sp1" || tm.Status == nil ||
		tm.Status.App != "claude-code" || tm.Status.State != "done" || tm.Turn != 5 ||
		tm.Foreground == nil || tm.Foreground.Name != "claude" || tm.Name != nil {
		t.Fatalf("decoded wrong: %+v", tm)
	}
}

func TestVersion(t *testing.T) {
	f := newFakeHC(t)
	f.setResult("server.status", `{"version":"0.1.22","live":8}`)
	v, err := NewHC(f.sock).Version(context.Background())
	if err != nil || v != "0.1.22" {
		t.Fatalf("v=%q err=%v", v, err)
	}
}

func waitPoke(t *testing.T, ch <-chan struct{}, d time.Duration, msg string) {
	t.Helper()
	select {
	case _, ok := <-ch:
		if !ok {
			t.Fatalf("%s: channel closed", msg)
		}
	case <-time.After(d):
		t.Fatalf("%s: no poke within %v", msg, d)
	}
}

func waitSub(t *testing.T, f *fakeHC, d time.Duration) {
	t.Helper()
	select {
	case <-f.subCalls:
	case <-time.After(d):
		t.Fatal("no events.subscribe call")
	}
}

func TestWatchPokesOnEvent(t *testing.T) {
	f := newFakeHC(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ch := NewHC(f.sock).Watch(ctx)
	waitSub(t, f, 2*time.Second)
	waitPoke(t, ch, time.Second, "post-subscribe") // initial re-poll
	select {
	case <-ch:
		t.Fatal("unexpected extra poke")
	case <-time.After(100 * time.Millisecond):
	}
	f.pushEvent()
	waitPoke(t, ch, time.Second, "event")
}

func TestWatchReconnects(t *testing.T) {
	f := newFakeHC(t)
	ctx, cancel := context.WithCancel(context.Background())
	h := NewHC(f.sock)
	h.backoffMin = 20 * time.Millisecond
	ch := h.Watch(ctx)
	waitSub(t, f, 2*time.Second)
	f.dropSubscribers()
	waitPoke(t, ch, time.Second, "drop")
	waitSub(t, f, 3*time.Second)
	if n := f.countCalls("events.subscribe"); n < 2 {
		t.Fatalf("subscribe calls = %d", n)
	}
	cancel()
	for range ch { // closes when ctx ends
	}
}

func TestWatchSurvivesCoreRestart(t *testing.T) {
	f := newFakeHC(t)
	ctx, cancel := context.WithCancel(context.Background())
	h := NewHC(f.sock)
	h.backoffMin = 20 * time.Millisecond
	h.backoffMax = 40 * time.Millisecond
	ch := h.Watch(ctx)
	waitSub(t, f, 2*time.Second)
	waitPoke(t, ch, time.Second, "initial")

	f.stopListener()
	f.dropSubscribers()
	waitPoke(t, ch, time.Second, "drop")
	time.Sleep(150 * time.Millisecond) // several failed dials (ENOENT)
	select {
	case <-f.subCalls:
		t.Fatal("subscribed while core was down")
	default:
	}

	f.listen()
	waitSub(t, f, 3*time.Second)
	waitPoke(t, ch, time.Second, "post-resubscribe")
	f.pushEvent()
	waitPoke(t, ch, time.Second, "event after restart")
	cancel()
	for range ch {
	}
}
