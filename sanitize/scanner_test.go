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
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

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

// An embedded document is read in memory in proportion to its size, however many strings it holds.
func TestUnreadAllocation(t *testing.T) {
	doc := "[" + strings.Repeat(`"abc",`, 8000) + `"abc"]`
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	note := unread(doc, 0)
	runtime.ReadMemStats(&after)
	if got := after.TotalAlloc - before.TotalAlloc; note != "" || got > uint64(8*len(doc)) {
		t.Errorf("note %q, %d bytes allocated for a document of %d", note, got, len(doc))
	}
}

// Each byte of a folded string is at the rune it came from, whatever stands after it that is not UTF-8.
func TestFoldOffsets(t *testing.T) {
	for in, want := range map[string][]int{
		"qz\xff":            {0, 1, 2, 3},
		"a\xffb\xfe":        {0, 1, 2, 3, 4},
		"\u212a qz\xff x":   {0, 3, 4, 5, 6, 7, 8, 9},
		"qz\xff\u212ay":     {0, 1, 2, 3, 6, 7},
		"\u00e9\xff\ufffdz": {0, 1, 2, 3, 3, 3, 6, 7},
	} {
		out, off := fold(in)
		got := make([]int, len(out)+1)
		for k := range got {
			got[k] = view{out, off}.at(k)
		}
		if !slices.Equal(got, want) {
			t.Errorf("fold(%q): offsets %v, want %v", in, got, want)
		}
	}
}

// A denylist word beside a byte that is not UTF-8 is found where it stands and is masked in its context.
func TestDenylistBesideBadBytes(t *testing.T) {
	for line, row := range map[string]struct {
		word, context string
		offset        int
	}{
		"id qz\xff":   {"qz", "id <match>\xff", 3},
		"id foo \xff": {"foo", "id <match> \xff", 3},
	} {
		res, err := scanIPMI([]ipmiFile{{"mc-info.txt", line}}, []string{row.word}, nil, scanOptions{})
		if err != nil {
			t.Fatal(err)
		}
		var got []finding
		for _, f := range res.findings {
			if f.Matcher == "denylist" {
				got = append(got, f)
			}
		}
		if len(got) != 1 || got[0].Offset != row.offset || got[0].Context != row.context {
			t.Errorf("%q: %+v, want one finding at %d in %q", line, got, row.offset, row.context)
		}
	}
}

// What a fold holds from any rune on is the fold of the string from the offset given for it, to the end of both.
func FuzzFold(f *testing.F) {
	for _, s := range []string{"", "qz\xff", "id foo \xff", "a\xffb\xfe", "\u212a qz\xff x", "qz\xff\u212ay",
		"\u00e9\xff\ufffdz", "\xef\xbf", "\u017f\x80\u2126"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		out, off := fold(s)
		v := view{out, off}
		if v.at(len(out)) != len(s) {
			t.Fatalf("fold(%q): the end is at %d", s, v.at(len(out)))
		}
		for k := 0; k < len(out); k++ {
			if !utf8.RuneStart(out[k]) {
				continue
			}
			if rest, _ := fold(s[v.at(k):]); rest != out[k:] {
				t.Fatalf("fold(%q): byte %d is at %d, from which it folds to %q, want %q", s, k, v.at(k), rest, out[k:])
			}
		}
	})
}
