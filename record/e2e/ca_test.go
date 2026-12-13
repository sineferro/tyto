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

// loopbackCA is a CA, valid around the wall clock the command reads, and the leaf it signs for 127.0.0.1.
func loopbackCA(t *testing.T) (caPEM []byte, leaf tls.Certificate) {
	t.Helper()
	a := newAuthorityAt(t, time.Now(), &x509.Certificate{IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)}})
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: a.ca.Raw}), a.leaf
}

func caFile(t *testing.T, data []byte) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "ca.pem")
	testkit.Must(t, os.WriteFile(p, data, 0o600))
	return p
}

func TestCommandCA(t *testing.T) {
	// withCA runs tyto record, with no --insecure-upstream, in front of a stub that shows leaf, trusting ca.
	withCA := func(t *testing.T, leaf tls.Certificate, ca string) (*invocation, string, *bmc) {
		t.Helper()
		sc := script()
		sc.TLS = &stubbmc.TLS{Cert: &leaf}
		b := serveStub(t, sc, newDriven())
		inv, at := serveCommand(t, "--upstream", "https://"+b.Addr(), "--label", label, "--out", outPath(t), "--intent",
			"write", "--ca", ca)
		return inv, at, b
	}
	t.Run("--ca names the CA that verifies the upstream: its certificate is taken, and traffic flows", func(t *testing.T) {
		caPEM, leaf := loopbackCA(t)
		inv, at, b := withCA(t, leaf, caFile(t, caPEM))
		if got := sendTo(t, at, get("/redfish/v1/", at)); !bytes.HasPrefix(got, []byte("HTTP/1.1 200 ")) {
			t.Errorf("the GET: %q", firstLine(string(got)))
		}
		if n := len(b.Log()); n != 1 {
			t.Errorf("%d requests at the stub, want 1", n)
		}
		inv.stopped(t, 0)
	})
	t.Run("--ca with --insecure-upstream exits 2 with nothing written or sent", func(t *testing.T) {
		caPEM, _ := loopbackCA(t)
		refusedCommand(t, serveStub(t, script(), newDriven()), outPath(t), "--ca", caFile(t, caPEM))
	})
	t.Run("--ca naming no file, or one with no certificate, exits 2 with nothing written or sent", func(t *testing.T) {
		for _, file := range []string{filepath.Join(t.TempDir(), "absent.pem"), caFile(t, []byte("not a certificate\n"))} {
			b, out := serveStub(t, script(), newDriven()), outPath(t)
			refusedRun(t, b, out, "--upstream", "https://"+b.Addr(), "--label", label, "--out", out, "--intent", "write",
				"--listen", "127.0.0.1:0", "--ca", file)
		}
	})
}

// TestCommandFileFlags holds that a --ca naming a symlink to a file of certificates is read.
func TestCommandFileFlags(t *testing.T) {
	t.Run("--ca naming a symlink to a file of certificates is read", func(t *testing.T) {
		caPEM, leaf := loopbackCA(t)
		dir := t.TempDir()
		testkit.Must(t, os.WriteFile(filepath.Join(dir, "ca.pem"), caPEM, 0o600))
		testkit.Must(t, os.Symlink("ca.pem", filepath.Join(dir, "link.pem")))
		sc := script()
		sc.TLS = &stubbmc.TLS{Cert: &leaf}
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
