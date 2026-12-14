// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/sineferro/tyto/testing/stubbmc"
	"github.com/sineferro/tyto/testing/testkit"
)

// loopbackCA is a CA, valid around the wall clock the command reads, and the leaf it signs for host, a loopback address
// of its own for a stub to listen on.
func loopbackCA(t *testing.T) (caPEM []byte, leaf tls.Certificate, host string) {
	t.Helper()
	host, _, err := net.SplitHostPort(testkit.Loopback())
	testkit.Must(t, err)
	a := newAuthorityAt(t, time.Now(), &x509.Certificate{IPAddresses: []net.IP{net.ParseIP(host)}})
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: a.ca.Raw}), a.leaf, host
}

func caFile(t *testing.T, data []byte) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "ca.pem")
	testkit.Must(t, os.WriteFile(p, data, 0o600))
	return p
}

func TestCommandCA(t *testing.T) {
	// withCA runs tyto record, with no --insecure-upstream, in front of a stub that shows leaf, trusting ca.
	withCA := func(t *testing.T, leaf tls.Certificate, host, ca string) (*invocation, string, *bmc) {
		t.Helper()
		sc := script()
		sc.TLS, sc.Host = &stubbmc.TLS{Cert: &leaf}, host
		b := serveStub(t, sc, newDriven())
		inv, at := serveCommand(t, "--upstream", "https://"+b.Addr(), "--label", label, "--out", outPath(t), "--intent",
			"write", "--ca", ca)
		return inv, at, b
	}
	t.Run("--ca names the CA that verifies the upstream: its certificate is taken, and traffic flows", func(t *testing.T) {
		caPEM, leaf, host := loopbackCA(t)
		inv, at, b := withCA(t, leaf, host, caFile(t, caPEM))
		if got := sendTo(t, at, get("/redfish/v1/", at)); !bytes.HasPrefix(got, []byte("HTTP/1.1 200 ")) {
			t.Errorf("the GET: %q", firstLine(string(got)))
		}
		if n := len(b.Log()); n != 1 {
			t.Errorf("%d requests at the stub, want 1", n)
		}
		inv.stopped(t, 0)
	})
	t.Run("--ca with --insecure-upstream exits 2 with nothing written or sent", func(t *testing.T) {
		caPEM, _, _ := loopbackCA(t)
		refusedCommand(t, serveStub(t, script(), newDriven()), outPath(t), "--ca", caFile(t, caPEM))
	})
	t.Run("--ca naming no file, or one with no certificate, exits 2 with nothing written or sent", func(t *testing.T) {
		for _, file := range []string{filepath.Join(t.TempDir(), "absent.pem"), caFile(t, []byte("not a certificate\n"))} {
			b, out := serveStub(t, script(), newDriven()), outPath(t)
			refusedRun(t, b, out, "--upstream", "https://"+b.Addr(), "--label", label, "--out", out, "--intent", "write",
				"--listen", testkit.Loopback(), "--ca", file)
		}
	})
}

// TestCommandFileFlags holds that a --ca naming a symlink to a file of certificates is read.
func TestCommandFileFlags(t *testing.T) {
	t.Run("--ca naming a symlink to a file of certificates is read", func(t *testing.T) {
		caPEM, leaf, host := loopbackCA(t)
		dir := t.TempDir()
		testkit.Must(t, os.WriteFile(filepath.Join(dir, "ca.pem"), caPEM, 0o600))
		testkit.Must(t, os.Symlink("ca.pem", filepath.Join(dir, "link.pem")))
		sc := script()
		sc.TLS, sc.Host = &stubbmc.TLS{Cert: &leaf}, host
		b := serveStub(t, sc, newDriven())
		out := outPath(t)
		inv, at := serveCommand(t, "--upstream", "https://"+b.Addr(), "--label", label, "--out", out, "--intent",
			"write", "--ca", filepath.Join(dir, "link.pem"))
		if got := sendTo(t, at, get("/redfish/v1/", at)); !bytes.HasPrefix(got, []byte("HTTP/1.1 200 ")) {
			t.Errorf("the GET: %q", firstLine(string(got)))
		}
		inv.stopped(t, 0)
	})
}
