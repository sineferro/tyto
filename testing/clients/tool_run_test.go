// SPDX-License-Identifier: BSD-3-Clause

package clients_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/tyto/scenario"
	"github.com/sineferro/tyto/testing/clients"
)

func TestToolArgv(t *testing.T) {
	tool := install(t, standard)
	data := `{"ResetType":"On"}`
	session := scenario.Call{Addr: basic.Addr, Auth: "Session", Login: basic.Login}
	login := []string{"--login-file", "login.json", "--auth", "basic"}
	for _, tc := range []struct {
		name string
		call scenario.Call
		args []string
		want []string
	}{
		{"basic", basic, []string{"dump", "/x", "-x"}, append([]string{"dump", "/x", "-x"}, login...)},
		{"session", session, []string{"dump", "/x"}, []string{"dump", "/x", "--login-file", "login.json", "--auth", "session"}},
		{"token", token, []string{"dump", "/x"}, []string{"dump", "/x", "--token-file", "token"}},
		{"basic with data", withData(basic, data), []string{"dump", "/x"}, append(append([]string{"dump", "/x"}, login...),
			"--url", "https://bmc.test:8443", "--host=bmc.test:8443", data)},
		{"token with data", withData(token, data), []string{"dump", "/x"}, []string{"dump", "/x", "--token-file", "token",
			"--url", "https://bmc.test:8443", "--host=bmc.test:8443", data}},
		{"arguments that read as data, with none", basic, []string{"-d", "literal", "dump"},
			append([]string{"-d", "literal", "dump"}, login...)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := dump(t, tool, tc.call, tc.args...)
			for i, a := range r.Argv {
				if filepath.Dir(a) == r.Cwd {
					r.Argv[i] = filepath.Base(a)
				}
			}
			want := tc.want
			if tc.call.Data == "" {
				want = append(slices.Clone(want), "--url", "https://bmc.test:8443", "--host=bmc.test:8443")
			}
			if !slices.Equal(r.Argv, want) {
				t.Fatalf("argv = %q, want %q", r.Argv, want)
			}
		})
	}
}

func TestToolDataHasItsPlace(t *testing.T) {
	plain := install(t, "  argv: [\"{args}\", \"{auth}\"]\n  auth: {basic: [--login-file, \"{login-file}\"]}\n")
	ran, err := plain.Run(context.Background(), withData(basic, `{"a":1}`), "dump")
	if !errors.Is(err, clients.ErrToolSubstitute) || ran.Out != nil {
		t.Fatalf("data for a tool without its place: %+v, %v", ran, err)
	}
	if r := dump(t, plain, basic, "dump", "-d", "x"); !slices.Equal(r.Argv[:3], []string{"dump", "-d", "x"}) {
		t.Fatalf("a tool without a place for data, run without it: argv %q", r.Argv)
	}
}

func TestToolPlaceholdersAreClosed(t *testing.T) {
	tool := install(t, `  argv: ["{args}", "{auth}", "--twice={addr}{url}", "{data}"]
  auth: {basic: [--login-file, "{login-file}"]}
  env: {SITE: "{url}/x", HOST: "{addr}"}
`)
	call := withData(basic, `{"a":"{addr}{login-file}"}`)
	r := dump(t, tool, call, "dump", "{addr}", "{url}", "{login-file}", "{data}", "{auth}", "{user}")
	want := []string{"dump", "{addr}", "{url}", "{login-file}", "{data}", "{auth}", "{user}", "--login-file",
		filepath.Join(r.Cwd, "login.json"), "--twice=bmc.test:8443https://bmc.test:8443", `{"a":"{addr}{login-file}"}`}
	if !slices.Equal(r.Argv, want) {
		t.Errorf("argv = %q, want %q", r.Argv, want)
	}
	for _, want := range []string{"SITE=https://bmc.test:8443/x", "HOST=bmc.test:8443"} {
		if !slices.Contains(r.Env, want) {
			t.Errorf("env lacks %q: %q", want, r.Env)
		}
	}
}

