// SPDX-License-Identifier: BSD-3-Clause

package roostrun

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sineferro/tyto/scenario"
	"github.com/sineferro/tyto/testing/clients"
)

const toolRun = "run:\n  argv: [\"{auth}\", --url, \"{url}\", \"{args}\"]\n" +
	"  auth: {basic: [--login-file, \"{login-file}\"]}\noutput: text\n"

// withTool is a copy of the test roost holding the prebuilt tool name, a script that appends its arguments to the
// file it returns and exits as script says, and a scenario of the same name that runs the tool with expect.
func withTool(t *testing.T, name, script, expect string) (dir, marker string) {
	t.Helper()
	dir = copied(t)
	marker = filepath.Join(t.TempDir(), "args")
	exe := filepath.Join(t.TempDir(), "tool")
	body := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> " + marker + "\n" + script + "\n"
	if err := os.WriteFile(exe, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(body))
	tool := "apiVersion: roost/v1\nkind: Tool\nprebuilt:\n  path: " + exe + "\n  sha256: " + hex.EncodeToString(sum[:]) + "\n" +
		toolRun
	put(t, dir, "tools/"+name+".yaml", tool)
	put(t, dir, "scenarios/"+name+".yaml", "apiVersion: roost/v1\nkind: Scenario\nneeds: [reset]\nstart: {bundle: b1}\nsteps:\n"+
		"  - {client: {tool: "+name+", auth: basic, args: [get, "+"\"{root}\"], expect: "+expect+"}}\n")
	return dir, marker
}

