// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"maps"
	"math/big"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/internal/dirlock"
	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/testing/fixtures"
)

// formatFiles are the files a capture directory holds besides its bodies.
var formatFiles = []string{"UNSANITIZED", "capture.json", "requests.jsonl", "links.jsonl", "probes.jsonl", "volatile.json"}

func headerNames(hs [][2]string) []string {
	var out []string
	for _, h := range hs {
		out = append(out, h[0])
	}
	return out
}

func header(hs [][2]string, name string) []string {
	var out []string
	for _, h := range hs {
		if h[0] == name {
			out = append(out, h[1])
		}
	}
	return out
}

// strs splits a JSON text into its string tokens, raw, and what is left with each string emptied.
func strs(data []byte) (raw []string, skeleton string) {
	var b strings.Builder
	for i := 0; i < len(data); i++ {
		if data[i] != '"' {
			b.WriteByte(data[i])
			continue
		}
		j := i + 1
		for ; j < len(data) && data[j] != '"'; j++ {
			if data[j] == '\\' {
				j++
			}
		}
		raw = append(raw, string(data[i:j+1]))
		b.WriteString(`""`)
		i = j
	}
	return raw, b.String()
}

// serialOf is the system serial's pseudonym, from the system's body at its line in an output that kept every line.
func serialOf(t *testing.T, din, dout *capdir.Dir) string {
	t.Helper()
	sameLines(t, din, dout)
	p := stringAt(t, bodyAt(t, dout, lineOf(t, din, systemURL)), "/SerialNumber")
	if p == plantedSerial || !sameShape(plantedSerial, p) {
		t.Fatalf("the system serial became %q", p)
	}
	return p
}

