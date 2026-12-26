// SPDX-License-Identifier: BSD-3-Clause

package serve

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/roost/program/exit"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/internal/tlscert"
)

const (
	firstToken  = "the-first-operator-token"
	secondToken = "the-second-operator-token"
)

// mounted is a directory of files that are replaced as those of a mounted volume are: each name is a symlink through one
// to the directory of a version, and that one is swapped.
type mounted struct {
	dir      string
	versions int
	mode     os.FileMode // of the files of the next version
}

// volume is a mounted directory that holds files, by name.
func volume(t *testing.T, files map[string]string) *mounted {
	t.Helper()
	m := &mounted{dir: t.TempDir(), mode: 0o600}
	m.put(t, files)
	for name := range files {
		testkit.Must(t, os.Symlink(filepath.Join("..data", name), m.at(name)))
	}
	return m
}

func (m *mounted) at(name string) string { return filepath.Join(m.dir, name) }

// put has the directory hold files, and no other, from one instant on.
func (m *mounted) put(t *testing.T, files map[string]string) {
	t.Helper()
	m.versions++
	version := "..v" + strings.Repeat("i", m.versions)
	testkit.Must(t, os.Mkdir(m.at(version), 0o700))
	for name, text := range files {
		path := filepath.Join(m.at(version), name)
		testkit.Must(t, os.WriteFile(path, []byte(text), 0o600))
		testkit.Must(t, os.Chmod(path, m.mode))
	}
	testkit.Must(t, os.Symlink(version, m.at("..new")))
	testkit.Must(t, os.Rename(m.at("..new"), m.at("..data")))
}

// adminOf is the address of the operator listener that a line serve printed tells.
func adminOf(t *testing.T, line string) string {
	t.Helper()
	addr, ok := strings.CutPrefix(line, "admin ")
	if !ok {
		t.Fatalf("serve printed %q, want an operator listener's address", line)
	}
	return addr
}

// answered is the status that client gets from the operator listener at base for token.
func answered(t *testing.T, client *http.Client, base, token string) int {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, base+"/admin/v1/status", nil)
	testkit.Must(t, err)
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := client.Do(req)
	testkit.Must(t, err)
	resp.Body.Close()
	return resp.StatusCode
}

// replayedAt is the command line of a replay whose listeners take any free port, with more after it.
func replayedAt(more ...string) []string {
	return append([]string{"--addr", testkit.Loopback(), "--admin-addr", testkit.Loopback(), "--ipmi-addr",
		testkit.Loopback()}, more...)
}

func TestTokenFile(t *testing.T) {
	t.Run("a new token takes the place of the old, and a bad file leaves the last good one, told of once", func(t *testing.T) {
		const most = 64 << 10
		m := volume(t, map[string]string{"token": firstToken + strings.Repeat("\n", most-len(firstToken)-6) + " \t\r\n\v\f"})
		lines, stderr := untokened(t, 2, false, replayedAt("--count", "2", "--admin-token-file", m.at("token"))...)
		nodes := []string{"http://" + adminOf(t, lines[1]), "http://" + adminOf(t, lines[3])}
		good := func(when, token, old string) {
			t.Helper()
			for _, node := range nodes {
				if got := answered(t, http.DefaultClient, node, token); got != 200 {
					t.Errorf("%s: its token is answered %d, want 200", when, got)
				}
				if got := answered(t, http.DefaultClient, node, old); got != 401 {
					t.Errorf("%s: the token not in use is answered %d, want 401", when, got)
				}
			}
		}
		good("at the start", firstToken, secondToken)
		m.put(t, map[string]string{"token": secondToken})
		good("once replaced", secondToken, firstToken)
		started := stderr.String()

		const kept = "; the last good one stays in use\n"
		const short = "tyto serve: --admin-token-file holds no token of at least 16 bytes on one line" + kept
		const gone = "tyto serve: --admin-token-file names no regular file of at most 64 KiB that can be read" + kept
		m.put(t, map[string]string{"token": "MARKED-short\n"})
		good("while too short", secondToken, "MARKED-short")
		m.put(t, nil)
		good("while gone after that", secondToken, firstToken)
		if got := strings.TrimPrefix(stderr.String(), started); got != short {
			t.Errorf("stderr tells %q of a file that went bad and stayed so, want %q", got, short)
		}
		m.put(t, map[string]string{"token": firstToken})
		good("once good again", firstToken, secondToken)
		m.put(t, nil)
		good("while gone", firstToken, secondToken)
		m.put(t, map[string]string{"token": firstToken})
		good("once back", firstToken, secondToken)
		m.mode = 0o644
		m.put(t, map[string]string{"token": secondToken})
		good("while open to others", firstToken, secondToken)
		want := short + gone + "tyto serve: --admin-token-file names " + m.at("token") + ", which is open to its group or " +
			"others: chmod 600, or give --insecure-files" + kept
		if got := strings.TrimPrefix(stderr.String(), started); got != want {
			t.Errorf("stderr tells %q of a file that went bad three times, want %q", got, want)
		}
		if all := stderr.String(); strings.Contains(all, firstToken) || strings.Contains(all, secondToken) {
			t.Error("stderr holds a token")
		}
	})
	t.Run("white space at the end of the environment's token is no part of it", func(t *testing.T) {
		lines, _ := printing(t, func(k string) (string, bool) { return firstToken + " \n", k == "TYTO_ADMIN_TOKEN" }, 2,
			replayedAt()...)
		if got := answered(t, http.DefaultClient, "http://"+adminOf(t, lines[1]), firstToken); got != 200 {
			t.Errorf("the token without it is answered %d, want 200", got)
		}
	})
	t.Run("a token that is given is not told", func(t *testing.T) {
		m := volume(t, map[string]string{"token": firstToken})
		_, _, _, many, err := settings(Env{}, map[string]string{"replay": t.TempDir(), "admin-token-file": m.at("token")})
		if err != nil || many.drawn {
			t.Errorf("drawn %v, %v; want the file's token taken as one given", many.drawn, err)
		}
	})
}

