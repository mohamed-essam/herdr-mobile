// Package pty runs a subprocess on a pseudo-terminal and streams its bytes.
// Used to bridge `herdr-core attach <terminal>` to the app over the WebSocket.
package pty

import (
	"os"
	"os/exec"
	"sync"
	"syscall"

	creackpty "github.com/creack/pty"
	"golang.org/x/term"
)

type Session struct {
	cmd  *exec.Cmd
	ptmx *os.File

	closeOnce sync.Once
}

// Start launches argv on a PTY sized cols x rows. onData is called with each
// chunk read from the PTY; onExit is called once with the process exit code
// when it ends. Both callbacks run on the session's own goroutines.
func Start(argv []string, cols, rows uint16, onData func([]byte), onExit func(int)) (*Session, error) {
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Env = append(os.Environ(), "TERM=xterm-256color")
	// The slave is made raw before the child execs. A child such as
	// `herdr-core attach` only sets raw mode itself a moment after starting;
	// input written before that would otherwise be line-edited by the cooked
	// line discipline (echoed back, ^C turned into SIGINT, CR into NL).
	ptmx, tty, err := creackpty.Open()
	if err != nil {
		return nil, err
	}
	defer tty.Close()
	if _, err := term.MakeRaw(int(tty.Fd())); err != nil {
		ptmx.Close()
		return nil, err
	}
	if err := creackpty.Setsize(ptmx, &creackpty.Winsize{Rows: rows, Cols: cols}); err != nil {
		ptmx.Close()
		return nil, err
	}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = tty, tty, tty
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true}
	if err := cmd.Start(); err != nil {
		ptmx.Close()
		return nil, err
	}
	s := &Session{cmd: cmd, ptmx: ptmx}

	go func() {
		buf := make([]byte, 32*1024)
		for {
			n, err := ptmx.Read(buf)
			if n > 0 {
				chunk := make([]byte, n)
				copy(chunk, buf[:n])
				onData(chunk)
			}
			if err != nil {
				break
			}
		}
		code := 0
		if werr := cmd.Wait(); werr != nil {
			if ee, ok := werr.(*exec.ExitError); ok {
				code = ee.ExitCode()
			} else {
				code = -1
			}
		}
		onExit(code)
	}()

	return s, nil
}

func (s *Session) Write(b []byte) error {
	_, err := s.ptmx.Write(b)
	return err
}

func (s *Session) Resize(cols, rows uint16) error {
	return creackpty.Setsize(s.ptmx, &creackpty.Winsize{Rows: rows, Cols: cols})
}

// Close kills the process and closes the PTY. Killing the `herdr-core attach`
// client detaches without harming the pane.
func (s *Session) Close() error {
	s.closeOnce.Do(func() {
		if s.cmd.Process != nil {
			_ = s.cmd.Process.Kill()
		}
		_ = s.ptmx.Close()
	})
	return nil
}