func TestToolCredentialsOnlyInFiles(t *testing.T) {
	tool := install(t, standard)
	for _, tc := range []struct {
		name, secret, flag, content string
		call                        scenario.Call
	}{
		{"login", "pw-secret", "--login-file", `{"password":"pw-secret","user":"operator"}`, basic},
		{"token", "tok-secret", "--token-file", "tok-secret", token},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := dump(t, tool, tc.call, "dump", "/x")
			if len(r.Files) != 1 || r.Files[0].Flag != tc.flag {
				t.Fatalf("files = %+v", r.Files)
			}
			f := r.Files[0]
			if f.Mode != "-rw-------" {
				t.Errorf("the file's mode is %s", f.Mode)
			}
			if tc.name == "login" {
				if !strings.Contains(f.Content, `"user":"operator"`) || !strings.Contains(f.Content, `"password":"pw-secret"`) {
					t.Errorf("the login file holds %q", f.Content)
				}
			} else if f.Content != tc.content {
				t.Errorf("the token file holds %q", f.Content)
			}
			for what, text := range map[string]string{"argv": strings.Join(r.Argv, "\x00"),
				"env": strings.Join(r.Env, "\x00"), "cmdline": r.Cmdline} {
				if strings.Contains(text, tc.secret) || strings.Contains(text, "operator") {
					t.Errorf("a credential is in the tool's %s", what)
				}
			}
			if r.CwdMode != "drwx------" {
				t.Errorf("the run directory's mode is %s", r.CwdMode)
			}
			if !slices.Equal(r.Entries, []string{filepath.Base(f.Path)}) {
				t.Errorf("the run directory holds %q, want the one file", r.Entries)
			}
			if _, err := os.Stat(r.Cwd); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("the run directory outlived the run: %v", err)
			}
		})
	}
}

func TestToolEnvironmentIsFixed(t *testing.T) {
	t.Setenv("CALLER_VARIABLE", "kept-from-caller")
	t.Setenv("TYTO_PASSWORD", "caller-secret")
	tool := install(t, standard+"  env: {LC_ALL: de_DE, EXTRA: one, SITE: \"{url}\"}\n")
	r := dump(t, tool, basic, "dump", "/x")
	want := []string{"EXTRA=one", "HOME=" + r.Cwd, "LC_ALL=de_DE", "NO_PROXY=*", "PATH=/usr/local/bin:/usr/bin:/bin",
		"SITE=https://bmc.test:8443", "TMPDIR=" + r.Cwd}
	slices.Sort(r.Env)
	if !slices.Equal(r.Env, want) {
		t.Fatalf("env = %q, want %q", r.Env, want)
	}
	plain := dump(t, install(t, standard), basic, "dump", "/x")
	if !slices.Contains(plain.Env, "LC_ALL=C") || len(plain.Env) != 5 {
		t.Errorf("without run.env the environment is %q", plain.Env)
	}
}

func TestToolRefusals(t *testing.T) {
	tool := install(t, strings.Replace(standard, `"--url", "{url}", "--host={addr}"`, `"{addr}"`, 1))
	for _, tc := range []struct {
		name string
		call scenario.Call
		want error
	}{
		{"no address", scenario.Call{Auth: "Basic", Login: basic.Login}, clients.ErrToolSubstitute},
		{"data that starts with a dash", withData(basic, "-1"), clients.ErrToolSubstitute},
		{"an address that would start an option", scenario.Call{Addr: "-x:1", Auth: "Basic", Login: basic.Login},
			clients.ErrToolSubstitute},
		{"a login with no user", scenario.Call{Addr: basic.Addr, Auth: "Basic", Login: scenario.Login{Password: "p"}},
			clients.ErrToolAuth},
		{"an authentication that is none", scenario.Call{Addr: basic.Addr, Auth: "Digest", Login: basic.Login},
			clients.ErrToolAuth},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ran, err := tool.Run(context.Background(), tc.call, "dump")
			if !errors.Is(err, tc.want) || ran.Out != nil {
				t.Fatalf("Run = %+v, %v; want %v", ran, err, tc.want)
			}
			if !strings.Contains(err.Error(), `"probe"`) {
				t.Errorf("the error does not name the tool: %v", err)
			}
		})
	}
	t.Run("an authentication the tool does not define", func(t *testing.T) {
		basicOnly := install(t, "  argv: [\"{args}\", \"{auth}\"]\n  auth: {basic: [--login-file, \"{login-file}\"]}\n")
		if _, err := basicOnly.Run(context.Background(), token, "dump"); !errors.Is(err, clients.ErrToolAuth) {
			t.Fatalf("Run = %v, want %v", err, clients.ErrToolAuth)
		}
		if _, err := basicOnly.Run(context.Background(), basic, "dump"); err != nil {
			t.Fatalf("the defined authentication failed: %v", err)
		}
	})
	t.Run("a tool that was never installed", func(t *testing.T) {
		if _, err := (clients.Tool{}).Run(context.Background(), basic, "dump"); !errors.Is(err, clients.ErrToolNotInstalled) {
			t.Fatalf("a zero Tool ran: %v", err)
		}
	})
}