// listenerName is the name that the certificates of these tests are for.
const listenerName = "operator.example"

// pair is a new certificate for the operator listener and its key, as the files hold them, and a client that trusts that
// certificate alone and dials at, or the address asked for where at is empty, afresh for each request.
func pair(t *testing.T, network, at string) (cert, key string, client *http.Client) {
	t.Helper()
	c, err := tlscert.SelfSigned(x509.Certificate{DNSNames: []string{listenerName}, NotBefore: time.Unix(0, 0),
		NotAfter: time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC)})
	testkit.Must(t, err)
	leaf, err := x509.ParseCertificate(c.Certificate[0])
	testkit.Must(t, err)
	der, err := x509.MarshalPKCS8PrivateKey(c.PrivateKey)
	testkit.Must(t, err)
	roots := x509.NewCertPool()
	roots.AddCert(leaf)
	client = &http.Client{Timeout: failsafe, Transport: &http.Transport{DisableKeepAlives: true,
		TLSClientConfig: &tls.Config{RootCAs: roots, ServerName: listenerName},
		DialContext: func(ctx context.Context, _, addr string) (net.Conn, error) {
			if at != "" {
				addr = at
			}
			return new(net.Dialer).DialContext(ctx, network, addr)
		}}}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: c.Certificate[0]})),
		string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})), client
}

// said is what a connection to addr that sends text is answered before it is closed.
func said(t *testing.T, addr, text string) string {
	t.Helper()
	c, err := net.Dial("tcp", addr)
	testkit.Must(t, err)
	defer c.Close()
	testkit.Must(t, c.SetDeadline(time.Now().Add(failsafe)))
	_, err = io.WriteString(c, text)
	testkit.Must(t, err)
	b, err := io.ReadAll(c)
	testkit.Must(t, err)
	return string(b)
}