func TestCaptureFiles(t *testing.T) {
	t.Run("T-SAN-022", func(t *testing.T) {
		in, _ := slimBuild(t)
		t.Run("the output holds the format's files alone, private, its report beside it", func(t *testing.T) {
			out, _ := sanitized(t, in, testKey)
			d := openCapture(t, out)
			allowed := slices.Clone(formatFiles)
			for _, r := range d.Requests {
				if r.Body != nil {
					allowed = append(allowed, r.Body.File)
				}
			}
			for name := range files(t, out) {
				if !slices.Contains(allowed, name) {
					t.Errorf("the output holds %s, which is not part of the capture", name)
				}
			}
			if reportOf(t, out).Ignored != 0 {
				t.Error("entries outside the format were counted in a clean input")
			}
			if info, err := os.Stat(out); err != nil || info.Mode().Perm() != 0o700 {
				t.Errorf("the output directory is not 0700: %v", err)
			}
			for name := range files(t, out) {
				if info, err := os.Stat(filepath.Join(out, name)); err != nil || info.Mode().Perm() != 0o600 {
					t.Errorf("%s is not 0600", name)
				}
			}
		})
		t.Run("entries outside the format never reach the output, and are counted unnamed", func(t *testing.T) {
			stray := copyTree(t, in)
			for _, name := range []string{".capture.json.tmp", "notes.txt", "bodies/999999.json"} {
				writtenFile(t, filepath.Join(stray, name), []byte(`{"stray": "notes"}`))
			}
			out, _ := sanitized(t, stray, testKey)
			for n := range files(t, out) {
				if strings.Contains(n, "notes") || strings.Contains(n, ".tmp") || strings.Contains(n, "999999") {
					t.Errorf("the output holds the stray %s", n)
				}
			}
			report, err := os.ReadFile(defaultReport(out))
			if err != nil {
				t.Fatal(err)
			}
			if got := reportOf(t, out).Ignored; got != 3 {
				t.Errorf("the report counts %d entries outside the format, want 3", got)
			}
			for _, name := range []string{"notes.txt", "capture.json.tmp", "999999"} {
				if bytes.Contains(report, []byte(name)) {
					t.Errorf("the report names the stray %s", name)
				}
			}
		})
		t.Run("a given --report is written there, and refused inside the output", func(t *testing.T) {
			out := filepath.Join(t.TempDir(), "sanitized")
			report := filepath.Join(t.TempDir(), "elsewhere.json")
			r := runSanitize(t, "--in", in, "--out", out, "--key", keyFile(t, testKey), "--report", report)
			if r.code != 0 && r.code != 1 {
				t.Fatalf("exited %d (stderr %q)", r.code, r.stderr)
			}
			if _, err := os.Lstat(defaultReport(out)); err == nil {
				t.Error("a report was written at the default path too")
			}
			inside := filepath.Join(t.TempDir(), "sanitized")
			refused(t, "--report inside the output", "--in", in, "--out", inside, "--key", keyFile(t, testKey),
				"--report", filepath.Join(inside, "report.json"))
		})
		t.Run("a missing or unusable --in or --out is refused", func(t *testing.T) {
			key := keyFile(t, testKey)
			refused(t, "no --in", "--out", filepath.Join(t.TempDir(), "out"), "--key", key)
			refused(t, "an --in that is not a capture", "--in", t.TempDir(), "--out", filepath.Join(t.TempDir(), "out"),
				"--key", key)
			refused(t, "an --out that exists", "--in", in, "--out", t.TempDir(), "--key", key)
			repo := t.TempDir()
			gitInit(t, repo)
			refused(t, "an --out git does not ignore", "--in", in, "--out", filepath.Join(repo, "out"), "--key", key)
			refused(t, "an argument", "--in", in, "--out", filepath.Join(t.TempDir(), "out"), "--key", key, "extra")
			refused(t, "no flags at all")
			refused(t, "an unknown flag", "--in", in, "--out", filepath.Join(t.TempDir(), "out"), "--key", key, "--bogus")
			refused(t, "an unknown rule file", "--in", in, "--out", filepath.Join(t.TempDir(), "out"), "--key", key,
				"--rules", "nosuchvendor")
			refused(t, "a denylist that cannot be read", "--in", in, "--out", filepath.Join(t.TempDir(), "out"), "--key", key,
				"--denylist", filepath.Join(t.TempDir(), "none.txt"))
			inside := copyTree(t, in)
			refused(t, "an --out inside --in", "--in", inside, "--out", filepath.Join(inside, "out"), "--key", key)
			refused(t, "a --report inside --in", "--in", inside, "--out", filepath.Join(t.TempDir(), "out"), "--key", key,
				"--report", filepath.Join(inside, "report.json"))
			dir := t.TempDir()
			out := filepath.Join(dir, "out")
			if err := os.Symlink(out, filepath.Join(dir, "link")); err != nil {
				t.Fatal(err)
			}
			refused(t, "a --report through a symlink into the output", "--in", in, "--out", out, "--key", key,
				"--report", filepath.Join(dir, "link", "report.json"))
			refused(t, "a --report through .. into the output", "--in", in, "--out", out, "--key", key,
				"--report", out+"/x/../report.json")
			existing := writtenFile(t, filepath.Join(t.TempDir(), "report.json"), []byte("kept"))
			refused(t, "a --report onto an existing file", "--in", in, "--out", filepath.Join(t.TempDir(), "out"),
				"--key", key, "--report", existing)
		})
		t.Run("more than 508 distinct IPv4 addresses are refused", func(t *testing.T) {
			var addrs []string
			for n := range 509 {
				addrs = append(addrs, strconv.Quote(fmt.Sprintf("10.%d.%d.%d", n/254/254, n/254%254, n%254+1)))
			}
			p := planted()
			p.Edits = append(p.Edits, fixtures.Add{Path: "/redfish/v1/Chassis/1U", Member: "NameServers",
				JSON: "[" + strings.Join(addrs, ", ") + "]"})
			crowded, _ := build(t, p)
			refused(t, "509 addresses", "--in", crowded, "--out", filepath.Join(t.TempDir(), "out"), "--key", keyFile(t, testKey))
		})
		t.Run("an input that is torn, differs from its records, or is locked by a live capture is refused", func(t *testing.T) {
			key := keyFile(t, testKey)
			changed := copyTree(t, in)
			body := filepath.Join(changed, openCapture(t, changed).Requests[0].Body.File)
			data, err := os.ReadFile(body)
			if err != nil {
				t.Fatal(err)
			}
			data[len(data)/2] ^= 0x01
			writtenFile(t, body, data)
			refused(t, "a body unlike its record", "--in", changed, "--out", filepath.Join(t.TempDir(), "out"), "--key", key)
			torn := copyTree(t, in)
			lines, err := os.ReadFile(filepath.Join(torn, "requests.jsonl"))
			if err != nil {
				t.Fatal(err)
			}
			writtenFile(t, filepath.Join(torn, "requests.jsonl"), lines[:len(lines)-40])
			refused(t, "a torn last line", "--in", torn, "--out", filepath.Join(t.TempDir(), "out"), "--key", key)
			locked := copyTree(t, in)
			f, err := dirlock.Lock(clock.Real(), locked, true)
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			refused(t, "a capture a live run holds", "--in", locked, "--out", filepath.Join(t.TempDir(), "out"), "--key", key)
			unmarked := copyTree(t, in)
			if err := os.Remove(filepath.Join(unmarked, "UNSANITIZED")); err != nil {
				t.Fatal(err)
			}
			refused(t, "a capture with no marker", "--in", unmarked, "--out", filepath.Join(t.TempDir(), "out"), "--key", key)
			linked := copyTree(t, in)
			line, err := os.ReadFile(filepath.Join(linked, "UNSANITIZED"))
			if err != nil {
				t.Fatal(err)
			}
			elsewhere := writtenFile(t, filepath.Join(t.TempDir(), "UNSANITIZED"), line)
			if err := os.Remove(filepath.Join(linked, "UNSANITIZED")); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(elsewhere, filepath.Join(linked, "UNSANITIZED")); err != nil {
				t.Fatal(err)
			}
			refused(t, "a marker that is a link", "--in", linked, "--out", filepath.Join(t.TempDir(), "out"), "--key", key)
			big := copyTree(t, in)
			writtenFile(t, filepath.Join(big, "UNSANITIZED"), append(line, bytes.Repeat([]byte(" "), 1<<20)...))
			refused(t, "an oversized marker", "--in", big, "--out", filepath.Join(t.TempDir(), "out"), "--key", key)
		})
		t.Run("a denylist over 1 MiB is refused", func(t *testing.T) {
			deny := writeTemp(t, "deny.txt", strings.Repeat("word\n", 1<<20/5+1))
			refused(t, "a large denylist", "--in", in, "--out", filepath.Join(t.TempDir(), "out"), "--key", keyFile(t, testKey),
				"--denylist", deny)
		})
		inputsBounded(t)
		growsPastLimit(t)
		longLinkLine(t)
	})

	t.Run("T-SAN-030", func(t *testing.T) {
		plant := planted()
		plant.Edits = append(plant.Edits, fixtures.Header{Path: "/redfish/v1/Systems/437XR1138R2",
			Name: "X-For-" + plantedSerial, Values: []string{"1"}})
		in, _ := buildLeak(t, plant)
		editLine(t, in, 2, func(line string) string {
			return replaceOnce(t, line, `["X-Auth-Token","<redacted:32>"]`,
				`["X-Auth-Token","<redacted:32>"],["X-Client","`+plantedSerial+`"]`)
		})
		din := openCapture(t, in)
		si, ri := lineOf(t, din, systemURL), lineOf(t, din, "/redfish/v1")
		ci := lineOf(t, din, systemURL+"/Certificates/contoso-root")
		hs := din.Requests[si].RespHeaders
		if !slices.Equal(header(hs, "Location"), []string{systemURL}) || len(header(hs, "Link")) != 2 ||
			!slices.Equal(header(hs, "ETag"), []string{`"` + plantedSerial + `-1"`}) ||
			!strings.Contains(strings.Join(header(din.Requests[ri].RespHeaders, "Server"), ""), plantedSerial) {
			t.Fatalf("the input's planted headers are not as planted: %q", hs)
		}
		out, _ := sanitized(t, in, testKey, "--keep-logs")
		dout := openCapture(t, out)
		p := serialOf(t, din, dout)
		name := strings.TrimPrefix(dout.Capture.Target, "https://")
		if !fqdnForm.MatchString(name) {
			t.Fatalf("the target became %q", name)
		}
		renamed := "/redfish/v1/Systems/" + p
		segs := segmentMap(t, din, dout)
		got := dout.Requests[si].RespHeaders
		for _, c := range []struct {
			name string
			got  []string
			want []string
		}{
			{"Location", header(got, "Location"), []string{renamed}},
			{"Link", header(got, "Link"),
				[]string{"</redfish/v1/$metadata>; rel=describedby", "<" + renamed + "/Bios>; rel=related"}},
			{"ETag", header(got, "ETag"), []string{`"` + p + `-1"`}},
			{"Server", header(dout.Requests[ri].RespHeaders, "Server"),
				[]string{"bmcweb/2.14 (build " + p + " on " + name + ")"}},
			{"Location", header(dout.Requests[ci].RespHeaders, "Location"),
				[]string{mapped(segs, systemURL+"/Certificates/contoso-root")}},
		} {
			if !slices.Equal(c.got, c.want) {
				t.Errorf("%s: %q, want %q", c.name, c.got, c.want)
			}
		}
		if v := header(dout.Requests[2].ReqHeaders, "X-Client"); !slices.Equal(v, []string{p}) {
			t.Errorf("a request header holding the serial became %q, want %q", v, p)
		}
		if len(header(got, "X-For-"+plantedSerial)) != 1 {
			t.Errorf("a header name holding the serial was changed: %q", headerNames(got))
		}
		for i, r := range din.Requests {
			o := dout.Requests[i]
			if !slices.Equal(headerNames(o.RespHeaders), headerNames(r.RespHeaders)) ||
				!slices.Equal(headerNames(o.ReqHeaders), headerNames(r.ReqHeaders)) {
				t.Errorf("line %d: header names %q and %q, want %q and %q", i+1, headerNames(o.ReqHeaders),
					headerNames(o.RespHeaders), headerNames(r.ReqHeaders), headerNames(r.RespHeaders))
			}
			for _, f := range []struct{ in, out string }{{r.URL, o.URL}, {r.From, o.From}} {
				if want := mapped(segs, f.in); f.out != want {
					t.Errorf("line %d: %q became %q, want %q", i+1, f.in, f.out, want)
				}
			}
		}
		fieldsOutsideBodies(t)
	})

	t.Run("T-SAN-031", func(t *testing.T) {
		in, _ := plantedBuild(t)
		din := openCapture(t, in)
		var inPointer, inRaw, inKey bool
		for _, l := range din.Links {
			inPointer = inPointer || strings.Contains(l.Pointer, plantedSerial)
			inRaw = inRaw || strings.Contains(l.Raw, plantedSerial)
			inKey = inKey || strings.Contains(l.Key, plantedSerial)
		}
		if !inPointer || !inRaw || !inKey {
			t.Fatalf("the planted serial is not in a link's pointer, raw form and key: %v %v %v", inPointer, inRaw, inKey)
		}
		if bad := unresolved(t, din); len(bad) > 0 {
			t.Fatalf("the input's links do not resolve: %v", bad)
		}
		out, _ := sanitized(t, in, testKey, "--keep-logs")
		dout := openCapture(t, out)
		serialOf(t, din, dout)
		segs := linkSegments(t, segmentMap(t, din, dout), din, dout)
		for i, l := range din.Links {
			o := dout.Links[i]
			if o.Action != l.Action || o.Rule != l.Rule {
				t.Errorf("link %d: %s %s, want %s %s", i+1, o.Action, o.Rule, l.Action, l.Rule)
			}
			pairs := []struct{ in, out string }{{l.Raw, o.Raw}, {l.Key, o.Key}, {l.From, o.From}}
			for _, f := range pairs {
				if want := mapped(segs, f.in); strings.HasPrefix(f.in, "/") && f.out != want {
					t.Errorf("link %d: %q became %q, want %q", i+1, f.in, f.out, want)
				}
			}
			// A pointer names members, whose names the output keeps.
			if o.Pointer != l.Pointer {
				t.Errorf("link %d: the pointer %q became %q", i+1, l.Pointer, o.Pointer)
			}
		}
		if bad := unresolved(t, dout); len(bad) > 0 {
			t.Errorf("links that no longer resolve: %v", bad)
		}
	})

	t.Run("T-SAN-032", func(t *testing.T) {
		in, _ := plantedBuild(t)
		din := openCapture(t, in)
		sensors := chassisURL + "/Sensors"
		if !slices.ContainsFunc(din.Probes, func(p capdir.Probe) bool { return p.Target == sensors }) {
			t.Fatalf("no probe targets %s", sensors)
		}
		out, _ := sanitized(t, in, testKey, "--keep-logs")
		dout := openCapture(t, out)
		sameLines(t, din, dout)
		c := stringAt(t, bodyAt(t, dout, lineOf(t, din, chassisURL)), "/Id")
		if c == chassisSerial || !sameShape(chassisSerial, c) {
			t.Fatalf("the chassis Id became %q", c)
		}
		if len(dout.Probes) != len(din.Probes) {
			t.Fatalf("%d probes, want %d", len(dout.Probes), len(din.Probes))
		}
		for i, p := range din.Probes {
			want := p
			want.Target = strings.ReplaceAll(p.Target, chassisSerial, c)
			if !reflect.DeepEqual(dout.Probes[i], want) {
				t.Errorf("probe %d: %+v, want %+v", i+1, dout.Probes[i], want)
			}
		}
		if dout.Capture.Probes != din.Capture.Probes {
			t.Errorf("probes %+v in capture.json, want %+v", dout.Capture.Probes, din.Capture.Probes)
		}
	})

	t.Run("T-SAN-033", func(t *testing.T) {
		in, _ := plantedBuild(t)
		din := openCapture(t, in)
		through := 0
		for _, r := range din.Volatile.Resources {
			for _, c := range r.Changes {
				if strings.Contains(c.Pointer, plantedSerial) {
					through++
				}
			}
		}
		if through == 0 {
			t.Fatal("no volatile.json pointer runs through the planted serial")
		}
		out, _ := sanitized(t, in, testKey, "--keep-logs")
		dout := openCapture(t, out)
		serialOf(t, din, dout)
		segs := segmentMap(t, din, dout)
		if len(dout.Volatile.Resources) != len(din.Volatile.Resources) || dout.Volatile.Complete != din.Volatile.Complete {
			t.Fatalf("volatile.json has %d resources, want %d", len(dout.Volatile.Resources), len(din.Volatile.Resources))
		}
		for i, r := range din.Volatile.Resources {
			want := r
			want.URL = mapped(segs, r.URL)
			want.Changes = slices.Clone(r.Changes)
			if !reflect.DeepEqual(dout.Volatile.Resources[i], want) {
				t.Errorf("resource %d: %+v, want %+v", i, dout.Volatile.Resources[i], want)
			}
		}
	})

	t.Run("T-SAN-034", func(t *testing.T) {
		in, _ := slimBuild(t)
		din := openCapture(t, in)
		c := din.Capture
		if c.Target != "https://bmc-planted.example" || c.Note != "crawl of plantedhost" || c.TLS.LeafSHA256 == "" {
			t.Fatalf("capture.json is not as planted: %+v", c)
		}
		out, _ := sanitized(t, in, testKey, "--keep-logs")
		dout := openCapture(t, out)
		got := dout.Capture
		if !fqdnForm.MatchString(strings.TrimPrefix(got.Target, "https://")) {
			t.Errorf("the target became %q", got.Target)
		}
		note, ok := strings.CutPrefix(got.Note, "crawl of ")
		if !ok || !hostForm.MatchString(note) {
			t.Errorf("the note became %q; want it swept in place", got.Note)
		}
		block, _ := pem.Decode([]byte(stringAt(t, bodyAt(t, dout, lineOf(t, din, certURL)), "/CertificateString")))
		if block == nil {
			t.Fatal("the regenerated certificate is not PEM")
		}
		leaf := sha256.Sum256(block.Bytes)
		if got.TLS.LeafSHA256 != hex.EncodeToString(leaf[:]) {
			t.Errorf("leafSha256 %q, want the regenerated certificate's", got.TLS.LeafSHA256)
		}
		if host := strings.TrimPrefix(got.Target, "https://"); got.TLS.Subject != "CN="+host || got.TLS.Issuer != "CN="+host {
			t.Errorf("subject %q, issuer %q; want CN=%s", got.TLS.Subject, got.TLS.Issuer, host)
		}
		got.Target, got.Note, got.TLS.LeafSHA256, got.TLS.Subject, got.TLS.Issuer = c.Target, c.Note, c.TLS.LeafSHA256,
			c.TLS.Subject, c.TLS.Issuer
		// The host state and caps name the planted system, so follow its renaming, as the case below holds.
		got.HostState.Start, got.HostState.End, got.Caps = c.HostState.Start, c.HostState.End, c.Caps
		if !reflect.DeepEqual(got, c) {
			t.Errorf("capture.json's other fields changed:\n%+v\nwant\n%+v", got, c)
		}
		t.Run("host state and caps naming a resource follow its renaming", func(t *testing.T) {
			named := copyTree(t, in)
			text, err := os.ReadFile(filepath.Join(named, "capture.json"))
			if err != nil {
				t.Fatal(err)
			}
			// Set whole, whatever the fixture wrote there.
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(text, &fields); err != nil {
				t.Fatal(err)
			}
			fields["hostState"] = json.RawMessage(`{"start":{"` + systemURL + `":"On"},"end":{"` + systemURL +
				`":"On"},"changed":false}`)
			fields["caps"] = json.RawMessage(`[{"collection":"` + systemURL +
				`/LogServices/Log1/Entries","pages":1,"entries":2}]`)
			edited, err := json.Marshal(fields)
			if err != nil {
				t.Fatal(err)
			}
			writtenFile(t, filepath.Join(named, "capture.json"), append(edited, '\n'))
			dn := openCapture(t, named)
			out, _ := sanitized(t, named, testKey, "--keep-logs")
			do := openCapture(t, out)
			renamed := "/redfish/v1/Systems/" + serialOf(t, dn, do)
			c := do.Capture
			if c.HostState.Start[renamed] != "On" || c.HostState.End[renamed] != "On" || len(c.HostState.Start) != 1 ||
				len(c.Caps) != 1 || c.Caps[0].Collection != renamed+"/LogServices/Log1/Entries" {
				t.Errorf("host state %+v and caps %+v; want the system under %s", c.HostState, c.Caps, renamed)
			}
		})
		t.Run("a leaf a body holds: its name's attributes collected, its count kept", func(t *testing.T) {
			leafPEM, _ := leafCertificate(t, "leafcn", false)
			p := planted()
			p.Leaf = leafPEM
			p.Edits = append(p.Edits, fixtures.Set{Path: "/redfish/v1/UpdateService/ClientCertificates/1",
				Pointer: "/CertificateString", JSON: strconv.Quote(leafPEM)})
			in, _ := build(t, p)
			c := openCapture(t, in).Capture
			out, _ := sanitized(t, in, testKey)
			d := openCapture(t, out)
			tls := d.Capture.TLS
			for _, dn := range []string{tls.Subject, tls.Issuer} {
				if strings.Count(dn, "=") != strings.Count(c.TLS.Subject, "=") ||
					regexp.MustCompile(`(?i)leaf(cn|host|only|ville)|issu`).MatchString(dn) {
					t.Errorf("the leaf's name %q became %q; want each attribute a pseudonym", c.TLS.Subject, dn)
				}
			}
			body := bodyAt(t, d, lineOf(t, d, "/redfish/v1/UpdateService/ClientCertificates/1"))
			if cert := regenerated(t, stringAt(t, body, "/CertificateString")); tls.Subject != cert.Subject.String() ||
				tls.Issuer != cert.Issuer.String() {
				t.Errorf("subject %q and issuer %q; want the regenerated certificate's %q", tls.Subject, tls.Issuer,
					cert.Subject.String())
			}
		})
		t.Run("a leaf no body holds: its hash keyed, its fingerprint swept, its subject collected", func(t *testing.T) {
			leafPEM, leafDER := leafCertificate(t, "leafhost.planted.example", true)
			digest := sha256.Sum256(leafDER)
			orig := hex.EncodeToString(digest[:])
			p := planted()
			p.Leaf = leafPEM
			p.Edits = append(p.Edits, fixtures.Add{Path: "/redfish/v1/Chassis/1U", Member: "LeafPrint",
				JSON: strconv.Quote(strings.ToUpper(colonPairs(orig)))})
			in, _ := build(t, p)
			c := openCapture(t, in).Capture
			if c.TLS.LeafSHA256 != orig || !strings.Contains(c.TLS.Subject, "Leafonly") {
				t.Fatalf("the input's TLS facts are %+v", c.TLS)
			}
			a, _ := sanitized(t, in, testKey)
			b, _ := sanitized(t, in, otherKey)
			ta, tb := openCapture(t, a).Capture.TLS, openCapture(t, b).Capture.TLS
			if !regexp.MustCompile(`^[0-9a-f]{64}$`).MatchString(ta.LeafSHA256) || ta.LeafSHA256 == orig ||
				ta.LeafSHA256 == tb.LeafSHA256 {
				t.Errorf("leafSha256 became %q under one key and %q under another", ta.LeafSHA256, tb.LeafSHA256)
			}
			for _, dn := range [][2]string{{c.TLS.Subject, ta.Subject}, {c.TLS.Issuer, ta.Issuer}} {
				if strings.Count(dn[1], "=") != strings.Count(dn[0], "=") ||
					regexp.MustCompile(`(?i)leaf(cn|host|only|ville)|issu`).MatchString(dn[1]) {
					t.Errorf("the leaf's name %q became %q; want each attribute a pseudonym", dn[0], dn[1])
				}
			}
			da := openCapture(t, a)
			if v := stringAt(t, bodyAt(t, da, fileLine(t, da, bodyHolding(t, a, "LeafPrint"))), "/LeafPrint"); v !=
				strings.ToUpper(colonPairs(ta.LeafSHA256)) {
				t.Errorf("the leaf's fingerprint in a body became %q; want the new hash in its form", v)
			}
			for name, data := range withReport(t, a) {
				lower := strings.ToLower(string(data))
				if strings.Contains(lower, orig) || strings.Contains(lower, strings.ToLower(colonPairs(orig))) {
					t.Errorf("%s holds the leaf's fingerprint", name)
				}
			}
		})
		t.Run("a target given as a URL with a port, or as an address, keeps its scheme and port", func(t *testing.T) {
			mini := miniMockup(t)
			for target, ok := range map[string]func(string) bool{
				"https://bmc-planted.example:8443": func(s string) bool {
					host, found := strings.CutPrefix(s, "https://")
					host, found2 := strings.CutSuffix(host, ":8443")
					return found && found2 && fqdnForm.MatchString(host)
				},
				"203.0.113.50": func(s string) bool {
					host, found := strings.CutPrefix(s, "https://")
					return found && inReserved(host)
				},
				"https://203.0.113.50:443": func(s string) bool {
					host, found := strings.CutPrefix(s, "https://")
					host, found2 := strings.CutSuffix(host, ":443")
					return found && found2 && inReserved(host)
				},
			} {
				in := filepath.Join(t.TempDir(), "capture")
				plant := &fixtures.Plant{Target: target}
				if _, err := fixtures.Build(mini, in, fixtures.CaptureDirPasses, 1, now, plant); err != nil {
					t.Fatal(err)
				}
				read := target
				if !strings.Contains(target, "://") {
					read = "https://" + target
				}
				if c := openCapture(t, in).Capture; c.Target != read {
					t.Fatalf("the input's target is %q, want %q", c.Target, read)
				}
				out, _ := sanitized(t, in, testKey)
				if got := openCapture(t, out).Capture.Target; !ok(got) {
					t.Errorf("the target %q became %q", target, got)
				}
			}
		})
		captureFacts(t)
	})

	t.Run("T-SAN-035", func(t *testing.T) {
		const fidelity = `{ "Reading":1152921504606846977 ,"MetricValueStale" :  true, "Serial":"S-PLANTED-0003"}`
		const untouched = `"caf\u00e9 \u0041"`
		p := planted()
		p.Edits = append(p.Edits,
			fixtures.Add{Path: "/redfish/v1/Chassis/1U", Member: "Escaped", JSON: `"\u0053-PLANTED-0001 tag"`},
			fixtures.Add{Path: "/redfish/v1/Chassis/1U", Member: "EscapedPath", JSON: `"\/redfish\/v1\/Systems\/S-PLANTED-0001"`},
			fixtures.Add{Path: "/redfish/v1/Chassis/1U", Member: "Untouched", JSON: untouched})
		in, _ := build(t, p)
		din := openCapture(t, in)
		ci := lineOf(t, din, chassisURL)
		for _, want := range []string{fidelity, untouched, `"\u0053-PLANTED-0001 tag"`} {
			if !bytes.Contains(bodyOf(t, din, ci), []byte(want)) {
				t.Fatalf("the chassis body does not hold %s byte for byte", want)
			}
		}
		out, _ := sanitized(t, in, testKey, "--keep-logs")
		dout := openCapture(t, out)
		sameLines(t, din, dout)
		head, _, _ := strings.Cut(fidelity, `"S-PLANTED-0003"`)
		got := bodyOf(t, dout, ci)
		i := bytes.Index(got, []byte(head))
		if i < 0 {
			t.Fatal("the fidelity object's bytes before the serial changed")
		}
		rest := string(got[i+len(head):])
		if len(rest) < len(`"S-PLANTED-0003"}`) {
			t.Fatal("the fidelity object was cut short")
		}
		q, ok := strings.CutSuffix(rest[:len(`"S-PLANTED-0003"}`)], "}")
		if !ok || !sameShape(`"S-PLANTED-0003"`, q) || q == `"S-PLANTED-0003"` {
			t.Errorf("the fidelity object's serial became %q; want only its bytes changed", q)
		}
		serial := serialOf(t, din, dout)
		chassis := bodyAt(t, dout, ci)
		if v := stringAt(t, chassis, "/Escaped"); v != serial+" tag" {
			t.Errorf("a serial spelt with an escape became %q, want %q", v, serial+" tag")
		}
		if v := stringAt(t, chassis, "/EscapedPath"); v != "/redfish/v1/Systems/"+serial {
			t.Errorf("a path with escaped slashes became %q", v)
		}
		if !bytes.Contains(got, []byte(untouched)) {
			t.Error("an untouched string with escapes was re-encoded")
		}
		changed, lengths := 0, 0
		for n, r := range din.Requests {
			o := dout.Requests[n]
			if r.Body == nil {
				continue
			}
			a, b := bodyOf(t, din, n), bodyOf(t, dout, n)
			if len(b) != o.Body.Len || sum(string(b)) != o.Body.SHA256 {
				t.Errorf("line %d: the body's record does not match its bytes", n+1)
			}
			if cl := header(o.RespHeaders, "Content-Length"); len(cl) > 0 {
				lengths++
				if cl[0] != strconv.Itoa(len(b)) {
					t.Errorf("line %d: Content-Length %s for %d bytes", n+1, cl[0], len(b))
				}
			}
			if !strings.HasSuffix(r.Body.File, ".json") {
				continue
			}
			ra, ska := strs(a)
			rb, skb := strs(b)
			if ska != skb || len(ra) != len(rb) {
				t.Errorf("line %d: bytes outside strings changed", n+1)
				continue
			}
			for k := range ra {
				var da, db string
				_ = json.Unmarshal([]byte(ra[k]), &da)
				_ = json.Unmarshal([]byte(rb[k]), &db)
				if da == db && ra[k] != rb[k] {
					t.Errorf("line %d: the string %s was re-encoded though its value did not change", n+1, ra[k])
				}
				if da != db {
					changed++
				}
			}
		}
		if changed == 0 || lengths < 100 {
			t.Errorf("%d strings changed and %d Content-Lengths seen; the fixture has many of each", changed, lengths)
		}
	})
}

