// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sineferro/tyto/capture"
	"github.com/sineferro/tyto/internal/config"
	"github.com/sineferro/tyto/internal/exit"
)

// openPTY returns a pseudo-terminal's controlling side and the terminal a program reads.
func openPTY(t *testing.T) (control, term *os.File) {
	t.Helper()
	fd, err := unix.Open("/dev/ptmx", unix.O_RDWR|unix.O_NOCTTY|unix.O_CLOEXEC, 0)
	if errors.Is(err, fs.ErrNotExist) {
		t.Skip("no /dev/ptmx here to make a terminal from")
	}
	if err != nil {
		t.Fatal(err)
	}
	control = os.NewFile(uintptr(fd), "ptmx")
	t.Cleanup(func() { control.Close() })
	if err := unix.IoctlSetPointerInt(fd, unix.TIOCSPTLCK, 0); err != nil {
		t.Fatal(err)
	}
	n, err := unix.IoctlGetInt(fd, unix.TIOCGPTN)
	if err != nil {
		t.Fatal(err)
	}
	term, err = os.OpenFile(fmt.Sprintf("/dev/pts/%d", n), os.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { term.Close() })
	return control, term
}

// echoOff waits for the terminal to stop echoing; a result on done first fails the test.
func echoOff[T any](t *testing.T, term *os.File, done <-chan T) {
	t.Helper()
	for deadline := time.Now().Add(wallLimit(t)); ; {
		select {
		case r := <-done:
			t.Fatalf("returned %v before turning echo off", r)
		default:
		}
		if !echoing(t, term) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("echo never went off for the password")
		}
	}
}

func echoing(t *testing.T, term *os.File) bool {
	t.Helper()
	tio, err := unix.IoctlGetTermios(int(term.Fd()), unix.TCGETS)
	if err != nil {
		t.Fatal(err)
	}
	return tio.Lflag&unix.ECHO != 0
}

// promptBuffer is the prompt's stderr, read by the test while the prompt writes it.
type promptBuffer struct {
	mu    sync.Mutex
	b     bytes.Buffer
	wrote chan struct{}
}

func newPromptBuffer() *promptBuffer { return &promptBuffer{wrote: make(chan struct{})} }

func (p *promptBuffer) Write(b []byte) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	close(p.wrote)
	p.wrote = make(chan struct{})
	return p.b.Write(b)
}

func (p *promptBuffer) String() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.b.String()
}

// shown copies what the terminal shows into a promptBuffer, until the terminal side is closed; the
// returned function waits for that end.
func shown(control *os.File) (*promptBuffer, func()) {
	p := newPromptBuffer()
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		_, _ = io.Copy(p, control) // ends in EIO once the terminal side is closed
	}()
	return p, func() { <-ended }
}

// asked waits for the prompt to ask for what; a result on done first fails the test.
func asked[T any](t *testing.T, p *promptBuffer, what string, done <-chan T) {
	t.Helper()
	deadline := time.After(wallLimit(t))
	for {
		p.mu.Lock()
		shown, wrote := p.b.String(), p.wrote
		p.mu.Unlock()
		if strings.Contains(strings.ToLower(shown), what) {
			return
		}
		select {
		case <-wrote:
		case r := <-done:
			t.Fatalf("returned %v before asking for the %s", r, what)
		case <-deadline:
			t.Fatalf("stderr %q never asked for the %s", shown, what)
		}
	}
}

type entered struct {
	user, password string
	err            error
}

func (e entered) String() string { return fmt.Sprintf("%q, %q, %v", e.user, e.password, e.err) }