func TestToolErrorsHoldNothingSecret(t *testing.T) {
	path, sum := prebuilt(t)
	tool, err := clients.InstallTool(context.Background(), makeRoost(t, "probe", prebuiltYAML(path, sum, standard), nil),
		"probe", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	// the hash still holds and the file runs no more, so the start fails with the call's login and arguments in hand
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = tool.Run(context.Background(), basic, "dump", "ARGUMENT-MARKER")
	if !errors.Is(err, clients.ErrToolStart) {
		t.Fatalf("Run = %v, want %v", err, clients.ErrToolStart)
	}
	for _, leak := range []string{"ARGUMENT-MARKER", "pw-secret", "operator", "bmc.test", "login.json"} {
		if strings.Contains(err.Error(), leak) {
			t.Errorf("the error holds %q: %v", leak, err)
		}
	}
}

func TestToolExit(t *testing.T) {
	tool := install(t, standard)
	ran, err := tool.Run(context.Background(), basic, "exit", "3")
	if err != nil || ran.Exit != 3 || ran.Status != 0 || ran.Cut || string(ran.Err) != "stderr-marker" {
		t.Fatalf("Run = %+v, %v", ran, err)
	}
	ran, err = tool.Run(context.Background(), basic, "exit", "0")
	if err != nil || ran.Exit != 0 {
		t.Fatalf("Run = %+v, %v", ran, err)
	}
}

func TestToolOutputBound(t *testing.T) {
	tool := install(t, standard)
	const limit = 4 << 20
	for _, tc := range []struct {
		name   string
		args   []string
		n      int
		cut    bool
		stream func(scenario.Ran) []byte
	}{
		{"stdout at the bound", []string{"flood", "4194304"}, limit, false, func(r scenario.Ran) []byte { return r.Out }},
		{"stdout past it", []string{"flood", "4194305"}, limit, true, func(r scenario.Ran) []byte { return r.Out }},
		{"stderr at the bound", []string{"flood", "4194304", "err"}, limit, false, func(r scenario.Ran) []byte { return r.Err }},
		{"stderr past it", []string{"flood", "4194305", "err"}, limit, true, func(r scenario.Ran) []byte { return r.Err }},
		{"far past it", []string{"flood", "67108864"}, limit, true, func(r scenario.Ran) []byte { return r.Out }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ran, err := tool.Run(context.Background(), basic, tc.args...)
			if err != nil || ran.Cut != tc.cut || len(tc.stream(ran)) != tc.n {
				t.Fatalf("Run = cut %v, %d bytes, %v; want cut %v, %d bytes", ran.Cut, len(tc.stream(ran)), err, tc.cut, tc.n)
			}
		})
	}
}

// runAsync runs the tool in the background, and gives what the run returned when it ends.
func runAsync(ctx context.Context, tool clients.Tool, args ...string) <-chan error {
	done := make(chan error, 1)
	go func() {
		_, err := tool.Run(ctx, basic, args...)
		done <- err
	}()
	return done
}

// ended is what a run returned, once it ended; the time only bounds a bug's hang.
func ended(t testing.TB, done <-chan error) error {
	t.Helper()
	select {
	case err := <-done:
		return err
	case <-time.After(30 * time.Second):
		t.Fatal("the run never ended")
	}
	return nil
}

func TestToolTimeout(t *testing.T) {
	t.Run("a tool past its timeout is killed", func(t *testing.T) {
		ran, err := install(t, standard+"  timeout: 300ms\n").Run(context.Background(), basic, "sleep")
		if !errors.Is(err, clients.ErrToolTimeout) || ran.Out != nil {
			t.Fatalf("Run = %+v, %v; want %v", ran, err, clients.ErrToolTimeout)
		}
	})
	t.Run("the caller's own cancellation is not a timeout", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, err := install(t, standard).Run(ctx, basic, "sleep")
		if !errors.Is(err, context.Canceled) || errors.Is(err, clients.ErrToolTimeout) {
			t.Fatalf("Run = %v, want context.Canceled", err)
		}
	})
	t.Run("a tool that exits 0 only after its time is out is a timeout too", func(t *testing.T) {
		clients.NoKill(t)
		ran, err := install(t, standard+"  timeout: 300ms\n").Run(context.Background(), basic, "nap", "1500")
		if !errors.Is(err, clients.ErrToolTimeout) || ran.Exit != 0 || ran.Out != nil {
			t.Fatalf("Run = %+v, %v; want %v", ran, err, clients.ErrToolTimeout)
		}
	})
	t.Run("a tool inside its timeout is not", func(t *testing.T) {
		if _, err := install(t, standard+"  timeout: 1m\n").Run(context.Background(), basic, "exit", "0"); err != nil {
			t.Fatal(err)
		}
	})
	// a run whose outputs a live process held would wait out the whole delay, so a run that ends shows the group died
	t.Run("the timeout kills a grandchild holding the output", func(t *testing.T) {
		clients.WaitAfterKill(t, time.Hour)
		fifo, held, gone := watch(t)
		err := ended(t, runAsync(context.Background(), install(t, standard+"  timeout: 1s\n"), "grandchild", fifo))
		if !errors.Is(err, clients.ErrToolTimeout) {
			t.Fatalf("Run = %v, want %v", err, clients.ErrToolTimeout)
		}
		select {
		case <-held:
			within(t, gone, "the grandchild's death")
		default: // the timeout came before the grandchild did
		}
	})
	t.Run("the caller's cancellation kills the group", func(t *testing.T) {
		clients.WaitAfterKill(t, time.Hour)
		fifo, held, gone := watch(t)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		done := runAsync(ctx, install(t, standard), "grandchild", fifo)
		within(t, held, "the grandchild holding the outputs")
		cancel()
		if err := ended(t, done); !errors.Is(err, context.Canceled) {
			t.Fatalf("Run = %v, want context.Canceled", err)
		}
		within(t, gone, "the grandchild's death")
	})
}