func TestAdminCertificate(t *testing.T) {
	t.Run("a new certificate takes the place of the old, and a bad pair leaves the last good one, told of once",
		func(t *testing.T) {
			var logged guardedBuffer
			log.SetOutput(&logged)
			t.Cleanup(func() { log.SetOutput(os.Stderr) })
			firstCert, firstKey, first := pair(t, "tcp", "")
			secondCert, secondKey, second := pair(t, "tcp", "")
			m := volume(t, map[string]string{"cert": firstCert, "key": firstKey, "token": firstToken})
			lines, stderr := untokened(t, 2, false, replayedAt("--count", "2", "--admin-token-file", m.at("token"),
				"--admin-cert", m.at("cert"), "--admin-key", m.at("key"))...)
			nodes := []string{adminOf(t, lines[1]), adminOf(t, lines[3])}
			shows := func(when string, client, other *http.Client) {
				t.Helper()
				for _, node := range nodes {
					if got := answered(t, client, "https://"+node, firstToken); got != 200 {
						t.Errorf("%s: the status over TLS is %d, want 200", when, got)
					}
					if resp, err := other.Get("https://" + node); err == nil {
						resp.Body.Close()
						t.Errorf("%s: a client that trusts the certificate not in use is answered", when)
					}
				}
			}
			shows("at the start", first, second)
			plain := "GET /admin/v1/status HTTP/1.1\r\nHost: x\r\nAuthorization: Bearer " + firstToken + "\r\n\r\n"
			if got := said(t, nodes[0], plain); !strings.HasPrefix(got, "HTTP/1.0 400 ") || strings.Contains(got, "runValidity") {
				t.Errorf("a client that speaks plain HTTP is answered %q, want a refusal", got)
			}
			old := &tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS10, MaxVersion: tls.VersionTLS11}
			if c, err := tls.Dial("tcp", nodes[0], old); err == nil {
				c.Close()
				t.Error("a client that speaks no TLS past 1.1 is taken")
			}
			m.put(t, map[string]string{"cert": secondCert, "key": secondKey, "token": firstToken})
			shows("once replaced", second, first)
			if strings.Contains(stderr.String(), "stays in use") {
				t.Errorf("stderr tells %q of files that are good", stderr)
			}

			started := stderr.String()
			m.put(t, map[string]string{"cert": firstCert, "key": secondKey, "token": firstToken})
			shows("while half written", second, first)
			const told = "tyto serve: --admin-cert and --admin-key hold no certificate and its key, in PEM; the last good one " +
				"stays in use\n"
			if got := strings.TrimPrefix(stderr.String(), started); got != told {
				t.Errorf("stderr tells %q of a pair that does not match, want %q", got, told)
			}
			said(t, nodes[0], "no handshake at all")
			if got := logged.String(); got != "" {
				t.Errorf("the handshakes that failed are logged: %q", got)
			}
		})
	t.Run("a socket speaks TLS too", func(t *testing.T) {
		sock := filepath.Join(t.TempDir(), "a")
		cert, key, client := pair(t, "unix", sock)
		m := volume(t, map[string]string{"cert": cert, "key": key, "token": firstToken})
		lines, _ := untokened(t, 1, false, "--addr", testkit.Loopback(), "--ipmi-addr", testkit.Loopback(), "--admin-addr",
			"unix:"+sock, "--admin-token-file", m.at("token"), "--admin-cert", m.at("cert"), "--admin-key", m.at("key"),
			"--inventory", m.at("records"))
		if lines[1] != "admin unix:"+sock {
			t.Errorf("serve printed %q, want the address as --admin-addr took it", lines[1])
		}
		b, err := os.ReadFile(m.at("records"))
		testkit.Must(t, err)
		var got []record
		if err := json.Unmarshal(b, &got); err != nil || len(got) != 1 || got[0].API != "unix:"+sock || !got[0].APITLS {
			t.Errorf("the inventory is %s (%v), want the operator API at unix:%s, over TLS", b, err, sock)
		}
		if got := answered(t, client, "https://"+listenerName, firstToken); got != 200 {
			t.Errorf("the status over TLS is %d, want 200", got)
		}
	})
	t.Run("a key or a token that is open to others is refused, and a certificate is not", func(t *testing.T) {
		cert, key, _ := pair(t, "tcp", "")
		for _, c := range []struct {
			file, flag string
			mode       os.FileMode
		}{{"key", "", 0o600}, {"cert", "", 0o644}, {"key", "--admin-key", 0o640}, {"key", "--admin-key", 0o604},
			{"token", "--admin-token-file", 0o640}} {
			m := volume(t, map[string]string{"cert": cert, "key": key, "token": firstToken})
			testkit.Must(t, os.Chmod(m.at(c.file), c.mode))
			set := map[string]string{"replay": t.TempDir(), "accounts": accountsFile(t, replayAccount),
				"admin-token-file": m.at("token"), "admin-cert": m.at("cert"), "admin-key": m.at("key")}
			_, _, _, _, err := settings(Env{Stderr: io.Discard}, set)
			switch want := c.flag + " names " + m.at(c.file) + ", which is open to its group or others: " +
				"chmod 600, or give --insecure-files"; {
			case c.flag == "":
				testkit.Must(t, err)
			case exit.Code(err) != 2 || err.Error() != want:
				t.Errorf("a %s at %o: exit %d, %v; want 2 and %q", c.file, c.mode, exit.Code(err), err, want)
			}
			set["insecure-files"] = "true"
			if _, _, _, _, err := settings(Env{Stderr: io.Discard}, set); err != nil {
				t.Errorf("a %s at %o with --insecure-files: %v", c.file, c.mode, err)
			}
		}
	})
}

