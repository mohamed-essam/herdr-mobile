package wsserver

import "testing"

func TestIsTerminalReply(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want bool
	}{
		{"DA1", "\x1b[?64;1;2;6;9;15;18;21;22c", true},
		{"DA2", "\x1b[>41;320;0c", true},
		{"CPR", "\x1b[12;40R", true},
		{"DECXCPR", "\x1b[?12;40;1R", true},
		{"DSR ok", "\x1b[0n", true},
		{"DECRPM", "\x1b[?2004;2$y", true},
		{"window op", "\x1b[8;24;80t", true},
		{"window op short", "\x1b[1t", true},
		{"OSC BEL", "\x1b]11;rgb:0000/0000/0000\x07", true},
		{"OSC ST", "\x1b]10;rgb:ffff/ffff/ffff\x1b\\", true},
		{"DCS", "\x1bP1$r0m\x1b\\", true},
		{"focus in", "\x1b[I", true},
		{"focus out", "\x1b[O", true},
		{"SGR mouse press", "\x1b[<0;10;5M", true},
		{"SGR mouse release", "\x1b[<0;10;5m", true},
		{"X10 mouse", "\x1b[M #!", true},
		{"two replies", "\x1b[?1;2c\x1b[5;5R", true},

		{"empty", "", false},
		{"plain key", "a", false},
		{"text", "hello\r", false},
		{"enter", "\r", false},
		{"ctrl+c", "\x03", false},
		{"lone ESC", "\x1b", false},
		{"arrow up", "\x1b[A", false},
		{"arrow down", "\x1b[B", false},
		{"arrow right", "\x1b[C", false},
		{"arrow left", "\x1b[D", false},
		{"app arrow", "\x1bOA", false},
		{"home", "\x1b[H", false},
		{"delete", "\x1b[3~", false},
		{"bracketed paste", "\x1b[200~hi\x1b[201~", false},
		{"alt+x", "\x1bx", false},
		{"plain c csi", "\x1b[0c", false},
		{"reply then text", "\x1b[?1;2cls\r", false},
		{"text then reply", "x\x1b[5;5R", false},
		{"reply then arrow", "\x1b[I\x1b[A", false},
		{"unterminated OSC", "\x1b]11;rgb:0000", false},
		{"unterminated DCS", "\x1bP1$r0m", false},
		{"short X10", "\x1b[M #", false},
		{"CPR one param", "\x1b[5R", false},
	}
	for _, tc := range cases {
		if got := isTerminalReply([]byte(tc.in)); got != tc.want {
			t.Errorf("%s: isTerminalReply(%q) = %v, want %v", tc.name, tc.in, got, tc.want)
		}
	}
}