func TestPrompt(t *testing.T) {
	t.Run("on a terminal: the user visible, the password without echo, prompts on stderr", func(t *testing.T) {
		withoutTytoEnv(t)
		control, term := openPTY(t)
		prompt, closed := shown(control)
		done := make(chan entered, 1)
		go func() {
			u, p, err := capture.Credentials(t.Context(), config.Program{}, config.Value{}, config.Value{}, term, term)
			done <- entered{u, p, err}
		}()
		asked(t, prompt, "user", done)
		if _, err := io.WriteString(control, "operator-7\n"); err != nil {
			t.Fatal(err)
		}
		asked(t, prompt, "password", done)
		echoOff(t, term, done)
		if _, err := io.WriteString(control, "s3cret-7\n"); err != nil {
			t.Fatal(err)
		}
		var e entered
		select {
		case e = <-done:
		case <-time.After(wallLimit(t)):
			t.Fatal("Credentials did not return")
		}
		if e.err != nil || e.user != "operator-7" || e.password != "s3cret-7" {
			t.Fatalf("Credentials = %q, %q, %v; want what was typed", e.user, e.password, e.err)
		}
		if !echoing(t, term) {
			t.Error("echo is still off after the password")
		}
		term.Close()
		closed()
		asks := strings.ToLower(prompt.String())
		u, p := strings.Index(asks, "user"), strings.Index(asks, "password")
		if u < 0 || p < u || !strings.Contains(asks, "operator-7") || strings.Contains(asks, "s3cret") {
			t.Fatalf("the terminal showed %q; want a prompt for the user, it echoed, then one for the password, "+
				"and no password", asks)
		}
	})

	t.Run("stderr not a terminal: a usage error, nothing asked", func(t *testing.T) {
		withoutTytoEnv(t)
		_, term := openPTY(t)
		stderr, err := os.Create(filepath.Join(t.TempDir(), "stderr"))
		if err != nil {
			t.Fatal(err)
		}
		defer stderr.Close()
		ctx, cancel := context.WithTimeout(t.Context(), wallLimit(t))
		defer cancel()
		_, _, err = capture.Credentials(ctx, config.Program{}, config.Value{}, config.Value{}, term, stderr)
		if exit.Code(err) != 2 || ctx.Err() != nil {
			t.Fatalf("Credentials error %v (exit %d); want a usage error at once", err, exit.Code(err))
		}
		if info, err := stderr.Stat(); err != nil || info.Size() != 0 {
			t.Fatalf("stderr holds %v bytes (%v); want nothing asked", info.Size(), err)
		}
		if !echoing(t, term) {
			t.Error("echo is off")
		}
	})
}

func TestCommandPrompt(t *testing.T) {
	withCredentials(t)
	os.Unsetenv("TYTO_PASSWORD")
	control, term := openPTY(t)
	b := serve(t, nil)
	done := make(chan error, 1)
	go func() {
		done <- invoked(t.Context(), term, term, cliArgs(t, "https://"+b.Addr(), "plat", "--out",
			filepath.Join(t.TempDir(), "out"))...)
	}()
	echoOff(t, term, done)
	if _, err := io.WriteString(control, password+"\n"); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if code := exit.Code(err); code != 0 {
			t.Fatalf("command exited %d, want 0", code)
		}
	case <-time.After(wallLimit(t)):
		t.Fatal("the command did not end")
	}
}

// A signal at the prompt must leave the terminal as it found it: the password prompt turns echo off,
// so a process killed there leaves the operator's shell without echo.
func TestSignalAtPrompt(t *testing.T) {
	for _, sig := range []syscall.Signal{syscall.SIGTERM, syscall.SIGINT} {
		t.Run(fmt.Sprintf("%v at the password prompt", sig), func(t *testing.T) {
			withCredentials(t)
			os.Unsetenv("TYTO_PASSWORD")
			control, term := openPTY(t)
			b := serve(t, nil)
			out := filepath.Join(t.TempDir(), "out")
			child := exec.Command(os.Args[0])
			args := cliArgs(t, "https://"+b.Addr(), "plat", "--out", out)
			child.Env = append(os.Environ(), childArgs+"="+strings.Join(args, "\n"))
			child.Stdin, child.Stderr = term, term
			shown(control)
			if err := child.Start(); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { child.Process.Kill() })
			done := make(chan error, 1)
			go func() { done <- child.Wait() }()
			echoOff(t, term, done)
			if err := child.Process.Signal(sig); err != nil {
				t.Fatal(err)
			}
			select {
			case <-done:
			case <-time.After(wallLimit(t)):
				t.Fatalf("the command did not end after %v", sig)
			}
			if !echoing(t, term) {
				t.Errorf("echo is off after %v at the prompt", sig)
			}
			if code := child.ProcessState.ExitCode(); code != 2 {
				t.Errorf("the command exited %d after %v at the prompt, want 2: nothing was sent", code, sig)
			}
			nothingReached(t, b, out)
		})
	}
}
