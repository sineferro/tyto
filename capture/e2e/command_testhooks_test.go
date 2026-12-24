// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package e2e_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/tyto/capture"
	"github.com/sineferro/tyto/internal/exit"
	"github.com/sineferro/tyto/testing/stubbmc"
)

func TestCommandEndOverPipes(t *testing.T) {
	t.Run("a failed final write still reports the failed logout", inBubble(func(t *testing.T) {
		withCredentials(t)
		b := serve(t, func(sc *stubbmc.Script) {
			sc.Sessions.Delete = stubbmc.DeleteFail
			sc.Rules = append(sc.Rules, delayed(jsonAnswer("GET", "/redfish/v1/odata", 1, "{}"), time.Second))
		})
		capture.OnDial(b.dial)
		t.Cleanup(func() { capture.OnDial(nil) })
		out := filepath.Join(t.TempDir(), "out")
		var stderr bytes.Buffer
		stdin := devNull(t)
		done := make(chan error, 1)
		go func() {
			done <- invoked(t.Context(), stdin, &stderr, cliArgs(t, "https://"+b.Addr(), "plat", "--out", out)...)
		}()
		held(t, b, done, time.Second)
		// A directory that is not empty where capture.json was: renaming the final one over it fails.
		if err := os.Rename(filepath.Join(out, "capture.json"), filepath.Join(t.TempDir(), "capture.json")); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(out, "capture.json", "x"), 0o700); err != nil {
			t.Fatal(err)
		}
		err := <-done
		if code := exit.Code(err); code != 10 {
			t.Fatalf("command exited %d, want %d (stderr %q)", code, 10, stderr.String())
		}
		if !strings.Contains(stderr.String(), "the output could not be written") {
			t.Errorf("stderr %q does not say that the output could not be written", stderr.String())
		}
		if !slices.ContainsFunc(logLines(t, stderr.String()), func(l map[string]any) bool {
			return l["msg"] == "logout failed" && !mentions(l, session1) && mentions(l, "the capture's request log names it")
		}) {
			t.Fatalf("stderr %q; want the logout's failure reported, and the session to be deleted by hand", stderr.String())
		}
	}))
}

