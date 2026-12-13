// SPDX-License-Identifier: BSD-3-Clause

package sanitize

import (
	"crypto/ed25519"
	"crypto/x509"
	"crypto/x509/pkix"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/internal/marker"
)

// A certificate is the sanitizer's own where its names and addresses are ones it draws or keeps, and not where one
// is any other.
func TestPseudonymous(t *testing.T) {
	priv := ed25519.NewKeyFromSeed(make([]byte, ed25519.SeedSize))
	for name, row := range map[string]struct {
		cn, ip string
		want   bool
	}{
		"drawn name, documentation address": {"host-0123abcd", "192.0.2.5", true},
		"drawn name, IPv6 documentation":    {"host-0123abcd", "2001:db8::5", true},
		"drawn name, loopback":              {"host-0123abcd", "127.0.0.1", true},
		"drawn name, other address":         {"host-0123abcd", "203.0.113.5", false},
		"drawn name, other IPv6":            {"host-0123abcd", "2001:db8:8000::5", false},
		"other name":                        {"bmc-rack12.example", "192.0.2.5", false},
	} {
		tpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: row.cn},
			NotBefore: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), NotAfter: time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC),
			IPAddresses: []net.IP{net.ParseIP(row.ip)}}
		der, err := x509.CreateCertificate(nil, tpl, tpl, priv.Public(), priv)
		if err != nil {
			t.Fatal(err)
		}
		c, err := x509.ParseCertificate(der)
		if err != nil {
			t.Fatal(err)
		}
		if got := pseudonymous(c); got != row.want {
			t.Errorf("%s: pseudonymous = %v, want %v", name, got, row.want)
		}
	}
}

// A line file's string is read as its field says: an entity tag, whether a header's value by its name or the TLS
// leaf's hash, is no shape; a field naming a resource, or a header's value a URL by its name, is read as a path.
func TestLineFields(t *testing.T) {
	const hex = "0123456789abcdef0123456789abcdef01234567"
	const url = "https://h.example/x/Rv7kQ2mZ9xT4bN8cW1yL5pH3dF6gJ0sA2eU7iO9q"
	sum := strings.Repeat("ab12", 16)
	dir := filepath.Join(t.TempDir(), "capture")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	c := capdir.Capture{Tool: marker.Fixtures.Name(), Start: at, End: at, Target: "https://bmc.example", Role: "bmc",
		Logout: "none", Pass2: "none", Stop: "complete", Note: sum}
	c.TLS.LeafSHA256 = sum
	w, err := capdir.Create(dir, marker.Fixtures, c)
	if err != nil {
		t.Fatal(err)
	}
	r := capdir.Request{Seq: 1, Phase: "crawl", Method: "GET", URL: "/redfish/v1", Status: 200, Reason: "OK",
		ReqHeaders:  [][2]string{{"If-Match", hex}, {"X-Note", hex}},
		RespHeaders: [][2]string{{"ETag", hex}, {"Location", url}, {"X-Path", url}}}
	if err := w.Add(r); err != nil {
		t.Fatal(err)
	}
	if err := w.Add(capdir.Request{Seq: 2, Phase: "crawl", Method: "GET", URL: url, From: url, Status: 200,
		Reason: "OK"}); err != nil {
		t.Fatal(err)
	}
	if err := w.AddLink(capdir.Link{From: url, Pointer: url, Raw: url, Key: url, Action: "external"}); err != nil {
		t.Fatal(err)
	}
	if err := w.AddProbe(capdir.Probe{ID: capdir.ProbeSelectID, Target: url, Outcome: capdir.OutcomeUnsent}); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(c); err != nil {
		t.Fatal(err)
	}
	res, err := scanTree(dir, limits{total: capdir.DefaultTotal, body: capdir.DefaultBody}, "output", nil, nil, nil,
		scanOptions{})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]int{}
	for _, f := range res.findings {
		got[f.File+" "+f.Pointer] = f.Offset
	}
	// The URL's segment is reported where it starts read as a path, and from its host's last label as text.
	want := map[string]int{"requests.jsonl /0/reqHeaders/1/1": 0, "requests.jsonl /0/respHeaders/1/1": 20,
		"requests.jsonl /0/respHeaders/2/1": 10, "capture.json /note": 0}
	for _, p := range []string{"requests.jsonl /1/url", "requests.jsonl /1/from", "links.jsonl /0/from",
		"links.jsonl /0/pointer", "links.jsonl /0/raw", "links.jsonl /0/key", "probes.jsonl /0/target"} {
		want[p] = 20
	}
	for _, p := range []string{"requests.jsonl /0/reqHeaders/0/1", "requests.jsonl /0/respHeaders/0/1",
		"capture.json /tls/leafSha256"} {
		if _, ok := got[p]; ok {
			t.Errorf("%s is reported", p)
		}
	}
	for p, off := range want {
		if g, ok := got[p]; !ok || g != off {
			t.Errorf("%s: reported %t at %d, want at %d", p, ok, g, off)
		}
	}
}
