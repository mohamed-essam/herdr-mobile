package herdr

import (
	"bufio"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

// fakeHC is a scripted herdr-core JSON-RPC server on a unix socket.
type fakeHC struct {
	t        *testing.T
	sock     string
	ln       net.Listener
	mu       sync.Mutex
	results  map[string]string // method -> raw result JSON
	errors   map[string]string // method -> raw error JSON
	calls    []map[string]any
	subs     []net.Conn
	subCalls chan struct{}
	wg       sync.WaitGroup
}

func newFakeHC(t *testing.T) *fakeHC {
	t.Helper()
	dir, err := os.MkdirTemp("", "hc")
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeHC{
		t:        t,
		sock:     filepath.Join(dir, "s.sock"),
		results:  map[string]string{},
		errors:   map[string]string{},
		subCalls: make(chan struct{}, 64),
	}
	f.listen()
	t.Cleanup(func() {
		f.stopListener()
		f.dropSubscribers()
		f.wg.Wait()
		os.RemoveAll(dir)
	})
	return f
}

func (f *fakeHC) serve(c net.Conn) {
	defer c.Close()
	line, err := bufio.NewReader(c).ReadBytes('\n')
	if err != nil {
		return
	}
	var req map[string]any
	if json.Unmarshal(line, &req) != nil {
		return
	}
	f.mu.Lock()
	f.calls = append(f.calls, req)
	method, _ := req["method"].(string)
	idRaw, _ := json.Marshal(req["id"])
	res, hasRes := f.results[method]
	errJSON, hasErr := f.errors[method]
	f.mu.Unlock()

	switch {
	case method == "events.subscribe":
		f.mu.Lock()
		f.subs = append(f.subs, c)
		f.mu.Unlock()
		c.Write([]byte(`{"jsonrpc":"2.0","id":` + string(idRaw) + `,"result":{"terminals":[]}}` + "\n"))
		f.subCalls <- struct{}{}
		// Hold the connection until the client or dropSubscribers closes it.
		buf := make([]byte, 1)
		c.Read(buf)
	case hasErr:
		c.Write([]byte(`{"jsonrpc":"2.0","id":` + string(idRaw) + `,"error":` + errJSON + "}\n"))
	case hasRes:
		c.Write([]byte(`{"jsonrpc":"2.0","id":` + string(idRaw) + `,"result":` + res + "}\n"))
	default:
		c.Write([]byte(`{"jsonrpc":"2.0","id":` + string(idRaw) + `,"error":{"code":-32601,"message":"no such method"}}` + "\n"))
	}
}

func (f *fakeHC) setResult(method, raw string) {
	f.mu.Lock()
	f.results[method] = raw
	f.mu.Unlock()
}

func (f *fakeHC) setError(method, raw string) {
	f.mu.Lock()
	f.errors[method] = raw
	f.mu.Unlock()
}

func (f *fakeHC) recorded() []map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]map[string]any(nil), f.calls...)
}

func (f *fakeHC) countCalls(method string) int {
	n := 0
	for _, c := range f.recorded() {
		if c["method"] == method {
			n++
		}
	}
	return n
}

func (f *fakeHC) pushEvent() {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.subs {
		c.Write([]byte(`{"jsonrpc":"2.0","method":"event","params":{"kind":"status"}}` + "\n"))
	}
}

func (f *fakeHC) dropSubscribers() {
	f.mu.Lock()
	subs := f.subs
	f.subs = nil
	f.mu.Unlock()
	for _, c := range subs {
		c.Close()
	}
}

func (f *fakeHC) listen() {
	ln, err := net.Listen("unix", f.sock)
	if err != nil {
		f.t.Fatal(err)
	}
	f.mu.Lock()
	f.ln = ln
	f.mu.Unlock()
	f.wg.Add(1)
	go func() {
		defer f.wg.Done()
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			f.wg.Add(1)
			go func() {
				defer f.wg.Done()
				f.serve(c)
			}()
		}
	}()
}

// stopListener closes the listener and removes the socket file, like a
// herdr-core restart; existing subscribers are left to dropSubscribers.
func (f *fakeHC) stopListener() {
	f.mu.Lock()
	ln := f.ln
	f.mu.Unlock()
	ln.Close()
	os.Remove(f.sock)
}