func TestCommandTrust(t *testing.T) {
	wallValid := epoch.AddDate(50, 0, 0) // the command reads the wall clock
	caFile := func(t *testing.T, ca []byte) string {
		t.Helper()
		p := filepath.Join(t.TempDir(), "ca.pem")
		if err := os.WriteFile(p, ca, 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	t.Run("by default a leaf no trusted CA issued is refused, exit 3, in fixed words naming its digest, leaving nothing",
		func(t *testing.T) {
			withCredentials(t)
			cert, leaf := testCertificate(t)
			b := serve(t, withCertificate(cert))
			out := filepath.Join(t.TempDir(), "out")
			got := command(t, "--target", "https://"+b.Addr(), "--label", "plat", "--out", out, "--no-probes")
			sum := sha256.Sum256(leaf.Raw)
			end := ranEnd(t, got.stderr)
			if got.code != 3 || end["stop"] != "pin" || end["leafSha256"] != hex.EncodeToString(sum[:]) {
				t.Fatalf("command exited %d, ending %v; want 3, stop pin, naming the leaf %x", got.code, end, sum)
			}
			if !slices.ContainsFunc(logLines(t, got.stderr), func(l map[string]any) bool {
				return l["level"] == "error" && strings.HasPrefix(l["msg"].(string), "the leaf certificate is not trusted")
			}) {
				t.Errorf("stderr %q; want the refusal told at error level", got.stderr)
			}
			quiet(t, b)
			if log := b.Log(); len(log) != 0 {
				t.Errorf("the stub received %d requests over the unverified connection", len(log))
			}
			if strings.Contains(got.stderr, "bmc.example") || strings.Contains(got.stderr, "Tyto Test") {
				t.Error("stderr quotes the certificate's names")
			}
			if _, err := os.Lstat(out); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("the refused run left its output at --out: %v", err)
			}
		})
	t.Run("a run refused at its first connection says it kept nothing, sanitizing or raw", func(t *testing.T) {
		withCredentials(t)
		cert, _ := testCertificate(t)
		b := serve(t, withCertificate(cert))
		told := func(stderr string) bool {
			lines := logLines(t, stderr)
			return slices.ContainsFunc(lines, func(l map[string]any) bool {
				return l["level"] == "error" && l["msg"] == "nothing was kept: the certificate was refused at first contact"
			}) && !slices.ContainsFunc(lines, func(l map[string]any) bool {
				return strings.HasPrefix(l["msg"].(string), "not sanitized")
			})
		}
		r := gitRoost(t)
		sanitizing := asDefault(t, t.Context(), fileArgs(t, []string{"--target", "https://" + b.Addr(), "--label", "plat",
			"--roost", r, "--no-probes"}, true)...)
		if raws, err := os.ReadDir(filepath.Join(r, "captures", "raw")); sanitizing.code != 3 || !told(sanitizing.stderr) ||
			err != nil || len(raws) != 0 {
			t.Errorf("sanitizing: exit %d, raw captures %v (%v), stderr %q; want 3, none, and nothing kept told",
				sanitizing.code, raws, err, sanitizing.stderr)
		}
		raw := command(t, "--target", "https://"+b.Addr(), "--label", "plat", "--out", filepath.Join(t.TempDir(), "out"),
			"--no-probes")
		if raw.code != 3 || !told(raw.stderr) {
			t.Errorf("raw: exit %d, stderr %q; want 3, and nothing kept told", raw.code, raw.stderr)
		}
	})
	t.Run("by default a leaf a CA of the ca file issued for the target is taken, with no warning", func(t *testing.T) {
		withCredentials(t)
		cert, ca := loopbackCertificate(t, wallValid)
		b := serve(t, func(sc *stubbmc.Script) {
			withCertificate(cert)(sc)
			sc.Rules = append(sc.Rules, linkedRoot)
		})
		capture.OnDial(func(ctx context.Context, network, _ string) (net.Conn, error) {
			return b.dial(ctx, network, b.Addr())
		})
		t.Cleanup(func() { capture.OnDial(nil) })
		_, port, err := net.SplitHostPort(b.Addr())
		if err != nil {
			t.Fatal(err)
		}
		pem := caFile(t, ca)
		got := command(t, fileArgs(t, []string{"--target", "https://" + net.JoinHostPort("127.0.0.1", port), "--label", "plat",
			"--out", filepath.Join(t.TempDir(), "out"), "--no-probes", "--ca", pem}, true)...)
		if lv := levels(t, got.stderr); got.code != 0 || slices.Contains(lv, "warn") || slices.Contains(lv, "error") {
			t.Fatalf("command exited %d, logging at %v (stderr %q); want 0 and info alone", got.code, lv, got.stderr)
		}
	})
	t.Run("a ca file with --insecure is refused before anything is sent", func(t *testing.T) {
		withCredentials(t)
		_, ca := loopbackCertificate(t, wallValid)
		b := serve(t, nil)
		pem := caFile(t, ca)
		out := filepath.Join(t.TempDir(), "out")
		got := command(t, cliArgs(t, "https://"+b.Addr(), "plat", "--out", out, "--ca", pem)...)
		if want := "tyto capture: ca and --insecure are not taken together\n"; got.code != 2 || got.stderr != want {
			t.Fatalf("command exited %d, stderr %q; want 2 and %q", got.code, got.stderr, want)
		}
		if _, err := os.Lstat(out); err == nil || len(b.Log()) != 0 {
			t.Error("the refused run made its output or reached the target")
		}
	})
	t.Run("a ca file that is missing or holds no certificate, and an --insecure that is no boolean, are refused",
		func(t *testing.T) {
			withCredentials(t)
			b := serve(t, nil)
			const noCA, notBool = "tyto capture: ca names no file of certificates\n", "tyto capture: --insecure is a boolean\n"
			for _, c := range []struct {
				extra []string
				want  string
			}{
				{[]string{"--ca", filepath.Join(t.TempDir(), "absent.pem")}, noCA},
				{[]string{"--ca", caFile(t, []byte("not a certificate\n"))}, noCA},
				{[]string{"--insecure=maybe"}, notBool},
			} {
				out := filepath.Join(t.TempDir(), "out")
				got := command(t, append([]string{"--target", "https://" + b.Addr(), "--label", "plat", "--out", out},
					c.extra...)...)
				if got.code != 2 || got.stderr != c.want {
					t.Errorf("%q: exit %d, stderr %q; want 2 and %q", c.extra, got.code, got.stderr, c.want)
				}
				if _, err := os.Lstat(out); err == nil {
					t.Errorf("%q made the output", c.extra)
				}
			}
			if len(b.Log()) != 0 {
				t.Error("a refused run reached the target")
			}
		})
	t.Run("a resume whose first run met no leaf to pin takes --insecure and the ca file afresh", func(t *testing.T) {
		withCredentials(t)
		cert, ca := loopbackCertificate(t, wallValid)
		b := serve(t, withCertificate(cert))
		_, port, err := net.SplitHostPort(b.Addr())
		if err != nil {
			t.Fatal(err)
		}
		target := "https://" + net.JoinHostPort("127.0.0.1", port)
		capture.OnDial(func(context.Context, string, string) (net.Conn, error) { return nil, errors.New("no route") })
		t.Cleanup(func() { capture.OnDial(nil) })
		out := filepath.Join(t.TempDir(), "out")
		if first := command(t, fileArgs(t, []string{"--target", target, "--label", "plat", "--out", out, "--no-probes"},
			true)...); first.code != 3 {
			t.Fatalf("the unreachable first run exited %d, want 3 (stderr %q)", first.code, first.stderr)
		}
		capture.OnDial(func(ctx context.Context, network, _ string) (net.Conn, error) {
			return b.dial(ctx, network, b.Addr())
		})
		for _, c := range []struct {
			extra []string
			code  int
		}{{nil, 3}, {[]string{"--insecure"}, 0}, {[]string{"--ca", caFile(t, ca)}, 0}} {
			got := command(t, append([]string{"--resume", copyCapture(t, out), "--target", target}, c.extra...)...)
			if got.code != c.code {
				t.Errorf("resumed with %q: exit %d, want %d (stderr %q)", c.extra, got.code, c.code, got.stderr)
			}
		}
	})
	t.Run("a pin with --insecure holds, and one info line says --insecure changes nothing", func(t *testing.T) {
		withCredentials(t)
		cert, leaf := testCertificate(t)
		sum := sha256.Sum256(leaf.Raw)
		moot := func(stderr string) bool {
			return slices.ContainsFunc(logLines(t, stderr), func(l map[string]any) bool {
				return l["level"] == "info" && l["msg"] == "the leaf is pinned: --insecure changes nothing"
			})
		}
		for _, c := range []struct {
			extra []string
			moot  bool
		}{
			{[]string{"--tls-fingerprint", hex.EncodeToString(sum[:]), "--insecure"}, true},
			{[]string{"--tls-fingerprint", hex.EncodeToString(sum[:])}, false},
			{[]string{"--insecure"}, false},
		} {
			b := serve(t, withCertificate(cert))
			args := append([]string{"--target", "https://" + b.Addr(), "--label", "plat", "--out",
				filepath.Join(t.TempDir(), "out"), "--no-probes"}, c.extra...)
			if got := command(t, fileArgs(t, args, true)...); got.code != 0 || moot(got.stderr) != c.moot {
				t.Errorf("%q: exit %d, stderr %q; want 0, and the info line %v", c.extra, got.code, got.stderr, c.moot)
			}
		}
	})
	t.Run("a ca file is refused on a resume of a capture that holds its leaf, before anything is sent", func(t *testing.T) {
		withCredentials(t)
		_, ca := loopbackCertificate(t, wallValid)
		b := serve(t, nil)
		out := filepath.Join(t.TempDir(), "out")
		if first := command(t, cliArgs(t, "https://"+b.Addr(), "plat", "--out", out, "--no-probes", "--max-requests",
			"3")...); first.code != 10 {
			t.Fatalf("the first run exited %d, want 10 at its request cap (stderr %q)", first.code, first.stderr)
		}
		n := len(b.Log())
		got := command(t, "--resume", out, "--target", "https://"+b.Addr(), "--max-requests", "100", "--ca", caFile(t, ca))
		if want := "tyto capture: ca cannot be given with --resume of a capture that holds its leaf: the leaf stays " +
			"pinned\n"; got.code != 2 || got.stderr != want {
			t.Errorf("exit %d, stderr %q; want 2 and %q", got.code, got.stderr, want)
		}
		if len(b.Log()) != n {
			t.Error("the refused resume reached the target")
		}
		if again := command(t, "--resume", out, "--target", "https://"+b.Addr(), "--max-requests", "100"); again.code != 0 {
			t.Errorf("the same resume without ca exited %d, want 0 (stderr %q)", again.code, again.stderr)
		}
	})
}
