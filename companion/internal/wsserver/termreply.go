package wsserver

// isTerminalReply reports whether b consists only of sequences a terminal
// emulator sends back on its own: answers to queries the remote program made
// (device attributes, status and cursor reports, mode reports, window-op
// reports, OSC and DCS replies), focus in/out and mouse reports. The phone's
// emulator writes these as term_input without the person typing, so while a
// session is only observing they must not trigger the swap to a writer
// attach (which resizes the desktop terminal). Empty input and anything with
// a real key in it (text, ctrl keys, a lone ESC, arrows ESC[A..ESC[D) is not
// a reply.
//
// One known ambiguity: a modified F3 key is CSI 1;<mod>R, the same shape as
// a cursor position report, so it counts as a reply.
func isTerminalReply(b []byte) bool {
	if len(b) == 0 {
		return false
	}
	for len(b) > 0 {
		n := replyLen(b)
		if n == 0 {
			return false
		}
		b = b[n:]
	}
	return true
}

// replyLen returns the length of the reply sequence at the start of b, or 0
// if b does not start with one.
func replyLen(b []byte) int {
	if len(b) < 3 || b[0] != 0x1b {
		return 0
	}
	switch b[1] {
	case '[':
		return csiReplyLen(b)
	case ']': // OSC ... BEL | ST
		for i := 2; i < len(b); i++ {
			if b[i] == 0x07 {
				return i + 1
			}
			if b[i] == 0x1b && i+1 < len(b) && b[i+1] == '\\' {
				return i + 2
			}
		}
	case 'P': // DCS ... ST
		for i := 2; i+1 < len(b); i++ {
			if b[i] == 0x1b && b[i+1] == '\\' {
				return i + 2
			}
		}
	}
	return 0
}

func csiReplyLen(b []byte) int {
	// X10 mouse: ESC [ M Cb Cx Cy.
	if b[2] == 'M' {
		if len(b) >= 6 {
			return 6
		}
		return 0
	}
	i := 2
	var prefix byte
	if b[i] == '?' || b[i] == '>' || b[i] == '<' {
		prefix = b[i]
		i++
	}
	start := i
	for i < len(b) && (b[i] >= '0' && b[i] <= '9' || b[i] == ';') {
		i++
	}
	params := b[start:i]
	if i >= len(b) {
		return 0
	}
	final := b[i]
	n := i + 1
	switch {
	case prefix == 0 && len(params) == 0 && (final == 'I' || final == 'O'):
		return n // focus in/out
	case (prefix == '?' || prefix == '>') && final == 'c':
		return n // DA1 / DA2
	case prefix == '<' && (final == 'M' || final == 'm') && len(params) > 0:
		return n // SGR mouse
	case (prefix == 0 || prefix == '?') && final == 'R' && cprParams(params):
		return n // CPR / DECXCPR
	case prefix == 0 && final == 't' && len(params) > 0:
		return n // window-op report
	case prefix == 0 && final == 'n' && len(params) > 0:
		return n // DSR status
	case prefix == '?' && final == '$' && n < len(b) && b[n] == 'y' && len(params) > 0:
		return n + 1 // DECRPM
	}
	return 0
}

// cprParams reports whether p is <digits>;<digits>[;<digits>...].
func cprParams(p []byte) bool {
	fields, digits := 1, 0
	for _, c := range p {
		if c == ';' {
			if digits == 0 {
				return false
			}
			fields, digits = fields+1, 0
			continue
		}
		digits++
	}
	return fields >= 2 && digits > 0
}
