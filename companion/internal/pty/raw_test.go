package pty

import (
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// Input written right after spawn, before the child sets raw mode itself, must
// reach the child untouched: no echo, no SIGINT for ^C, no CR->NL.
func TestInputBeforeChildRawMode(t *testing.T) {
	out := filepath.Join(t.TempDir(), "got")
	var mu sync.Mutex
	var echoed []byte
	exit := make(chan int, 1)
	s, err := Start([]string{"sh", "-c", "sleep 0.3; stty raw -echo; dd bs=1 count=2 of=" + out + " 2>/dev/null"}, 80, 24,
		func(b []byte) { mu.Lock(); echoed = append(echoed, b...); mu.Unlock() },
		func(code int) { exit <- code })
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.Write([]byte("\x03\r")); err != nil {
		t.Fatal(err)
	}
	select {
	case code := <-exit:
		if code != 0 {
			t.Fatalf("child exit %d (signalled by ^C?)", code)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("child did not exit")
	}
	got, _ := os.ReadFile(out)
	if string(got) != "\x03\r" {
		t.Fatalf("child read %q", got)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(echoed) != 0 {
		t.Fatalf("echo came back: %q", echoed)
	}
}