func put(t *testing.T, dir, rel, body string) {
	t.Helper()
	p := filepath.Join(dir, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestRoostTools(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	t.Run("a scenario that names a roost tool runs it, with the node's address, where it applies", func(t *testing.T) {
		dir, marker := withTool(t, "mytool", "exit 0", "{exit: 0}")
		rs, err := ran(t, Options{Roost: dir, Scenarios: []string{"mytool"}})
		if err != nil {
			t.Fatal(err)
		}
		want(t, one(t, rs, "mytool", "levels"), Pass, "")
		got, err := os.ReadFile(marker)
		if err != nil {
			t.Fatalf("the tool never ran: %v", err)
		}
		lines := strings.Split(strings.TrimSpace(string(got)), "\n")
		_, at, _ := strings.Cut(lines[0], "--url https://")
		at, _, _ = strings.Cut(at, " ")
		if addr, err := netip.ParseAddrPort(at); len(lines) != 1 || err != nil || !addr.Addr().IsLoopback() ||
			!strings.HasSuffix(lines[0], " get /redfish/v1") {
			t.Errorf("the tool was run as %q", got)
		}
	})
	t.Run("what the tool does is judged: another exit than the step expects fails", func(t *testing.T) {
		dir, _ := withTool(t, "mytool", "exit 3", "{exit: 0}")
		rs, err := ran(t, Options{Roost: dir, Scenarios: []string{"mytool"}})
		if err != nil {
			t.Fatal(err)
		}
		want(t, one(t, rs, "mytool", "levels"), Fail, "step 0 check 0: exit")
	})
	t.Run("text the tool printed is judged by contains, present and absent", func(t *testing.T) {
		dir, _ := withTool(t, "mytool", "echo PowerState=On", "{exit: 0, contains: [PowerState=On]}")
		rs, err := ran(t, Options{Roost: dir, Scenarios: []string{"mytool"}})
		if err != nil {
			t.Fatal(err)
		}
		want(t, one(t, rs, "mytool", "levels"), Pass, "")
		dir, _ = withTool(t, "mytool", "echo PowerState=Off", "{exit: 0, contains: [PowerState=On]}")
		rs, err = ran(t, Options{Roost: dir, Scenarios: []string{"mytool"}})
		if err != nil {
			t.Fatal(err)
		}
		want(t, one(t, rs, "mytool", "levels"), Fail, "step 0 check 1: contains")
	})
	t.Run("output is judged by the roost's golden, and a mismatch names it, quoting neither", func(t *testing.T) {
		dir, _ := withTool(t, "mytool", "echo PLANTED-OUT; echo b", "{exit: 0, golden: g}")
		put(t, dir, "goldens/g", "\nPLANTED-OUT\nb\n\n")
		rs, err := ran(t, Options{Roost: dir, Scenarios: []string{"mytool"}})
		if err != nil {
			t.Fatal(err)
		}
		want(t, one(t, rs, "mytool", "levels"), Pass, "")
		put(t, dir, "goldens/g", "PLANTED-GOLDEN\n")
		rs, err = ran(t, Options{Roost: dir, Scenarios: []string{"mytool"}})
		if err != nil {
			t.Fatal(err)
		}
		want(t, one(t, rs, "mytool", "levels"), Fail, "step 0 check 1: golden g")
	})
	t.Run("a tool and a built-in client of one name are two clients: the step's key says which", func(t *testing.T) {
		dir, marker := withTool(t, "gofish", "exit 0", "{exit: 0}")
		rs, err := ran(t, Options{Roost: dir, Scenarios: []string{"gofish"}})
		if err != nil {
			t.Fatal(err)
		}
		want(t, one(t, rs, "gofish", "levels"), Pass, "")
		if _, err := os.Stat(marker); err != nil {
			t.Errorf("the roost's tool did not run: %v", err)
		}
	})
	t.Run("a tool the roost does not define is unavailable", func(t *testing.T) {
		dir, marker := withTool(t, "mytool", "exit 0", "{exit: 0}")
		if err := os.Remove(filepath.Join(dir, "tools", "mytool.yaml")); err != nil {
			t.Fatal(err)
		}
		rs, err := ran(t, Options{Roost: dir, Scenarios: []string{"mytool"}})
		if err != nil {
			t.Fatal(err)
		}
		want(t, one(t, rs, "mytool", "levels"), Fail, "unavailable")
		if _, err := os.Stat(marker); err == nil {
			t.Error("a tool ran")
		}
	})
	t.Run("a tool file the roost holds that is not a valid tool fails the install, and nothing ran", func(t *testing.T) {
		dir, marker := withTool(t, "mytool", "exit 0", "{exit: 0}")
		put(t, dir, "tools/mytool.yaml", "apiVersion: roost/v1\nkind: Tool\noutput: text\n")
		rs, err := ran(t, Options{Roost: dir, Scenarios: []string{"mytool"}})
		if err != nil {
			t.Fatal(err)
		}
		want(t, one(t, rs, "mytool", "levels"), Fail, "client install failed")
		if _, err := os.Stat(marker); err == nil {
			t.Error("a tool ran")
		}
	})
	t.Run("a tool that fails to build is a failure, not a pend", func(t *testing.T) {
		dir, _ := withTool(t, "mytool", "exit 0", "{exit: 0}")
		put(t, dir, "tools/mytool.yaml",
			"apiVersion: roost/v1\nkind: Tool\nbuild:\n  steps: [[sh, -c, \"exit 1\"]]\n  exe: tool\n"+toolRun)
		rs, err := ran(t, Options{Roost: dir, Scenarios: []string{"mytool"}})
		if err != nil {
			t.Fatal(err)
		}
		want(t, one(t, rs, "mytool", "levels"), Fail, "client install failed")
	})
	t.Run("a tool whose pin does not hold is a failure, and nothing ran", func(t *testing.T) {
		dir, marker := withTool(t, "mytool", "exit 0", "{exit: 0}")
		b, err := os.ReadFile(filepath.Join(dir, "tools", "mytool.yaml"))
		if err != nil {
			t.Fatal(err)
		}
		i := strings.Index(string(b), "sha256: ") + len("sha256: ")
		put(t, dir, "tools/mytool.yaml", string(b[:i])+strings.Repeat("0", 64)+string(b[i+64:]))
		rs, err := ran(t, Options{Roost: dir, Scenarios: []string{"mytool"}})
		if err != nil {
			t.Fatal(err)
		}
		want(t, one(t, rs, "mytool", "levels"), Fail, "client install failed")
		if _, err := os.Stat(marker); err == nil {
			t.Error("the tool ran")
		}
	})
	t.Run("a tool is installed for a machine the scenario applies to, and for no other", func(t *testing.T) {
		dir, _ := withTool(t, "mytool", "exit 0", "{exit: 0}")
		b, err := os.ReadFile(filepath.Join(dir, "scenarios", "mytool.yaml"))
		if err != nil {
			t.Fatal(err)
		}
		put(t, dir, "scenarios/nowhere.yaml", strings.Replace(string(b), "needs: [reset]", "needs: [ports]", 1))
		was := toolInstall
		t.Cleanup(func() { toolInstall = was })
		for _, c := range []struct {
			scenario string
			wantRuns int
		}{{"nowhere", 0}, {"mytool", 1}} {
			tried := 0
			toolInstall = func(context.Context, string, string, string) (clients.Tool, error) {
				tried++
				return clients.Tool{}, nil
			}
			if _, err := ran(t, Options{Roost: dir, Scenarios: []string{c.scenario}}); err != nil {
				t.Fatal(err)
			}
			if tried != c.wantRuns {
				t.Errorf("%s: the install ran %d times, want %d", c.scenario, tried, c.wantRuns)
			}
		}
	})
}

func TestRegistryTool(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	was, wasBmclib := toolInstall, bmclibInstall
	t.Cleanup(func() { toolInstall, bmclibInstall = was, wasBmclib })
	installs := map[string]int{}
	toolInstall = func(_ context.Context, dir, name, _ string) (clients.Tool, error) {
		installs[dir+" "+name]++
		return clients.Tool{}, nil
	}
	t.Run("an install is made once for a roost and a name, and again for another of either", func(t *testing.T) {
		reg := NewRegistry()
		for range 3 {
			if _, err := reg.Tool(t.Context(), "a", "x"); err != nil {
				t.Fatal(err)
			}
		}
		for _, k := range [][2]string{{"a", "y"}, {"b", "x"}} {
			if _, err := reg.Tool(t.Context(), k[0], k[1]); err != nil {
				t.Fatal(err)
			}
		}
		for k, n := range installs {
			if n != 1 {
				t.Errorf("%q installed %d times", k, n)
			}
		}
		if len(installs) != 3 {
			t.Errorf("installs = %v, want three", installs)
		}
	})
	t.Run("a built-in client and a tool of one name are two clients", func(t *testing.T) {
		toolInstall = func(context.Context, string, string, string) (clients.Tool, error) { return clients.Tool{}, nil }
		bmclibInstall = func(context.Context) (clients.Bmclib, string, error) { return clients.Bmclib{}, "", nil }
		reg := NewRegistry()
		for _, name := range []string{"gofish", "bmclib"} {
			builtin, err := reg.Client(t.Context(), name)
			if err != nil {
				t.Fatal(err)
			}
			tool, err := reg.Tool(t.Context(), "a", name)
			if err != nil {
				t.Fatal(err)
			}
			if _, ok := tool.(clients.Tool); !ok || builtin == tool {
				t.Errorf("%s: the tool is %T and the built-in %T, want a tool distinct from the built-in", name, tool, builtin)
			}
		}
	})
	t.Run("a tool's install has no deadline of the registry's, where a built-in's has one", func(t *testing.T) {
		var toolBound, builtinBound bool
		toolInstall = func(ctx context.Context, _, _, _ string) (clients.Tool, error) {
			_, toolBound = ctx.Deadline()
			return clients.Tool{}, nil
		}
		bmclibInstall = func(ctx context.Context) (clients.Bmclib, string, error) {
			_, builtinBound = ctx.Deadline()
			return clients.Bmclib{}, "", nil
		}
		reg := NewRegistry()
		if _, err := reg.Tool(t.Context(), "a", "x"); err != nil {
			t.Fatal(err)
		}
		if _, err := reg.Client(t.Context(), "bmclib"); err != nil {
			t.Fatal(err)
		}
		if toolBound || !builtinBound {
			t.Errorf("deadlines: tool %v, built-in %v; want none for the tool, one for the built-in", toolBound, builtinBound)
		}
	})
	t.Run("a failure is remembered", func(t *testing.T) {
		clear(installs)
		bad := errors.New("build said no")
		toolInstall = func(context.Context, string, string, string) (clients.Tool, error) {
			installs["bad"]++
			return clients.Tool{}, bad
		}
		reg := NewRegistry()
		for range 2 {
			if _, err := reg.Tool(t.Context(), "a", "x"); !errors.Is(err, bad) {
				t.Errorf("err = %v", err)
			}
		}
		if installs["bad"] != 1 {
			t.Errorf("installed %d times", installs["bad"])
		}
	})
	t.Run("a built tool is cached in the user's cache, where Close leaves it", func(t *testing.T) {
		cache, tmp := t.TempDir(), t.TempDir()
		t.Setenv("XDG_CACHE_HOME", cache)
		t.Setenv("TMPDIR", tmp)
		var root string
		toolInstall = func(_ context.Context, _, _, r string) (clients.Tool, error) { root = r; return clients.Tool{}, nil }
		reg := NewRegistry()
		if _, err := reg.Tool(t.Context(), "a", "x"); err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(root, cache) {
			t.Fatalf("cache root %q is not under the user's cache", root)
		}
		reg.Close()
		if _, err := os.Stat(root); err != nil {
			t.Errorf("Close removed the cache: %v", err)
		}
	})
	t.Run("without a writable user cache, a temp one is used, which Close removes, read-only parts too", func(t *testing.T) {
		tmp := t.TempDir()
		t.Setenv("XDG_CACHE_HOME", "")
		t.Setenv("HOME", "")
		t.Setenv("TMPDIR", tmp)
		var root string
		toolInstall = func(_ context.Context, _, _, r string) (clients.Tool, error) {
			root = r
			locked := filepath.Join(r, "entry", "install")
			if err := os.MkdirAll(locked, 0o700); err != nil {
				return clients.Tool{}, err
			}
			if err := os.WriteFile(filepath.Join(locked, "tool"), nil, 0o600); err != nil {
				return clients.Tool{}, err
			}
			return clients.Tool{}, os.Chmod(locked, 0o500)
		}
		reg := NewRegistry()
		if _, err := reg.Tool(t.Context(), "a", "x"); err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(root, tmp) {
			t.Fatalf("cache root %q is not under the temp directory", root)
		}
		reg.Close()
		if left, _ := os.ReadDir(tmp); len(left) != 0 {
			t.Errorf("%d entries left", len(left))
		}
	})
	t.Run("an install the context cut short is made again", func(t *testing.T) {
		clear(installs)
		toolInstall = func(ctx context.Context, _, _, _ string) (clients.Tool, error) {
			installs["c"]++
			return clients.Tool{}, ctx.Err()
		}
		reg := NewRegistry()
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if _, err := reg.Tool(ctx, "a", "x"); !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v", err)
		}
		if _, err := reg.Tool(t.Context(), "a", "x"); err != nil || installs["c"] != 2 {
			t.Errorf("err = %v after %d installs", err, installs["c"])
		}
	})
}

var _ scenario.Client = clients.Tool{}