func TestToolLeftChild(t *testing.T) {
	clients.WaitAfterKill(t, 100*time.Millisecond)
	fifo, held, gone := watch(t)
	done := runAsync(context.Background(), install(t, standard), "leave", fifo)
	within(t, held, "the child holding the outputs")
	err := ended(t, done)
	if !errors.Is(err, clients.ErrToolHeld) || errors.Is(err, clients.ErrToolTimeout) {
		t.Fatalf("Run = %v; want %v", err, clients.ErrToolHeld)
	}
	within(t, gone, "the child's death")
}

func TestToolRunDirectoryRemoved(t *testing.T) {
	for _, tc := range []struct {
		name string
		run  string
		args []string
	}{
		{"after a run", standard, []string{"exit", "0"}},
		{"after a failed run", standard, []string{"exit", "3"}},
		{"after a timeout", standard + "  timeout: 300ms\n", []string{"sleep"}},
		{"when the tool takes its home's write away", standard, []string{"lock", "home"}},
		{"when the tool takes a directory's read and write away", standard, []string{"lock", "tree"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tool := install(t, tc.run)
			tmp := t.TempDir()
			t.Cleanup(func() { _ = clients.RemoveTree(tmp) }) // a failed case may leave what the tool locked
			t.Setenv("TMPDIR", tmp)
			if _, err := tool.Run(context.Background(), basic, tc.args...); err != nil &&
				!errors.Is(err, clients.ErrToolTimeout) {
				t.Fatal(err)
			}
			if es, _ := os.ReadDir(tmp); len(es) != 0 {
				t.Fatalf("the run left %d entries", len(es))
			}
		})
	}
	t.Run("a directory that cannot be removed fails the run", func(t *testing.T) {
		tool := install(t, standard)
		tmp := filepath.Join(t.TempDir(), "tmp")
		if err := os.Mkdir(tmp, 0o700); err != nil {
			t.Fatal(err)
		}
		t.Setenv("TMPDIR", tmp)
		t.Cleanup(func() { _ = clients.RemoveTree(tmp) })
		ran, err := tool.Run(context.Background(), basic, "lock", "parent")
		if !errors.Is(err, clients.ErrToolLeft) || ran.Out != nil {
			t.Fatalf("Run = %+v, %v; want %v", ran, err, clients.ErrToolLeft)
		}
		es, _ := os.ReadDir(tmp)
		if len(es) != 1 {
			t.Fatalf("the run left %d entries", len(es))
		}
		if _, err := os.Stat(filepath.Join(tmp, es[0].Name(), "login.json")); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("the login file outlived the run: %v", err)
		}
	})
}

// doneContext is a context that panics where the run asks whether it is done, once the run's directory exists.
type doneContext struct {
	context.Context
	tmp    string
	sawDir *bool
}

func (c doneContext) Done() <-chan struct{} {
	if es, _ := os.ReadDir(c.tmp); len(es) > 0 {
		*c.sawDir = true
		panic("the run panics")
	}
	return c.Context.Done()
}

func TestToolRunDirectoryGoneAfterPanic(t *testing.T) {
	tool := install(t, standard)
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	var saw bool
	func() {
		defer func() { _ = recover() }()
		_, _ = tool.Run(doneContext{context.Background(), tmp, &saw}, basic, "dump")
	}()
	if !saw {
		t.Fatal("the run never made its directory before the panic")
	}
	if es, _ := os.ReadDir(tmp); len(es) != 0 {
		t.Fatalf("the run directory outlived the panic: %d entries", len(es))
	}
}