func TestAdminFileRefusals(t *testing.T) {
	const fifteen = "MARKED-fifteen-"
	cert, key, _ := pair(t, "tcp", "")
	_, other, _ := pair(t, "tcp", "")
	m := volume(t, map[string]string{"token": firstToken, "lines": firstToken + "\n" + secondToken, "short": fifteen + " \n",
		"long": strings.Repeat("M", 64<<10+1), "cert": cert, "key": key, "other": other})
	for name, c := range map[string]struct {
		env  string
		args []string
		want string
	}{
		"a token file that is not there": {"", []string{"--admin-token-file", m.at("none")},
			"--admin-token-file names no regular file of at most 64 KiB that can be read"},
		"a token file that is a directory": {"", []string{"--admin-token-file", m.dir},
			"--admin-token-file names no regular file of at most 64 KiB that can be read"},
		"a token file that names nothing": {"", []string{"--admin-token-file", ""},
			"--admin-token-file names no regular file of at most 64 KiB that can be read"},
		"a token file that is too large": {"", []string{"--admin-token-file", m.at("long")},
			"--admin-token-file names no regular file of at most 64 KiB that can be read"},
		"a token file whose token is short but for its end": {"", []string{"--admin-token-file", m.at("short")},
			"--admin-token-file holds no token of at least 16 bytes on one line"},
		"a token file of two lines": {"", []string{"--admin-token-file", m.at("lines")},
			"--admin-token-file holds no token of at least 16 bytes on one line"},
		"a token file beside the environment's token": {secondToken, []string{"--admin-token-file", m.at("token")},
			"--admin-token-file and TYTO_ADMIN_TOKEN each give the operator API's token: give one of the two"},
		"an environment's token that is short but for its end": {fifteen + " \n", nil,
			"set TYTO_ADMIN_TOKEN to the operator API's token, of at least 16 bytes on one line, or name its file with " +
				"--admin-token-file"},
		"an environment's token of two lines": {firstToken + "\n" + secondToken, nil,
			"set TYTO_ADMIN_TOKEN to the operator API's token, of at least 16 bytes on one line, or name its file with " +
				"--admin-token-file"},
		"a certificate without its key": {secondToken, []string{"--admin-cert", m.at("cert")},
			"--admin-cert and --admin-key are a certificate and its key: give both or neither"},
		"a key without its certificate": {secondToken, []string{"--admin-key", m.at("key")},
			"--admin-cert and --admin-key are a certificate and its key: give both or neither"},
		"a certificate that is not there": {secondToken, []string{"--admin-cert", m.at("none"), "--admin-key", m.at("key")},
			"--admin-cert names no regular file of at most 64 KiB that can be read"},
		"a key that is not there": {secondToken, []string{"--admin-cert", m.at("cert"), "--admin-key", ""},
			"--admin-key names no regular file of at most 64 KiB that can be read"},
		"another certificate's key": {secondToken, []string{"--admin-cert", m.at("cert"), "--admin-key", m.at("other")},
			"--admin-cert and --admin-key hold no certificate and its key, in PEM"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("TYTO_ADMIN_TOKEN", c.env)
			if c.env == "" {
				testkit.Must(t, os.Unsetenv("TYTO_ADMIN_TOKEN"))
			}
			code, stdout, stderr := ranServe(t, rootDump(t), append([]string{"--replay", "x"}, replayedAt(c.args...)...)...)
			if want := "tyto serve: " + c.want + "\n"; code != 2 || stdout != "" || stderr != want {
				t.Errorf("exit %d, stdout %q, stderr %q; want 2 and %q", code, stdout, stderr, want)
			}
		})
	}
}