// leafCertificate is a certificate whose name has four attributes, with the common name cn, issued by a CA
// with a name of its own when issued is set, else by itself.
func leafCertificate(t *testing.T, cn string, issued bool) (string, []byte) {
	t.Helper()
	priv := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{9}, ed25519.SeedSize))
	tpl := &x509.Certificate{
		SerialNumber: big.NewInt(99),
		Subject: pkix.Name{Organization: []string{"Leafonly Org"}, OrganizationalUnit: []string{"Leafonly Unit"},
			Locality: []string{"Leafville"}, CommonName: cn},
		NotBefore: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
		NotAfter:  time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC),
	}
	parent, signer := tpl, priv
	if issued {
		signer = ed25519.NewKeyFromSeed(bytes.Repeat([]byte{11}, ed25519.SeedSize))
		parent = &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{Organization: []string{"Issuerorg"},
			CommonName: "Leaf Issuing CA"}, NotBefore: tpl.NotBefore, NotAfter: tpl.NotAfter, IsCA: true,
			BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	}
	der, err := x509.CreateCertificate(nil, tpl, parent, priv.Public(), signer)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})), der
}

// crowdedPlant is the planted set with more distinct IPv4 addresses than the reserved networks hold.
func crowdedPlant() *fixtures.Plant {
	var addrs []string
	for n := range 509 {
		addrs = append(addrs, strconv.Quote(fmt.Sprintf("10.%d.%d.%d", n/254/254, n/254%254, n%254+1)))
	}
	p := planted()
	p.Edits = append(p.Edits, fixtures.Add{Path: "/redfish/v1/Chassis/1U", Member: "NameServers",
		JSON: "[" + strings.Join(addrs, ", ") + "]"})
	return p
}

