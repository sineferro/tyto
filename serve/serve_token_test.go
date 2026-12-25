// SPDX-License-Identifier: BSD-3-Clause

package serve

import (
	"bufio"
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sineferro/roost/clock"
	"github.com/sineferro/roost/program/cli"
	"github.com/sineferro/roost/testing/testkit"
)

// untokened serves nodes of a replay with no operator token in the environment until the test ends, and returns what
// it printed, up to the last address of the nodes and, where token says one is due, the line after it.
func untokened(t *testing.T, nodes int, token bool, args ...string) (lines []string, stderr *guardedBuffer) {
	t.Helper()
	want := 2 * nodes
	if token {
		want++
	}
	return printing(t, nil, want, args...)
}

// printing serves a replay with the environment getenv reads until the test ends, and returns the first want lines it
// printed.
func printing(t *testing.T, getenv func(string) (string, bool), want int, args ...string) (lines []string,
	stderr *guardedBuffer) {
	t.Helper()
	set, _, err := cli.Parse(Flags, capturedAs(replayed(append([]string{"--replay", "x"}, args...), rootDump(t))))
	testkit.Must(t, err)
	out, w := io.Pipe()
	stderr = &guardedBuffer{}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		err := Main(ctx, Env{Stdout: w, Stderr: stderr, Clock: clock.NewDriven(epoch), Getenv: getenv}, set)
		w.Close()
		done <- err
	}()
	t.Cleanup(func() {
		cancel()
		_, _ = io.Copy(io.Discard, out)
		if err := <-done; err != nil {
			t.Errorf("serve ended with %v (stderr %q)", err, stderr.String())
		}
	})
	for sc := bufio.NewScanner(out); len(lines) < want; lines = append(lines, sc.Text()) {
		if !sc.Scan() {
			t.Fatalf("serve printed %q, want %d lines; stderr %q", lines, want, stderr.String())
		}
	}
	return lines, stderr
}

func TestDrawnToken(t *testing.T) {
	statusOf := func(t *testing.T, admin, token string) (int, string) {
		t.Helper()
		req, err := http.NewRequest(http.MethodGet, "http://"+admin+"/admin/v1/status", nil)
		testkit.Must(t, err)
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := http.DefaultClient.Do(req)
		testkit.Must(t, err)
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		testkit.Must(t, err)
		return resp.StatusCode, string(body)
	}
	t.Run("on loopback one is drawn, told once after the addresses, and told nowhere else", func(t *testing.T) {
		inventory := filepath.Join(t.TempDir(), "inventory")
		lines, stderr := untokened(t, 2, true, "--addr", testkit.Loopback(), "--admin-addr", testkit.Loopback(),
			"--ipmi-addr", testkit.Loopback(), "--count", "2", "--inventory", inventory)
		name, token, _ := strings.Cut(lines[4], " ")
		if name != "token" || len(token) < 26 || strings.Count(strings.Join(lines, "\n"), token) != 1 {
			t.Fatalf("printed %q, want one token line of 26 characters or more after the addresses", lines)
		}
		_, admin, _ := strings.Cut(lines[1], " ")
		code, status := statusOf(t, admin, token)
		if code != http.StatusOK {
			t.Errorf("status with the drawn token = %d", code)
		}
		if refused, _ := statusOf(t, admin, token+"x"); refused != http.StatusUnauthorized {
			t.Errorf("status with another token = %d, want 401", refused)
		}
		written, err := os.ReadFile(inventory)
		testkit.Must(t, err)
		for where, text := range map[string]string{"standard error": stderr.String(), "status": status,
			"the inventory": string(written)} {
			if strings.Contains(text, token) {
				t.Errorf("%s holds the drawn token", where)
			}
		}
	})
	t.Run("each run draws its own", func(t *testing.T) {
		args := []string{"--addr", testkit.Loopback(), "--ipmi-addr", testkit.Loopback(), "--admin-addr", "[::1]:0"}
		first, _ := untokened(t, 1, true, args...)
		args[len(args)-1] = "unix:" + filepath.Join(t.TempDir(), "a")
		second, _ := untokened(t, 1, true, args...)
		if first[2] == second[2] || !strings.HasPrefix(second[2], "token ") {
			t.Errorf("two runs printed %q and %q", first[2], second[2])
		}
	})
	t.Run("on any other address the token is the environment's to set, exit 2", func(t *testing.T) {
		t.Setenv("TYTO_ADMIN_TOKEN", "")
		testkit.Must(t, os.Unsetenv("TYTO_ADMIN_TOKEN"))
		for _, addr := range []string{":0", "0.0.0.0:0", "[::]:0", "localhost:0", "192.0.2.1:0", "nonsense"} {
			code, stdout, stderr := ranServe(t, rootDump(t), "--replay", "x", "--addr", testkit.Loopback(), "--admin-addr", addr)
			if code != 2 || stdout != "" || !strings.Contains(stderr, "set TYTO_ADMIN_TOKEN") {
				t.Errorf("%s: exit %d, stdout %q, stderr %q; want 2 and the token asked for", addr, code, stdout, stderr)
			}
		}
	})
}
