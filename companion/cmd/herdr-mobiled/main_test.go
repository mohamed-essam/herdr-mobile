package main

import (
	"fmt"
	"os"
	"reflect"
	"testing"
)

func TestDefaultSocket(t *testing.T) {
	t.Setenv("XDG_RUNTIME_DIR", "/x")
	if got := defaultSocket(); got != "/x/herdr-core/default.sock" {
		t.Fatalf("got %q", got)
	}
	t.Setenv("XDG_RUNTIME_DIR", "")
	want := fmt.Sprintf("/run/user/%d/herdr-core/default.sock", os.Getuid())
	if got := defaultSocket(); got != want {
		t.Fatalf("got %q want %q", got, want)
	}
}

func TestParseAgents(t *testing.T) {
	if got := parseAgents(" claude, ,codex"); !reflect.DeepEqual(got, []string{"claude", "codex"}) {
		t.Fatalf("got %v", got)
	}
}