// ipmiRules holds the IPMI reader's refusals, its fields and lines, and the scan over its output.
func ipmiRules(t *testing.T, ipmi, mapDir string) {
	key := keyFile(t, testKey)
	t.Run("a dump of some of the files is sanitized alone", func(t *testing.T) {
		partial := copyTree(t, ipmi)
		if err := os.Remove(filepath.Join(partial, "fru")); err != nil {
			t.Fatal(err)
		}
		out, _ := sanitized(t, partial, testKey)
		rest := slices.DeleteFunc(slices.Clone(ipmiNames), func(n string) bool { return n == "fru" })
		want := slices.Sorted(slices.Values(rest))
		if got := slices.Sorted(maps.Keys(files(t, out))); !slices.Equal(got, want) {
			t.Errorf("the output holds %q, want %q", got, want)
		}
	})

	t.Run("any of the six dumps that holds NUL, is linked, or passes 16 MiB is refused; a stray is left out", func(t *testing.T) {
		if _, r := sanitized(t, ipmi, testKey); r.code != 0 && r.code != 1 {
			t.Fatalf("the text dumps: exited %d", r.code)
		}
		line := "   1 | 01/01/2026 | 00:00:00 | System Event #0x01 | a long event | Asserted\n"
		big := []byte(strings.Repeat(line, 16<<20/len(line)+1))
		// Every spoil on the first dump, one each on the rest: the reader treats the six dumps alike.
		for i, name := range ipmiNames {
			sibling := ipmiNames[(i+1)%len(ipmiNames)]
			for k, spoil := range []struct {
				what string
				do   func(dir string)
			}{
				{"a NUL first", func(dir string) { writtenFile(t, filepath.Join(dir, name), []byte("\x00"+canary+"\n")) }},
				{"a NUL later", func(dir string) {
					p := filepath.Join(dir, name)
					writtenFile(t, p, append(readFile(t, p), "x\x00"+canary+"\n"...))
				}},
				{"linked", func(dir string) {
					if err := os.Remove(filepath.Join(dir, name)); err != nil {
						t.Fatal(err)
					}
					if err := os.Symlink(sibling, filepath.Join(dir, name)); err != nil {
						t.Fatal(err)
					}
				}},
				{"over 16 MiB", func(dir string) { writtenFile(t, filepath.Join(dir, name), big) }},
			} {
				if i > 0 && k != i%4 {
					continue
				}
				dir := copyTree(t, ipmi)
				spoil.do(dir)
				refused(t, name+" "+spoil.what, "--in", dir, "--out", filepath.Join(t.TempDir(), "out"), "--key", key)
			}
		}
		stray := copyTree(t, ipmi)
		writtenFile(t, filepath.Join(stray, "notes.txt"), []byte("stray notes on "+plantedSerial+" "+canary+"\n"))
		out, _ := sanitized(t, stray, testKey)
		if _, ok := files(t, out)["notes.txt"]; ok {
			t.Error("the stray file reached the output")
		}
		if got := reportOf(t, out).Ignored; got != 1 {
			t.Errorf("a stray file: %d entries counted outside the format, want 1", got)
		}
	})

	t.Run("each classed field takes its own pseudonym, a tight colon one too; spacing is kept", func(t *testing.T) {
		edited := copyTree(t, ipmi)
		fru := "FRU Device Description : Builtin FRU Device (ID 0)\n" +
			" Chassis Serial        : CSER-0003C\n" +
			" Board Serial          : bser-0002b\n" +
			" Product Serial        : PSER-0001A   \n" +
			" Product Asset Tag:ATAG-TIGHT-42\n" +
			" Product Asset Tag     : ATAG-ISFIELD-43\n" +
			" Board Product         : Model X   "
		writtenFile(t, filepath.Join(edited, "fru"), []byte(fru))
		at := filepath.Join(t.TempDir(), "map")
		out, _ := sanitized(t, edited, testKey, "--emit-map", at)
		_, lines := identityMapOf(t, at)
		for _, v := range []string{"CSER-0003C", "bser-0002b", "PSER-0001A", "ATAG-TIGHT-42", "ATAG-ISFIELD-43"} {
			if !slices.ContainsFunc(lines, func(l mapLine) bool { return l.Class == "serial" && l.Original == v }) {
				t.Errorf("the map does not hold the field value %q as written", v)
			}
		}
		got := strings.SplitAfter(string(readFile(t, filepath.Join(out, "fru"))), "\n")
		want := strings.SplitAfter(fru, "\n")
		if len(got) != len(want) {
			t.Fatalf("the fru has %d lines, want %d", len(got), len(want))
		}
		var seen []string
		for i, value := range map[int]string{1: "CSER-0003C", 2: "bser-0002b", 3: "PSER-0001A", 4: "ATAG-TIGHT-42",
			5: "ATAG-ISFIELD-43"} {
			head, tail, _ := strings.Cut(want[i], value)
			mid, headKept := strings.CutPrefix(got[i], head)
			mid, tailKept := strings.CutSuffix(mid, tail)
			if !headKept || !tailKept || mid == value || !sameShape(value, mid) {
				t.Errorf("line %d %q became %q; want only its value replaced, in its shape", i+1, want[i], got[i])
			}
			if slices.Contains(seen, mid) {
				t.Errorf("two fields share the pseudonym %q", mid)
			}
			seen = append(seen, mid)
		}
		for _, i := range []int{0, 6} {
			if got[i] != want[i] {
				t.Errorf("line %d %q became %q, want it kept", i+1, want[i], got[i])
			}
		}
	})

	t.Run("an unclassed shape left in a dump is reported with its file, exit 1", func(t *testing.T) {
		clean, _ := sanitized(t, ipmi, testKey, "--map-in", mapDir)
		residue := copyTree(t, ipmi)
		for name, line := range map[string]string{"sdr": "Aux Mail         | ops@rv-sdr.example | ok\n",
			"mc-info": "Aux Address             : 0E:11:22:33:44:56\n"} {
			writtenFile(t, filepath.Join(residue, name), append(readFile(t, filepath.Join(residue, name)), line...))
		}
		out, r := sanitized(t, residue, testKey, "--map-in", mapDir)
		if r.code != 1 {
			t.Errorf("exited %d, want 1", r.code)
		}
		for _, name := range []string{"sdr", "mc-info"} {
			in := func(out string) bool {
				return slices.ContainsFunc(reportOf(t, out).Findings, func(f reportFinding) bool {
					return f.File == name && !f.Waived
				})
			}
			if !in(out) || in(clean) {
				t.Errorf("%s: a finding with the residue %v, without it %v; want one only with it", name, in(out), in(clean))
			}
		}
	})
}

