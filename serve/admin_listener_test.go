// SPDX-License-Identifier: BSD-3-Clause

package serve

import (
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/inventory"
)

// Each start that has something wrong with the operator listener is refused, and leaves what was there as it was.
func TestAdminStartRefusals(t *testing.T) {
	dir := testkit.SocketDir(t)
	at := func(name string) string { return filepath.Join(dir, name) }
	testkit.Must(t, os.WriteFile(at("file"), []byte("kept"), 0o600))
	testkit.Must(t, os.WriteFile(at("bad"), []byte("MARKED"), 0o600))
	testkit.Must(t, os.Chmod(at("bad"), 0o644))
	other, err := net.Listen("unix", at("other"))
	testkit.Must(t, err)
	defer other.Close()
	long := at(strings.Repeat("s", 120))
	before, err := os.ReadDir(dir)
	testkit.Must(t, err)

	for name, c := range map[string]struct {
		code int
		args []string
		says string
	}{
		"the socket of another program":             {2, []string{"--admin-addr", "unix:" + at("other")}, "another program"},
		"a file where the socket goes":              {2, []string{"--admin-addr", "unix:" + at("file")}, at("file")},
		"a socket by a path that is not whole":      {2, []string{"--admin-addr", "unix:a.sock"}, "unix:a.sock"},
		"a socket with no file":                     {2, []string{"--admin-addr", "unix:@tyto"}, "unix:@tyto"},
		"a path too long for a socket":              {2, []string{"--admin-addr", "unix:" + long}, "usable"},
		"a token file that is short and open too":   {4, []string{"--admin-token-file", at("bad")}, "chmod 600"},
		"tokens that may only read, open to others": {4, []string{"--admin-read-token-file", at("bad")}, "chmod 600"},
		"a token file in no directory":              {2, []string{"--admin-token-file", at("none/token")}, "no such file"},
	} {
		t.Run(name, func(t *testing.T) {
			code, stdout, stderr := ranServe(t, rootDump(t), append([]string{"--replay", "x"}, replayedAt(c.args...)...)...)
			if code != c.code || stdout != "" || !strings.Contains(stderr, c.says) || strings.Contains(stderr, "MARKED") {
				t.Errorf("exit %d, stdout %q, stderr %q; want %d and %q", code, stdout, stderr, c.code, c.says)
			}
		})
	}
	if after, err := os.ReadDir(dir); err != nil || len(after) != len(before) {
		t.Errorf("the refusals left %v (%v), want %v", after, err, before)
	}
	if b, err := os.ReadFile(at("file")); err != nil || string(b) != "kept" {
		t.Errorf("the file holds %q (%v)", b, err)
	}
	c, err := net.Dial("unix", at("other"))
	testkit.Must(t, err)
	c.Close()
}

// The socket is its owner's alone whatever the umask, and goes with the node.
func TestAdminSocket(t *testing.T) {
	was := syscall.Umask(0)
	defer syscall.Umask(was)
	sock := filepath.Join(testkit.SocketDir(t), "a")
	t.Run("served", func(t *testing.T) {
		lines, _ := untokened(t, 1, true, replayedAt("--admin-addr", "unix:"+sock)...)
		if lines[1] != "admin unix:"+sock {
			t.Errorf("serve printed %q, want the address as --admin-addr took it", lines[1])
		}
		if fi, err := os.Lstat(sock); err != nil || fi.Mode() != os.ModeSocket|0o600 {
			t.Errorf("the socket is %v (%v), want mode 0600", fi, err)
		}
	})
	if _, err := os.Lstat(sock); !os.IsNotExist(err) {
		t.Errorf("the socket outlives the node: %v", err)
	}
}

// A token file that is not there is made, its owner's alone, and no log tells its token.
func TestTokenFileIsMade(t *testing.T) {
	path := filepath.Join(t.TempDir(), "token")
	records := filepath.Join(t.TempDir(), "records")
	cert, key, client := pair(t, "tcp", "")
	m := volume(t, map[string]string{"cert": cert, "key": key})
	lines, stderr := untokened(t, 1, false, replayedAt("--admin-token-file", path, "--inventory", records,
		"--admin-cert", m.at("cert"), "--admin-key", m.at("key"))...)
	fi, err := os.Stat(path)
	testkit.Must(t, err)
	b, err := os.ReadFile(path)
	testkit.Must(t, err)
	token := strings.TrimSpace(string(b))
	if fi.Mode() != 0o600 || strings.Contains(stderr.String(), token) {
		t.Errorf("the file has mode %v, stderr tells %q; want 0600 and no token", fi.Mode(), stderr)
	}
	if got := answered(t, client, "https://"+adminOf(t, lines[1]), token); got != http.StatusOK {
		t.Errorf("the token in the file is answered %d, want 200", got)
	}
	var got []inventory.Record
	b, err = os.ReadFile(records)
	testkit.Must(t, err)
	if err := json.Unmarshal(b, &got); err != nil || len(got) != 1 || !got[0].APITLS {
		t.Errorf("the inventory is %s (%v), want the operator API over TLS", b, err)
	}
}

// OPTIONS * needs the token as any request does: net/http would answer it by itself.
func TestAdminOptionsStar(t *testing.T) {
	t.Run("T-MODEL-089", func(t *testing.T) {
		lines, _ := printing(t, func(k string) (string, bool) { return firstToken, k == "TYTO_ADMIN_TOKEN" }, 2, replayedAt()...)
		for auth, want := range map[string]string{"": "401", "Authorization: Bearer wrong\r\n": "401",
			"Authorization: Bearer " + firstToken + "\r\n": "404"} {
			got := said(t, adminOf(t, lines[1]), "OPTIONS * HTTP/1.1\r\nHost: x\r\n"+auth+"Connection: close\r\n\r\n")
			if !strings.HasPrefix(got, "HTTP/1.1 "+want+" ") {
				t.Errorf("OPTIONS * with %q is answered %q, want %s", auth, got, want)
			}
		}
	})
}