// mapVariant is a copy of the map at dir with its file rewritten by edit, given the header and the other lines.
func mapVariant(t *testing.T, dir string, edit func(head []byte, rest []byte) []byte) string {
	t.Helper()
	to := copyTree(t, dir)
	head, rest, _ := bytes.Cut(readFile(t, filepath.Join(to, identityMapFile)), []byte("\n"))
	writtenFile(t, filepath.Join(to, identityMapFile), edit(slices.Clip(head), rest))
	return to
}

// mapRules holds the map reader's refusals, its lines, and when --emit-map is judged and undone.
func mapRules(t *testing.T, in string) {
	key := keyFile(t, testKey)
	mapDir := filepath.Join(t.TempDir(), "map")
	if _, r := sanitized(t, in, testKey, "--emit-map", mapDir); r.code != 0 && r.code != 1 {
		t.Fatalf("exited %d", r.code)
	}

	t.Run("a map that is malformed, of an unknown field or class, too large or not a file is refused", func(t *testing.T) {
		if _, r := sanitized(t, in, testKey, "--map-in", mapDir); r.code != 0 && r.code != 1 {
			t.Fatalf("the map itself: exited %d", r.code)
		}
		// The last part is the rest of the file, which ends in its own newline.
		join := func(parts ...[]byte) []byte { return bytes.Join(parts, []byte("\n")) }
		same := mapVariant(t, mapDir, func(h, rest []byte) []byte { return join(h, rest) })
		if _, r := sanitized(t, in, testKey, "--map-in", same); r.code != 0 && r.code != 1 {
			t.Fatalf("the map rewritten as it was: exited %d", r.code)
		}
		notFile := copyTree(t, mapDir)
		if err := os.Remove(filepath.Join(notFile, identityMapFile)); err != nil {
			t.Fatal(err)
		}
		mkdirs(t, filepath.Join(notFile, identityMapFile))
		for what, dir := range map[string]string{
			"a header with an unknown field": mapVariant(t, mapDir, func(h, rest []byte) []byte {
				return join(append(bytes.TrimSuffix(h, []byte("}")), []byte(`, "extra": 1}`)...), rest)
			}),
			"a line of an unknown class": mapVariant(t, mapDir, func(h, rest []byte) []byte {
				return join(h, []byte(`{"class": "bogus", "original": "S-PLANTED-0001", "pseudonym": "S-QWERTYU-0001"}`), rest)
			}),
			"a line that is not JSON": mapVariant(t, mapDir, func(h, rest []byte) []byte {
				return join(h, []byte("not json"), rest)
			}),
			"a map over 64 MiB": mapVariant(t, mapDir, func(h, rest []byte) []byte {
				return join(append(h, bytes.Repeat([]byte(" "), 64<<20)...), rest)
			}),
			"a map that is a directory": notFile,
			"a header with no keyId": mapVariant(t, mapDir, func(h, rest []byte) []byte {
				return join(rekeyed(t, h, func(m map[string]any) { delete(m, "keyId") }), rest)
			}),
		} {
			refused(t, what, "--in", in, "--out", filepath.Join(t.TempDir(), "out"), "--key", key, "--map-in", dir)
		}
	})

	t.Run("an original collected as a number and as a string is one line", func(t *testing.T) {
		p := planted()
		p.Edits = append(p.Edits, fixtures.Set{Path: "/redfish/v1/Chassis/1U", Pointer: "/SerialNumber", JSON: `98765432`},
			fixtures.Add{Path: managerURL, Member: "SerialNumber", JSON: `"98765432"`})
		twice, _ := build(t, p)
		at := filepath.Join(t.TempDir(), "map")
		sanitized(t, twice, testKey, "--emit-map", at)
		_, lines := identityMapOf(t, at)
		if n := len(slices.DeleteFunc(lines, func(l mapLine) bool { return l.Original != "98765432" })); n != 1 {
			t.Errorf("%d lines for the original, want 1", n)
		}
	})

	t.Run("--emit-map is judged before anything is written, and a later failure leaves nothing", func(t *testing.T) {
		existing := t.TempDir()
		writtenFile(t, filepath.Join(existing, "kept"), []byte("kept"))
		repo := aRoost(t)
		readOnly := t.TempDir()
		if err := os.Chmod(readOnly, 0o500); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.Chmod(readOnly, 0o700) })
		for what, at := range map[string]string{
			"an --emit-map that exists":         existing,
			"an --emit-map git does not ignore": filepath.Join(repo, "maps", "map"),
			"an --emit-map it cannot make":      filepath.Join(readOnly, "map"),
		} {
			before := snapshot(t, at)
			out := filepath.Join(t.TempDir(), "out")
			r := runSanitize(t, "--in", in, "--out", out, "--key", key, "--emit-map", at)
			if r.code == 0 || r.code == 1 {
				t.Errorf("%s: exited %d, want a refusal", what, r.code)
			}
			late := at == filepath.Join(readOnly, "map")
			if r.code != 2 || !late && strings.Contains(r.stderr, `"msg":"config"`) {
				t.Errorf("%s: exited %d or dumped its settings; want 2, judged before the run", what, r.code)
			}
			if !absent(t, out) || !absent(t, defaultReport(out)) {
				t.Errorf("%s: the output or the report was left", what)
			}
			sameSnapshot(t, what, before, snapshot(t, at))
		}
		if !absent(t, filepath.Join(repo, "maps")) {
			t.Error("a map was made where git does not ignore it")
		}
		inside := copyTree(t, in)
		refused(t, "an --emit-map inside the input", "--in", inside, "--out", filepath.Join(t.TempDir(), "out"), "--key", key,
			"--emit-map", filepath.Join(inside, "map"))
		around := filepath.Join(t.TempDir(), "map")
		refused(t, "an --emit-map around the output", "--in", in, "--out", filepath.Join(around, "out"), "--key", key,
			"--emit-map", around)
		aroundReport := filepath.Join(t.TempDir(), "map")
		refused(t, "an --emit-map around the report", "--in", in, "--out", filepath.Join(t.TempDir(), "out"), "--key", key,
			"--report", filepath.Join(aroundReport, "report.json"), "--emit-map", aroundReport)
	})
}

// rekeyed is a map header line with its members changed by edit.
func rekeyed(t *testing.T, head []byte, edit func(map[string]any)) []byte {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(head, &m); err != nil {
		t.Fatal(err)
	}
	edit(m)
	out, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return out
}
