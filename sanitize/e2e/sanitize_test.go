// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/sha512"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/asn1"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"maps"
	"math/big"
	"net"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/internal/identity"
	"github.com/sineferro/tyto/testing/fixtures"
)

const (
	sessions   = "/redfish/v1/SessionService/Sessions"
	clientCert = "/redfish/v1/UpdateService/ClientCertificates/1"
	enrollCert = "/redfish/v1/CertificateService/EnrollmentCACertificates/1"
	eth0       = managerURL + "/EthernetInterfaces/eth0"
)

// shape is a body's structure: each value's pointer, member names included, and its JSON kind.
func shape(t *testing.T, body []byte) []string {
	t.Helper()
	var out []string
	var walk func(p string, v any)
	walk = func(p string, v any) {
		switch v := v.(type) {
		case map[string]any:
			out = append(out, p+" object")
			for _, k := range slices.Sorted(maps.Keys(v)) {
				walk(p+"/"+strings.ReplaceAll(strings.ReplaceAll(k, "~", "~0"), "/", "~1"), v[k])
			}
		case []any:
			out = append(out, p+" array")
			for i, e := range v {
				walk(fmt.Sprintf("%s/%d", p, i), e)
			}
		default:
			out = append(out, fmt.Sprintf("%s %T", p, v))
		}
	}
	walk("", decoded(t, body))
	return out
}

// kinds is the sequence of JSON token kinds of a file of JSON values, strings' contents aside.
func kinds(data []byte) string {
	var b strings.Builder
	dec := json.NewDecoder(bytes.NewReader(data))
	for {
		tok, err := dec.Token()
		if err != nil {
			return b.String()
		}
		switch v := tok.(type) {
		case json.Delim:
			b.WriteString(v.String())
		default:
			fmt.Fprintf(&b, "%T,", v)
		}
	}
}

// plantedCert is the default set's certificate, as PEM and DER.
func plantedCert(t *testing.T) (string, []byte) {
	t.Helper()
	for _, v := range fixtures.Default().Values {
		if v.Class == identity.Cert {
			block, _ := pem.Decode([]byte(v.Value))
			return v.Value, block.Bytes
		}
	}
	t.Fatal("no certificate is planted")
	return "", nil
}

// sanCertificate is a self-signed certificate with organisation, unit, locality and country, and DNS and IP
// alternative names, as PEM; and its private key as PEM.
func sanCertificate(t *testing.T) (string, string) {
	t.Helper()
	priv := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{7}, ed25519.SeedSize))
	tpl := &x509.Certificate{
		SerialNumber: big.NewInt(77),
		Subject: pkix.Name{Country: []string{"US"}, Organization: []string{"Planted Org"},
			OrganizationalUnit: []string{"Planted Unit"}, Locality: []string{"Plantedville"},
			CommonName: "certhost.planted.example"},
		NotBefore:   time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
		NotAfter:    time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC),
		DNSNames:    []string{"certhost.planted.example", "alt.planted.example"},
		IPAddresses: []net.IP{net.ParseIP("203.0.113.40")},
	}
	der, err := x509.CreateCertificate(nil, tpl, tpl, priv.Public(), priv)
	if err != nil {
		t.Fatal(err)
	}
	key, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})),
		string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: key}))
}

// regenerated parses a regenerated certificate and holds what every one must be: Ed25519, signed by its own key,
// not a CA, with no extension but the alternative names.
func regenerated(t *testing.T, text string) *x509.Certificate {
	t.Helper()
	block, rest := pem.Decode([]byte(text))
	if block == nil || block.Type != "CERTIFICATE" || len(bytes.TrimSpace(rest)) != 0 {
		t.Fatalf("%q is not one PEM certificate", text)
	}
	c, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := c.PublicKey.(ed25519.PublicKey); !ok ||
		c.CheckSignature(c.SignatureAlgorithm, c.RawTBSCertificate, c.Signature) != nil {
		t.Error("not an Ed25519 certificate signed by its own key")
	}
	if c.IsCA {
		t.Error("the regenerated certificate is a CA")
	}
	for _, e := range c.Extensions {
		if !e.Id.Equal(asn1.ObjectIdentifier{2, 5, 29, 17}) {
			t.Errorf("the regenerated certificate keeps the extension %v", e.Id)
		}
	}
	return c
}

func inReserved(s string) bool {
	a, err := netip.ParseAddr(s)
	return err == nil && (netip.MustParsePrefix("192.0.2.0/24").Contains(a) ||
		netip.MustParsePrefix("198.51.100.0/24").Contains(a))
}

func fingerprintsOf(der []byte) (sha1Bare, sha512Bare string) {
	a, b := sha1.Sum(der), sha512.Sum512(der)
	return hex.EncodeToString(a[:]), hex.EncodeToString(b[:])
}

func TestCore(t *testing.T) {
	t.Run("T-SAN-001", func(t *testing.T) {
		in, m := plantedBuild(t)
		requireAllFound(t, m, in)
		for _, extra := range [][]string{nil, {"--keep-logs"}} {
			out, r := sanitized(t, in, testKey, extra...)
			all := withoutNames(t, withReport(t, out))
			for name := range files(t, out) {
				all["(name) "+name] = []byte(name)
			}
			all["(stdout)"], all["(stderr)"] = []byte(r.stdout), []byte(r.stderr)
			if hits := found(t, m, all); len(hits) > 0 {
				t.Errorf("flags %q: planted values remain: %v", extra, hits)
			}
			keptNamesReported(t, m, out)
			for name, data := range all {
				for _, k := range []string{string(testKey), hex.EncodeToString(testKey)} {
					if bytes.Contains(bytes.ToLower(data), []byte(strings.ToLower(k))) {
						t.Errorf("flags %q: %s holds the key", extra, name)
					}
				}
			}
		}
		bodiesAndValues(t)
		valuesNotUTF8(t)
	})

	t.Run("T-SAN-002", func(t *testing.T) {
		in, _ := bareBuild(t)
		din := openCapture(t, in)
		if bad := unresolved(t, din); len(bad) > 0 {
			t.Fatalf("the input's links do not resolve: %v", bad)
		}
		p := planted()
		p.Edits = append(p.Edits, fixtures.Add{Path: "/redfish/v1/Chassis/1U", Member: "HostName", JSON: `"redfish"`})
		hostile, _ := build(t, p)
		dh := openCapture(t, hostile)
		if bad := unresolved(t, dh); len(bad) > 0 {
			t.Fatalf("the input's links do not resolve: %v", bad)
		}
		out, _ := sanitized(t, in, testKey, "--keep-logs")
		dout := openCapture(t, out)
		sameLines(t, din, dout)
		if len(dout.Links) != len(din.Links) || len(dout.Probes) != len(din.Probes) {
			t.Errorf("links %d and probes %d; want the input's %d and %d", len(dout.Links), len(dout.Probes),
				len(din.Links), len(din.Probes))
		}
		bodies := 0
		for i, r := range din.Requests {
			o := dout.Requests[i]
			if o.Method != r.Method || o.Status != r.Status || (o.Body == nil) != (r.Body == nil) {
				t.Errorf("line %d: %s %d, want %s %d with the input's body or none", i+1, o.Method, o.Status, r.Method, r.Status)
				continue
			}
			if r.Body == nil || !strings.HasSuffix(r.Body.File, ".json") {
				continue
			}
			bodies++
			if got, want := shape(t, bodyOf(t, dout, i)), shape(t, bodyOf(t, din, i)); !slices.Equal(got, want) {
				t.Errorf("line %d: the body's properties or types differ from the input's", i+1)
			}
		}
		if bodies < 100 {
			t.Errorf("%d JSON bodies compared; the fixture has hundreds", bodies)
		}
		if bad := unresolved(t, dout); len(bad) > 0 {
			t.Errorf("links that no longer resolve: %v", bad)
		}
		t.Run("a host name that is a path word leaves the tree whole", func(t *testing.T) {
			out, _ := sanitized(t, hostile, testKey, "--keep-logs")
			d := openCapture(t, out)
			if len(d.Requests) != len(dh.Requests) || len(d.Links) != len(dh.Links) {
				t.Errorf("%d lines and %d links, want %d and %d", len(d.Requests), len(d.Links), len(dh.Requests),
					len(dh.Links))
			}
			if bad := unresolvedBut(t, d, verbatimURL); len(bad) > 0 {
				t.Errorf("links that no longer resolve: %v", bad)
			}
		})
		memberNamesKept(t)
	})

	t.Run("T-SAN-003", func(t *testing.T) {
		in, _ := plantedBuild(t)
		din := openCapture(t, in)
		i := lineOf(t, din, systemURL)
		sys := bodyAt(t, din, i)
		for p, want := range map[string]string{"/SerialNumber": plantedSerial, "/Id": plantedSerial,
			"/Name": "WebFrontEnd483 " + plantedSerial, "/@odata.id": systemURL,
			"/Oem/Planted/" + plantedSerial + "/@odata.id": systemURL} {
			if got := stringAt(t, sys, p); got != want {
				t.Fatalf("the input's system has %q at %s, want %q", got, p, want)
			}
		}
		permanent := -1
		for n, r := range din.Requests {
			if strings.HasSuffix(r.URL, "/12446A3B8890") && r.Body != nil {
				permanent = n
				break
			}
		}
		if permanent < 0 || stringAt(t, bodyAt(t, din, permanent), "/PermanentMACAddress") != "12:44:6A:3B:88:90" {
			t.Fatal("no EthernetInterface is named by the bare mockup MAC 12446A3B8890")
		}
		out, _ := sanitized(t, in, testKey, "--keep-logs")
		dout := openCapture(t, out)
		sameLines(t, din, dout)
		got := bodyAt(t, dout, i)
		p := stringAt(t, got, "/SerialNumber")
		if p == plantedSerial || !sameShape(plantedSerial, p) {
			t.Fatalf("the serial became %q", p)
		}
		renamed := "/redfish/v1/Systems/" + p
		for ptr, want := range map[string]string{"/Id": p, "/Name": "WebFrontEnd483 " + p, "/@odata.id": renamed,
			"/Oem/Planted/" + plantedSerial + "/@odata.id": renamed} {
			if v, ok := valueAt(got, ptr); !ok || v != want {
				t.Errorf("at %s: %v, want %q", ptr, v, want)
			}
		}
		segs := segmentMap(t, din, dout)
		mac := strings.ToUpper(hexDigits(stringAt(t, bodyAt(t, dout, permanent), "/PermanentMACAddress")))
		if segs[plantedSerial] != p || segs["12446A3B8890"] != mac {
			t.Errorf("path segments became %q and %q; want the serial's %q and the MAC's bare %q", segs[plantedSerial],
				segs["12446A3B8890"], p, mac)
		}
		for n, r := range din.Requests {
			if want := mapped(segs, r.URL); dout.Requests[n].URL != want {
				t.Errorf("line %d: url %q, want %q", n+1, dout.Requests[n].URL, want)
			}
		}
		segs = linkSegments(t, segs, din, dout)
		followed := 0
		for n, l := range din.Links {
			if strings.HasPrefix(l.Key, systemURL) {
				followed++
			}
			if want := mapped(segs, l.Key); strings.HasPrefix(l.Key, "/") && dout.Links[n].Key != want {
				t.Errorf("link %d: key %q, want %q", n+1, dout.Links[n].Key, want)
			}
		}
		if followed == 0 {
			t.Fatal("no link leads to the system")
		}
		if bad := unresolved(t, dout); len(bad) > 0 {
			t.Errorf("links that no longer resolve: %v", bad)
		}
	})

	t.Run("T-SAN-005", func(t *testing.T) {
		in, m := plantedBuild(t)
		din := openCapture(t, in)
		classes := [][2]string{{"S-PLANTED-0002", "/SerialNumber"}, {"5f1a6c3e-9b2d-4e7f-8a01-c2d3e4f5a6b7", "/UUID"},
			{"02:00:00:A1:B2:C3", "/MACAddress"}, {"plantedhost", "/HostName"}, {"planted-operator", "/UserName"},
			{"203.0.113.17", "/Address"}, {"203.0.113.254", "/Gateway"}}
		for _, c := range classes {
			bodyPosition(t, m, c[0], c[1])
		}
		ci := lineOf(t, din, certURL)
		t.Run("one key gives byte-identical output and report, in this process or another", func(t *testing.T) {
			a, _ := sanitized(t, in, testKey, "--keep-logs")
			b, _ := sanitized(t, in, testKey, "--keep-logs")
			fa, fb := files(t, a), files(t, b)
			if len(fa) < 100 || !maps.EqualFunc(fa, fb, bytes.Equal) {
				t.Errorf("two runs with one key differ")
			}
			ra, _ := os.ReadFile(defaultReport(a))
			rb, _ := os.ReadFile(defaultReport(b))
			if len(ra) == 0 || !bytes.Equal(ra, rb) {
				t.Error("two runs with one key wrote different reports")
			}
			child := filepath.Join(t.TempDir(), "sanitized")
			if code := runChild(t, "--in", in, "--out", child, "--key", keyFile(t, testKey), "--keep-logs"); code != 0 &&
				code != 1 {
				t.Fatalf("tyto capture sanitize in its own process exited %d", code)
			}
			if !maps.EqualFunc(fa, files(t, child), bytes.Equal) {
				t.Error("a run in another process differs")
			}
		})
		t.Run("another key gives other pseudonyms of every class, in the same structure", func(t *testing.T) {
			a, _ := sanitized(t, in, testKey, "--keep-logs")
			c, _ := sanitized(t, in, otherKey, "--keep-logs")
			fa, fc := files(t, a), files(t, c)
			if !slices.Equal(slices.Sorted(maps.Keys(fa)), slices.Sorted(maps.Keys(fc))) {
				t.Fatalf("another key wrote other files")
			}
			for name, data := range fa {
				if strings.HasSuffix(name, ".json") || strings.HasSuffix(name, ".jsonl") {
					if kinds(data) != kinds(fc[name]) {
						t.Errorf("%s: another key changed the structure", name)
					}
				}
			}
			da, dc := openCapture(t, a), openCapture(t, c)
			sameIP := 0
			for _, cl := range classes {
				_, va := pair(t, m, din, da, cl[0], cl[1])
				_, vc := pair(t, m, din, dc, cl[0], cl[1])
				switch {
				case strings.HasPrefix(cl[0], "203."):
					if va == vc {
						sameIP++
					}
				case va == vc:
					t.Errorf("%q became %q under both keys", cl[0], va)
				}
			}
			if sameIP == 2 {
				t.Error("both addresses drew alike under two keys")
			}
			if stringAt(t, bodyAt(t, da, ci), "/CertificateString") == stringAt(t, bodyAt(t, dc, ci), "/CertificateString") {
				t.Error("the certificate was regenerated alike under two keys")
			}
		})
		t.Run("a key that is missing, a link, shared, of another length or in a work tree is refused", func(t *testing.T) {
			dir := t.TempDir()
			good := keyFile(t, testKey)
			link := filepath.Join(dir, "link.key")
			if err := os.Symlink(good, link); err != nil {
				t.Fatal(err)
			}
			mode := func(name string, data []byte, perm os.FileMode) string {
				p := writtenFile(t, filepath.Join(dir, name), data)
				if err := os.Chmod(p, perm); err != nil {
					t.Fatal(err)
				}
				return p
			}
			repo := t.TempDir()
			gitInit(t, repo)
			writtenFile(t, filepath.Join(repo, ".gitignore"), []byte("*.key\n"))
			deep := filepath.Join(repo, "sub", "deeper")
			if err := os.MkdirAll(deep, 0o700); err != nil {
				t.Fatal(err)
			}
			cases := map[string]string{
				"a missing file":                     filepath.Join(dir, "none.key"),
				"a symlink to a good key":            link,
				"group-readable":                     mode("group.key", testKey, 0o640),
				"other-readable":                     mode("other.key", testKey, 0o604),
				"31 bytes":                           mode("short.key", testKey[:31], 0o600),
				"33 bytes":                           mode("long.key", append(slices.Clone(testKey), 'x'), 0o600),
				"a directory":                        t.TempDir(),
				"in a git work tree, though ignored": writtenFile(t, filepath.Join(repo, "in.key"), testKey),
				"deep in a git work tree":            writtenFile(t, filepath.Join(deep, "in.key"), testKey),
				"where .git cannot be looked at":     unlookable(t),
			}
			for what, key := range cases {
				refused(t, what, "--in", in, "--out", filepath.Join(t.TempDir(), "out"), "--key", key)
			}
		})
	})

	t.Run("T-SAN-006", func(t *testing.T) {
		const registry = "/redfish/v1/Registries/Base.1.5.0.json"
		p := planted()
		p.Edits = append(p.Edits, fixtures.Add{Path: registry, Member: "Severity",
			JSON: `"` + plantedSerial + ` 0E:11:22:33:44:70"`})
		in, m := build(t, p)
		din := openCapture(t, in)
		ri := lineOf(t, din, registry)
		if !bytes.Contains(bodyOf(t, din, ri), []byte(plantedSerial)) {
			t.Fatal("the registry does not hold the planted serial")
		}
		kept := []string{"Model", "PartNumber", "FirmwareVersion", "BiosVersion", "Reading", "ReadingCelsius", "Version"}
		type place struct {
			line    int
			pointer string
			value   any
		}
		var places []place
		seen := map[string]bool{}
		var verbatim []int
		for i, r := range din.Requests {
			if r.Body == nil {
				continue
			}
			if verbatimURL(r.URL) {
				verbatim = append(verbatim, i)
			}
			if !strings.HasSuffix(r.Body.File, ".json") {
				continue
			}
			var walk func(p string, v any)
			walk = func(p string, v any) {
				switch v := v.(type) {
				case map[string]any:
					for k, e := range v {
						if slices.Contains(kept, k) {
							places = append(places, place{i, p + "/" + k, e})
							seen[k] = true
						}
						walk(p+"/"+k, e)
					}
				case []any:
					for n, e := range v {
						walk(fmt.Sprintf("%s/%d", p, n), e)
					}
				}
			}
			walk("", bodyAt(t, din, i))
		}
		for _, k := range kept {
			if !seen[k] {
				t.Fatalf("the fixture has no %s", k)
			}
		}
		if len(verbatim) < 4 {
			t.Fatalf("the fixture has %d schema and registry bodies", len(verbatim))
		}
		out, _ := sanitized(t, in, testKey, "--keep-logs")
		dout := openCapture(t, out)
		sameLines(t, din, dout)
		for _, p := range places {
			if v, ok := valueAt(bodyAt(t, dout, p.line), p.pointer); !ok || !reflect.DeepEqual(v, p.value) {
				t.Errorf("line %d %s: %v, want %v kept", p.line+1, p.pointer, v, p.value)
			}
		}
		// A verbatim document changes only in its string values, where the originals the fixture holds stand.
		for _, i := range verbatim {
			bin, bout := bodyOf(t, din, i), bodyOf(t, dout, i)
			if !strings.HasSuffix(din.Requests[i].Body.File, ".json") {
				continue
			}
			_, skin := strs(bin)
			_, skout := strs(bout)
			if skin != skout || !slices.Equal(shape(t, bin), shape(t, bout)) {
				t.Errorf("%s: the body changed beyond its string values", din.Requests[i].URL)
			}
		}
		_, pseudo := pair(t, m, din, dout, plantedSerial, "/SerialNumber")
		if g := stringAt(t, bodyAt(t, dout, ri), "/Severity"); g != pseudo+" 0E:11:22:33:44:70" {
			t.Errorf("the registry's planted string became %q, want its serial replaced alone", g)
		}
		if _, ok := findingAt(reportOf(t, out), dout.Requests[ri].Body.File, "/Severity"); !ok {
			t.Error("the residue in the registry was not reported")
		}
		verbatimOriginals(t)
		verbatimNumbers(t)
	})

	t.Run("T-SAN-008", func(t *testing.T) {
		q := strconv.Quote
		certPEM, keyPEM := sanCertificate(t)
		p := planted()
		sanDER, _ := pem.Decode([]byte(certPEM))
		sanPrint := sha256.Sum256(sanDER.Bytes)
		sanColons := strings.ToUpper(colonPairs(hex.EncodeToString(sanPrint[:])))
		// Beside the mockup's two sessions, one under the floor and one a placeholder; and sessions named only in
		// headers, ended by # and /, and only inside a body string, ended by ?.
		p.Edits = append(p.Edits, fixtures.Set{Path: sessions, Pointer: "/Members", JSON: `[{"@odata.id": "` + sessions +
			`/1234567890ABCDEF"}, {"@odata.id": "` + sessions + `/1234567890ABCDEG"}, {"@odata.id": "` + sessions + `/7"},` +
			` {"@odata.id": "` + sessions + `/Unknown"}]`},
			fixtures.Set{Path: sessions, Pointer: "/Members@odata.count", JSON: "4"},
			fixtures.Header{Path: "/redfish/v1/SessionService", Name: "Location",
				Values: []string{sessions + "/1234567890ABCDEF"}},
			fixtures.Header{Path: "/redfish/v1/AccountService", Name: "Location",
				Values: []string{sessions + "/LOCONLY01#frag", sessions + "/SLASHONLY1/"}},
			fixtures.Add{Path: "/redfish/v1/Systems/437XR1138R2", Pointer: "/Oem/Planted", Member: "SessionNote",
				JSON: q("see " + sessions + "/BODYONLY1?x=1")},
			fixtures.Add{Path: clientCert, Member: "Oem", JSON: `{"Fingerprint": ` + q(sanColons) + `}`},
			fixtures.Set{Path: clientCert, Pointer: "/Fingerprint", JSON: q(sanColons)},
			fixtures.Set{Path: clientCert, Pointer: "/CertificateString", JSON: q(certPEM)},
			fixtures.Set{Path: enrollCert, Pointer: "/CertificateString", JSON: q(keyPEM)},
			fixtures.Set{Path: "/redfish/v1/Systems/437XR1138R2/Certificates/contoso-subca", Pointer: "/CertificateString",
				JSON: q(certPEM + certPEM)},
			fixtures.Add{Path: "/redfish/v1/Systems/437XR1138R2", Pointer: "/Oem/Planted", Member: "Malformed",
				JSON: `{"MACAddress": "02:00:00:A1:B2", "Address": "10.0.0.300", "ChassisUUID": "1234-5678-9abc",` +
					` "Gateway": "fe80::1%eth0", "SerialNumber": "N/A-77812", "NameServers": ["names.planted.example"]}`},
			fixtures.Add{Path: "/redfish/v1/Systems/437XR1138R2", Pointer: "/Oem/Planted", Member: "CommunityEcho",
				JSON: q("community planted-community")},
			fixtures.Add{Path: "/redfish/v1/Systems/437XR1138R2", Pointer: "/Oem/Planted", Member: "CommunityB64",
				JSON: q("cGxhbnRlZC1jb21tdW5pdHk=")})
		in, m := build(t, p)
		// A session named only in a request's URL: capture never reads a session, so one of its 404s is made one.
		urlOnly := lineOf(t, openCapture(t, in), "/redfish/v1/JsonSchemas")
		editLine(t, in, urlOnly, func(line string) string {
			return replaceOnce(t, line, `"url":"/redfish/v1/JsonSchemas"`, `"url":"`+sessions+`/URLONLY01"`)
		})
		din := openCapture(t, in)
		si := lineOf(t, din, sessions)
		if lineOf(t, din, "/redfish/v1/AccountService/Roles/Administrator") < 0 {
			t.Fatal("the fixture has no Administrator role")
		}
		for n, want := range []string{sessions + "/PLANTEDSESSION01", sessions + "/1234567890ABCDEG", sessions + "/7",
			sessions + "/Unknown"} {
			if got := stringAt(t, bodyAt(t, din, si), fmt.Sprintf("/Members/%d/@odata.id", n)); got != want {
				t.Fatalf("the input's session %d is %q, want %q", n, got, want)
			}
		}
		ssi := lineOf(t, din, "/redfish/v1/SessionService")
		if !slices.Equal(header(din.Requests[ssi].RespHeaders, "Location"), []string{sessions + "/PLANTEDSESSION01"}) {
			t.Fatal("the session service's Location header is not as planted")
		}
		for _, p := range [][2]string{{"S-PLANTED-0002", "/SerialNumber"}, {"5f1a6c3e-9b2d-4e7f-8a01-c2d3e4f5a6b7", "/UUID"},
			{"02:00:00:A1:B2:C3", "/MACAddress"}, {"203.0.113.17", "/Address"}, {"203.0.113.254", "/Gateway"},
			{"plantedhost", "/HostName"}, {"host-planted.example", "/FQDN"}, {"planted-operator", "/UserName"},
			{"planted-community", "/CommunityString"}, {"2026-03-14T15:09:26Z", "/ManufacturingDate"},
			{"00:01:00:01:2C:3D:4E:5F:02:00:00:A1:B2:C4", "/DHCPv6DUID"}} {
			bodyPosition(t, m, p[0], p[1])
		}
		sys := lineOf(t, din, systemURL)
		for ptr, want := range map[string]string{"/Oem/Planted/Malformed/SerialNumber": "N/A-77812",
			"/Oem/Planted/CommunityEcho": "community planted-community"} {
			if got := stringAt(t, bodyAt(t, din, sys), ptr); got != want {
				t.Fatalf("the input's system holds %q at %s", got, ptr)
			}
		}
		cci, eci := lineOf(t, din, clientCert), lineOf(t, din, enrollCert)
		subca := lineOf(t, din, systemURL+"/Certificates/contoso-subca")
		lineOf(t, din, certURL)
		lineOf(t, din, managerURL+"/LogServices/Log/Entries/1")
		lineOf(t, din, systemURL+"/LogServices/Log1/Entries/2")
		out, _ := sanitized(t, in, testKey, "--keep-logs")
		dout := openCapture(t, out)
		t.Run("serial", func(t *testing.T) {
			o, p := pair(t, m, din, dout, "S-PLANTED-0002", "/SerialNumber")
			if p == o || !sameShape(o, p) {
				t.Errorf("serial %q became %q", o, p)
			}
		})
		t.Run("serial: a run of hex pairs renders each pair as a letter G to Z and a hex digit", func(t *testing.T) {
			o, p := pair(t, m, din, dout, "00:01:00:01:2C:3D:4E:5F:02:00:00:A1:B2:C4", "/DHCPv6DUID")
			if !regexp.MustCompile(`^[G-Z][0-9A-F](?::[G-Z][0-9A-F]){13}$`).MatchString(p) {
				t.Errorf("DUID %q became %q", o, p)
			}
		})
		t.Run("uuid", func(t *testing.T) {
			o, p := pair(t, m, din, dout, "5f1a6c3e-9b2d-4e7f-8a01-c2d3e4f5a6b7", "/UUID")
			d := hexDigits(p)
			if !sameHex(o, p) || !strings.EqualFold(d[:8], "5a5a5a5a") || d[12] != hexDigits(o)[12] {
				t.Errorf("uuid %q became %q", o, p)
			}
		})
		t.Run("mac, its OUI kept, or replaced with the flag", func(t *testing.T) {
			o, p := pair(t, m, din, dout, "02:00:00:A1:B2:C3", "/MACAddress")
			if !sameHex(o, p) || !strings.HasPrefix(p, "02:00:00:5A:") || p == o {
				t.Errorf("mac %q became %q", o, p)
			}
			flagged, _ := sanitized(t, in, testKey, "--keep-logs", "--replace-oui")
			if _, f := pair(t, m, din, openCapture(t, flagged), "02:00:00:A1:B2:C3", "/MACAddress"); !sameHex(o, f) ||
				!strings.HasPrefix(f, "02:5A:5A:5A:") {
				t.Errorf("with --replace-oui, mac %q became %q", o, f)
			}
		})
		t.Run("ip, addresses that shared a /24 sharing one", func(t *testing.T) {
			o, a := pair(t, m, din, dout, "203.0.113.17", "/Address")
			_, b := pair(t, m, din, dout, "203.0.113.254", "/Gateway")
			if !inReserved(a) || !inReserved(b) || a == b {
				t.Fatalf("ip %q and the gateway became %q and %q", o, a, b)
			}
			if a[:strings.LastIndex(a, ".")] != b[:strings.LastIndex(b, ".")] {
				t.Errorf("203.0.113.17 and .254 became %q and %q, in two networks", a, b)
			}
		})
		t.Run("name", func(t *testing.T) {
			if o, p := pair(t, m, din, dout, "plantedhost", "/HostName"); !hostForm.MatchString(p) {
				t.Errorf("host name %q became %q", o, p)
			}
			if o, p := pair(t, m, din, dout, "host-planted.example", "/FQDN"); !fqdnForm.MatchString(p) {
				t.Errorf("FQDN %q became %q", o, p)
			}
		})
		t.Run("account: a placeholder for the user name; a community string blanked wherever it is", func(t *testing.T) {
			if o, p := pair(t, m, din, dout, "planted-operator", "/UserName"); !userForm.MatchString(p) {
				t.Errorf("user name %q became %q", o, p)
			}
			if o, p := pair(t, m, din, dout, "planted-community", "/CommunityString"); p != "<redacted:17>" {
				t.Errorf("community string %q became %q, want <redacted:17>", o, p)
			}
			b := bodyAt(t, dout, sys)
			if v := stringAt(t, b, "/Oem/Planted/CommunityEcho"); v != "community <redacted:17>" {
				t.Errorf("the echoed community string became %q", v)
			}
			if v := stringAt(t, b, "/Oem/Planted/CommunityB64"); strings.Contains(v, "cGxhbnRlZC1jb21tdW5pdHk") {
				t.Errorf("the community string's base64 form survives: %q", v)
			}
			if r := lineOf(t, dout, "/redfish/v1/AccountService/Roles/Administrator"); r < 0 {
				t.Error("the Administrator role, a placeholder, was renamed")
			}
		})
		t.Run("cert: regenerated with its subject's shape, its fingerprint the new one's", func(t *testing.T) {
			got := bodyAt(t, dout, lineOf(t, din, certURL))
			text := stringAt(t, got, "/CertificateString")
			c := regenerated(t, text)
			if !fqdnForm.MatchString(c.Subject.CommonName) || c.Issuer.CommonName != c.Subject.CommonName ||
				len(c.Subject.Names) != 1 {
				t.Errorf("subject %q, issuer %q; want one common name, a pseudonym", c.Subject, c.Issuer)
			}
			if !c.NotBefore.Equal(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)) ||
				!c.NotAfter.Equal(time.Date(2036, 1, 1, 0, 0, 0, 0, time.UTC)) {
				t.Errorf("validity %v to %v; want the original's", c.NotBefore, c.NotAfter)
			}
			fp := sha256.Sum256(c.Raw)
			if want := strings.ToUpper(colonPairs(hex.EncodeToString(fp[:]))); stringAt(t, got, "/Fingerprint") != want {
				t.Errorf("Fingerprint %q, want the new certificate's %q", stringAt(t, got, "/Fingerprint"), want)
			}
			if cn := stringAt(t, got, "/Subject/CommonName"); cn != c.Subject.CommonName {
				t.Errorf("Subject/CommonName %q, the certificate's %q", cn, c.Subject.CommonName)
			}
		})
		t.Run("cert: every attribute and alternative name pseudonymised, a country kept", func(t *testing.T) {
			b := bodyAt(t, dout, cci)
			c := regenerated(t, stringAt(t, b, "/CertificateString"))
			fp := sha256.Sum256(c.Raw)
			for _, ptr := range []string{"/Oem/Fingerprint", "/Fingerprint"} {
				if v := stringAt(t, b, ptr); v != strings.ToUpper(colonPairs(hex.EncodeToString(fp[:]))) {
					t.Errorf("%s, read before the certificate, became %q; want the regenerated one's", ptr, v)
				}
			}
			var values []string
			for _, n := range append(slices.Clone(c.Subject.Names), c.Issuer.Names...) {
				values = append(values, fmt.Sprint(n.Value))
			}
			values = append(values, c.DNSNames...)
			for _, ip := range c.IPAddresses {
				values = append(values, ip.String())
			}
			for _, v := range values {
				for _, o := range []string{"planted", "203.0.113.40"} {
					if strings.Contains(strings.ToLower(v), o) {
						t.Errorf("the regenerated certificate holds %q", v)
					}
				}
			}
			if !slices.Equal(c.Subject.Country, []string{"US"}) || !fqdnForm.MatchString(c.Subject.CommonName) {
				t.Errorf("subject %q; want the country kept and the common name a pseudonym", c.Subject)
			}
			for _, v := range [][]string{c.Subject.Organization, c.Subject.OrganizationalUnit, c.Subject.Locality} {
				if len(v) != 1 || !hostForm.MatchString(v[0]) {
					t.Errorf("subject attribute %q; want one name pseudonym", v)
				}
			}
			if len(c.DNSNames) != 2 || !fqdnForm.MatchString(c.DNSNames[0]) || !fqdnForm.MatchString(c.DNSNames[1]) ||
				len(c.IPAddresses) != 1 || !inReserved(c.IPAddresses[0].String()) || len(c.EmailAddresses)+len(c.URIs) != 0 {
				t.Errorf("alternative names %q and %v; want two names and one address, pseudonyms", c.DNSNames, c.IPAddresses)
			}
		})
		t.Run("a private key and two certificates in one string are secrets", func(t *testing.T) {
			if v := stringAt(t, bodyAt(t, dout, eci), "/CertificateString"); v != fmt.Sprintf("<redacted:%d>", len(keyPEM)) {
				t.Errorf("the private key became %q", v)
			}
			if v := stringAt(t, bodyAt(t, dout, subca), "/CertificateString"); v != fmt.Sprintf("<redacted:%d>",
				2*len(certPEM)) {
				t.Errorf("two certificates in one string became %q", v)
			}
		})
		t.Run("a value that does not parse as its class is a serial, and counted", func(t *testing.T) {
			if n := reportOf(t, out).Counts.Fallbacks; n != 4 {
				t.Errorf("the report counts %d fallbacks, want the 4 planted", n)
			}
			b := bodyAt(t, dout, sys)
			if v := stringAt(t, b, "/Oem/Planted/Malformed/NameServers/0"); !fqdnForm.MatchString(v) {
				t.Errorf("a DNS name under an address rule became %q; want a name pseudonym", v)
			}
			for ptr, o := range map[string]string{"MACAddress": "02:00:00:A1:B2", "Address": "10.0.0.300",
				"ChassisUUID": "1234-5678-9abc", "Gateway": "fe80::1%eth0", "SerialNumber": "N/A-77812"} {
				if v := stringAt(t, b, "/Oem/Planted/Malformed/"+ptr); v == o || !sameShape(o, v) {
					t.Errorf("%s %q became %q; want a serial's pseudonym", ptr, o, v)
				}
			}
		})
		t.Run("freetext kept is swept in place", func(t *testing.T) {
			_, user := pair(t, m, din, dout, "planted-operator", "/UserName")
			_, addr := pair(t, m, din, dout, "203.0.113.17", "/Address")
			i := lineOf(t, din, managerURL+"/LogServices/Log/Entries/1")
			msg := stringAt(t, bodyAt(t, dout, i), "/Message")
			parts := regexp.MustCompile(`^Login session (\S+) opened by (\S+) from (\S+)$`).FindStringSubmatch(msg)
			if parts == nil || !sameShape("PLANTEDSESSION01", parts[1]) || parts[1] == "PLANTEDSESSION01" ||
				parts[2] != user || parts[3] != addr {
				t.Errorf("the login message became %q; want its session, user %q and address %q replaced in place",
					msg, user, addr)
			}
		})
		t.Run("log collections truncated by default", func(t *testing.T) {
			var collections []string
			for _, r := range din.Requests {
				if strings.HasSuffix(r.URL, "/Entries") && r.Body != nil {
					collections = append(collections, r.URL)
				}
			}
			if len(collections) == 0 {
				t.Fatal("the fixture has no log entry collection")
			}
			trunc, _ := sanitized(t, in, testKey)
			dt := openCapture(t, trunc)
			emptied := 0
			for i, r := range dt.Requests {
				if entryURL.MatchString(r.URL) {
					t.Errorf("line %d: the log entry %s was kept", i+1, r.URL)
				}
				if strings.HasSuffix(r.URL, "/Entries") && r.Body != nil {
					emptied++
					b := bodyAt(t, dt, i)
					members, _ := valueAt(b, "/Members")
					count, _ := valueAt(b, "/Members@odata.count")
					if list, ok := members.([]any); !ok || len(list) != 0 || fmt.Sprint(count) != "0" {
						t.Errorf("%s: Members %v, count %v; want none, 0", r.URL, members, count)
					}
				}
			}
			if emptied != len(collections) {
				t.Errorf("%d log entry collections in the output, %d in the input", emptied, len(collections))
			}
		})
		t.Run("session IDs under the session collection, swept everywhere; one under the floor kept", func(t *testing.T) {
			got := bodyAt(t, dout, si)
			id := strings.TrimPrefix(stringAt(t, got, "/Members/0/@odata.id"), sessions+"/")
			if id == "PLANTEDSESSION01" || !sameShape("PLANTEDSESSION01", id) {
				t.Fatalf("the planted session became %q", id)
			}
			if other := stringAt(t, got, "/Members/1/@odata.id"); other == sessions+"/1234567890ABCDEG" {
				t.Errorf("the mockup's own session ID was kept: %q", other)
			}
			if short := stringAt(t, got, "/Members/2/@odata.id"); short != sessions+"/7" {
				t.Errorf("the session under the floor became %q, want it kept", short)
			}
			i := lineOf(t, din, systemURL+"/LogServices/Log1/Entries/2")
			if msg := stringAt(t, bodyAt(t, dout, i), "/Message"); msg != "Request refused: session "+id+" expired" {
				t.Errorf("the stored error message became %q; want the session's pseudonym %q in place", msg, id)
			}
			if loc := header(dout.Requests[ssi].RespHeaders, "Location"); !slices.Equal(loc, []string{sessions + "/" + id}) {
				t.Errorf("the Location header became %q, want the session's pseudonym", loc)
			}
			if v := stringAt(t, got, "/Members/3/@odata.id"); v != sessions+"/Unknown" {
				t.Errorf("the placeholder session became %q, want it kept", v)
			}
			only := func(what, text, before, after, original string) {
				t.Helper()
				id, ok := strings.CutPrefix(text, before)
				if id, ok2 := strings.CutSuffix(id, after); !ok || !ok2 || id == original || !sameShape(original, id) {
					t.Errorf("a session named only %s became %q", what, text)
				}
			}
			loc := header(dout.Requests[lineOf(t, din, "/redfish/v1/AccountService")].RespHeaders, "Location")
			if len(loc) != 2 {
				t.Fatalf("the account service's Location headers became %q", loc)
			}
			only("in a header, before #", loc[0], sessions+"/", "#frag", "LOCONLY01")
			only("in a header, before /", loc[1], sessions+"/", "/", "SLASHONLY1")
			only("in a body string, before ?", stringAt(t, bodyAt(t, dout, sys), "/Oem/Planted/SessionNote"), "see "+sessions+"/",
				"?x=<redacted:1>", "BODYONLY1")
			only("in a request URL", dout.Requests[urlOnly].URL, sessions+"/", "", "URLONLY01")
			for name, data := range withReport(t, out) {
				for _, o := range []string{"LOCONLY01", "SLASHONLY1", "BODYONLY1", "URLONLY01"} {
					if bytes.Contains(data, []byte(o)) {
						t.Errorf("%s still holds the session %s", name, o)
					}
				}
			}
		})
		t.Run("timestamps shifted only when asked", func(t *testing.T) {
			if o, p := pair(t, m, din, dout, "2026-03-14T15:09:26Z", "/ManufacturingDate"); p != o {
				t.Errorf("unshifted: %q became %q", o, p)
			}
			shifted, _ := sanitized(t, in, testKey, "--keep-logs", "--time-shift", "1h")
			if _, p := pair(t, m, din, openCapture(t, shifted), "2026-03-14T15:09:26Z", "/ManufacturingDate"); p !=
				"2026-03-14T16:09:26Z" {
				t.Errorf("shifted by 1h: %q", p)
			}
		})
		classRows(t)
		numbersClassed(t)
		certificateNames(t)
	})

	t.Run("T-SAN-009", func(t *testing.T) {
		q := strconv.Quote
		_, der := plantedCert(t)
		s1, s512 := fingerprintsOf(der)
		p := planted()
		p.Edits = append(p.Edits,
			fixtures.Set{Path: managerURL, Pointer: "/FirmwareVersion", JSON: q("2.1 build " + plantedSerial)},
			fixtures.Add{Path: eth0, Pointer: "/Oem/Planted", Member: "HostName", JSON: q("planted-x")},
			fixtures.Add{Path: eth0, Pointer: "/Oem/Planted", Member: "FQDN", JSON: q("planted-x.lab.example")},
			fixtures.Add{Path: "/redfish/v1/Systems/437XR1138R2", Pointer: "/Oem/Planted", Member: "Copies", JSON: "[" +
				q("s-planted-0001 at PLANTEDHOST") + ", " + q("reach planted-x.lab.example or planted-x") + ", " +
				q("2001:0db8:8000:0000:0000:0000:0000:0017") + ", " + q(s1) + ", " + q(strings.ToUpper(colonPairs(s1))) + ", " +
				q(s512) + ", " + q(strings.ToUpper(colonPairs(s512))) + ", " + q("S-PLANTED-0001X") + ", " +
				q("XS-PLANTED-0001") + ", " + q("S-PLANTED-0001-1") + ", " + q("<S-PLANTED-0001> & co") + ", " +
				q("2001:db8:8000:0:0:0:0:17") + ", " + q("/redfish/v1/Systems/SN%207731%20Q") + ", " +
				q("/redfish/v1/Systems?$filter=SN+7731+Q") + "]"},
			fixtures.Add{Path: eth0, Pointer: "/Oem/Planted", Member: "SerialNumber", JSON: q("SN 7731 Q")},
			fixtures.Header{Path: "/redfish/v1/Systems/437XR1138R2/Bios", Name: "Content-Type", Values: []string{"text/plain"}})
		in, m := buildLeak(t, p)
		bi := lineOf(t, openCapture(t, in), systemURL+"/Bios")
		editBody(t, in, bi, func([]byte) []byte { return []byte("bios of " + plantedSerial + " at plantedhost\n") })
		din := openCapture(t, in)
		mi, si := lineOf(t, din, managerURL), lineOf(t, din, systemURL)
		macs, ok := valueAt(bodyAt(t, din, mi), "/Oem/Planted/MACs")
		if list, isList := macs.([]any); !ok || !isList || len(list) != 8 {
			t.Fatalf("the manager's MACs are %v; want the eight notations", macs)
		}
		if !strings.HasSuffix(din.Requests[bi].Body.File, ".txt") || json.Valid(bodyOf(t, din, bi)) {
			t.Fatal("the Bios body is not plain text")
		}
		if copies, _ := valueAt(bodyAt(t, din, si), "/Oem/Planted/Copies"); len(copies.([]any)) != 14 {
			t.Fatal("the copies are not as planted")
		}
		bodyPosition(t, m, "02:00:00:A1:B2:C3", "/MACAddress")
		bodyPosition(t, m, "S-PLANTED-0002", "/SerialNumber")
		bodyPosition(t, m, "plantedhost", "/HostName")
		bodyPosition(t, m, "2001:db8:8000::17", "/Address")
		out, _ := sanitized(t, in, testKey, "--keep-logs")
		dout := openCapture(t, out)
		_, mac := pair(t, m, din, dout, "02:00:00:A1:B2:C3", "/MACAddress")
		digits := strings.ToUpper(hexDigits(mac))
		if len(digits) != 12 || digits == "020000A1B2C3" {
			t.Fatalf("the system's MAC became %q", mac)
		}
		lower := strings.ToLower(digits)
		got, _ := valueAt(bodyAt(t, dout, mi), "/Oem/Planted/MACs")
		list, _ := got.([]any)
		in8 := macs.([]any)
		if len(list) != 8 {
			t.Fatalf("the manager's MACs became %v", got)
		}
		for n, v := range list {
			s, _ := v.(string)
			o := in8[n].(string)
			if !sameHex(o, s) || !strings.EqualFold(hexDigits(s), digits) || s == o {
				t.Errorf("MACs %d: %q became %q; want the system MAC's pseudonym in that notation and case", n, o, s)
			}
		}
		sys := bodyAt(t, dout, si)
		for ptr, want := range map[string]string{
			"/Oem/Planted/UefiDevicePath":        "PciRoot(0x0)/Pci(0x1C,0x0)/MAC(" + colonPairs(lower) + ",0x1)/IPv4(0.0.0.0)",
			"/Boot/UefiTargetBootSourceOverride": "PciRoot(0x0)/Pci(0x1C,0x0)/MAC(" + digits + ",0x1)",
			"/Oem/Planted/BootOrder/1":           "Boot0003 UEFI PXE IPv4 " + strings.ReplaceAll(colonPairs(digits), ":", "-"),
		} {
			if v, ok := valueAt(sys, ptr); !ok || v != want {
				t.Errorf("%s: %v, want %q", ptr, v, want)
			}
		}
		_, disk := pair(t, m, din, dout, "S-PLANTED-0002", "/SerialNumber")
		want := "PXE IPv4 Netcard NX2 PCI 0000:18:00.0 MAC " + colonPairs(digits) + " Disk " + disk
		if v, _ := valueAt(sys, "/Oem/Planted/BootOptionName"); v != want {
			t.Errorf("BootOptionName %v, want %q", v, want)
		}
		serial := stringAt(t, sys, "/SerialNumber")
		if v := stringAt(t, bodyAt(t, dout, mi), "/FirmwareVersion"); v != "2.1 build "+serial {
			t.Errorf("a firmware version holding the serial became %q; want it swept, the rest kept", v)
		}
		_, host := pair(t, m, din, dout, "plantedhost", "/HostName")
		e := bodyAt(t, dout, lineOf(t, din, eth0))
		short, long := stringAt(t, e, "/Oem/Planted/HostName"), stringAt(t, e, "/Oem/Planted/FQDN")
		_, v6 := pair(t, m, din, dout, "2001:db8:8000::17", "/Address")
		newDER := regenerated(t, stringAt(t, bodyAt(t, dout, lineOf(t, din, certURL)), "/CertificateString")).Raw
		n1, n512 := fingerprintsOf(newDER)
		cp := func(n int) string { return stringAt(t, sys, fmt.Sprintf("/Oem/Planted/Copies/%d", n)) }
		if c, want := cp(0), strings.ToLower(serial)+" at "+strings.ToUpper(host); c != want {
			t.Errorf("copies in lower and upper case became %q, want %q", c, want)
		}
		if c := cp(1); c != "reach "+long+" or "+short {
			t.Errorf("a host inside its own FQDN became %q; want %q", c, "reach "+long+" or "+short)
		}
		if cp(2) != v6 || netip.MustParseAddr(v6).String() != v6 {
			t.Errorf("the expanded IPv6 address became %q, want %s in RFC 5952 form", cp(2), v6)
		}
		for n, want := range []string{n1, strings.ToUpper(colonPairs(n1)), n512, strings.ToUpper(colonPairs(n512))} {
			if c := cp(3 + n); c != want {
				t.Errorf("fingerprint %d became %q, want the regenerated certificate's %q", n, c, want)
			}
		}
		if right, left := cp(7), cp(8); right != "S-PLANTED-0001X" || left != "XS-PLANTED-0001" {
			t.Errorf("serials glued to a letter became %q and %q; want them left alone", right, left)
		}
		for n, at := range []int{0, 1} {
			if !findingIn(reportOf(t, out), dout.Requests[si].Body.File, func(f reportFinding) bool {
				return f.Pointer == fmt.Sprintf("/Oem/<match>/<match>/%d", 7+n) && f.Offset == at && f.Kind == "kept" &&
					f.Matcher == "kept-serial"
			}) {
				t.Errorf("the serial glued in copy %d is not reported kept at offset %d", 7+n, at)
			}
		}
		if c := cp(9); c != serial+"-1" {
			t.Errorf("a serial followed by -1 became %q, want %q", c, serial+"-1")
		}
		if c := cp(10); c != "<"+serial+"> & co" || !bytes.Contains(bodyOf(t, dout, si), []byte(`"<`+serial+`> & co"`)) {
			t.Errorf("a string with <, > and & became %q; want them written as they were", c)
		}
		if c := cp(11); c != v6 {
			t.Errorf("an unpadded expanded IPv6 address became %q, want %s", c, v6)
		}
		sn := stringAt(t, e, "/Oem/Planted/SerialNumber")
		if c, want := cp(12), "/redfish/v1/Systems/"+url.PathEscape(sn); c != want || sn == "SN 7731 Q" {
			t.Errorf("a serial escaped in a path became %q, want %q", c, want)
		}
		if c, want := cp(13), "/redfish/v1/Systems?$filter="+url.QueryEscape(sn); c != want {
			t.Errorf("a serial escaped in a query became %q, want %q", c, want)
		}
		if text := string(bodyOf(t, dout, bi)); text != "bios of "+serial+" at "+host+"\n" {
			t.Errorf("a text body became %q; want the serial and host swept in place", text)
		}
		escapedForms(t)
		overlapping(t)
	})

	t.Run("T-SAN-010", func(t *testing.T) {
		in, _ := everyResidueBuild(t)
		din := openCapture(t, in)
		ci := lineOf(t, din, residueDoc)
		for _, r := range residues {
			if v, _ := valueAt(bodyAt(t, din, ci), "/"+r.member); v != r.value {
				t.Fatalf("the input's residue document holds %v at /%s, want %q", v, r.member, r.value)
			}
		}
		if len(header(din.Requests[ci].RespHeaders, "X-Residue")) != 1 {
			t.Fatal("the residue document has no X-Residue header")
		}
		deny := writeTemp(t, "deny.txt", denyWord+"\n")
		out, r := sanitized(t, in, testKey, "--denylist", deny)
		if r.code != 1 {
			t.Errorf("exited %d, want 1", r.code)
		}
		report := reportOf(t, out)
		// Each place's offsets, nil where the matched text's offset is not pinned.
		whole := []int{0}
		want := map[[2]string][]int{}
		for _, file := range bodiesHolding(t, out, residueMark) {
			for _, res := range residues {
				want[[2]string{file, "/" + res.member}] = whole
			}
			want[[2]string{file, "/MessageId"}] = []int{len("seen at ")}
			want[[2]string{file, "/PCIeDevices/Members/1"}] = whole
			want[[2]string{file, "/Drives/<match>"}] = whole
			want[[2]string{file, "/IndicatorLED"}] = whole
			want[[2]string{file, "/NetworkAdapters/@odata.id"}] = nil
			want[[2]string{file, "/DisplayOrder"}] = []int{0, len("0E:11:22:33:44:64 and ")}
		}
		dout := openCapture(t, out)
		added := -1
		for n, l := range dout.Links {
			if strings.Contains(l.Raw, "0E-11-22-33-44-72") {
				added = n
				want[[2]string{"links.jsonl", fmt.Sprintf("/%d/raw", n)}] = nil
				want[[2]string{"links.jsonl", fmt.Sprintf("/%d/key", n)}] = nil
			}
		}
		for n, req := range dout.Requests {
			for k, h := range req.RespHeaders {
				if h[0] == "X-Residue" {
					want[[2]string{"requests.jsonl", fmt.Sprintf("/%d/respHeaders/%d/1", n, k)}] = whole
				}
			}
			// Capture's crawl follows the residue link, so its request names the residue too.
			if strings.Contains(req.URL, "0E-11-22-33-44-72") {
				want[[2]string{"requests.jsonl", fmt.Sprintf("/%d/url", n)}] = nil
			}
		}
		want[[2]string{"capture.json", "/note"}] = nil
		places := 0
		for _, offsets := range want {
			places += max(1, len(offsets))
		}
		// What the fixture is reported for with nothing planted: its bodies that are not JSON and the originals its
		// member names keep.
		type place struct {
			file, pointer string
			offset        int
			matcher       string
		}
		// The residues add resources, which move the bodies capture's crawl reads after them to later files, so a body's
		// own finding is known by its place in the body alone.
		bodyFile := func(file string) string {
			if strings.HasPrefix(file, "bodies/") {
				return "bodies/"
			}
			return file
		}
		own := map[place]int{}
		for _, f := range pinned(t) {
			own[place{bodyFile(f.File), f.Pointer, f.Offset, f.Matcher}]++
		}
		got := map[[2]string][]int{}
		matched := 0
		for _, f := range report.Findings {
			if k := (place{bodyFile(f.File), unshifted(f.File, f.Pointer, added), f.Offset, f.Matcher}); own[k] > 0 {
				own[k]--
				matched++
				continue
			}
			k := [2]string{f.File, f.Pointer}
			got[k] = append(got[k], f.Offset)
			offsets, ok := want[k]
			switch {
			case !ok:
				t.Errorf("a finding nothing planted: %+v", f)
			case f.Kind != "scan" || f.Matcher == "" || f.Waived:
				t.Errorf("finding %+v; want an unwaived scan finding naming its matcher", f)
			case offsets != nil && !slices.Contains(offsets, f.Offset):
				t.Errorf("finding %+v; want it at an offset of %v", f, offsets)
			case f.SHA256 != wantPlaceSum(f.File, f.Pointer, f.Offset, f.Matcher, f.Kind):
				t.Errorf("finding %+v; want the hash of its place", f)
			}
		}
		for k, offsets := range want {
			if slices.Sort(got[k]); len(got[k]) == 0 || offsets != nil && !slices.Equal(got[k], offsets) {
				t.Errorf("%s %s: reported at offsets %v, want %v", k[0], k[1], got[k], offsets)
			}
		}
		if left := len(pinned(t)) - matched; left != 0 || len(report.Findings) != places+matched {
			t.Errorf("%d findings for %d places; one match twice in a string is two findings, told apart by offset",
				len(report.Findings), places)
		}
		if f, ok := findingAt(report, managerFile(t, out), "/FirmwareVersion"); ok {
			t.Errorf("a firmware version, which the keep class covers, was reported: %+v", f)
		}
		plain, _ := sanitized(t, in, testKey)
		if f, ok := findingAt(reportOf(t, plain), bodyHolding(t, plain, residueMark), "/"+residues[6].member); ok {
			t.Errorf("with no denylist, the word was reported: %+v", f)
		}
		scanShapes(t)
		numberWords(t)
		ownFindingsShape(t)
	})

	t.Run("T-SAN-011", func(t *testing.T) {
		in, _ := everyResidueBuild(t)
		deny := writeTemp(t, "deny.txt", denyWord+"\n")
		first, _ := sanitized(t, in, testKey, "--denylist", deny)
		var all []waiverLine
		for _, f := range reportOf(t, first).Findings {
			all = append(all, waiverFor(f, "test residue"))
		}
		if len(all) < len(residues) {
			t.Fatalf("%d findings to waive", len(all))
		}
		out, r := sanitized(t, in, testKey, "--denylist", deny, "--waivers", writeTemp(t, "waivers.jsonl", waivers(all...)))
		if r.code != 0 {
			t.Errorf("every finding waived: exited %d, want 0 (stderr %q)", r.code, r.stderr)
		}
		report := reportOf(t, out)
		if len(report.Findings) != len(all) {
			t.Errorf("%d findings, want the %d waived", len(report.Findings), len(all))
		}
		for _, f := range report.Findings {
			if !f.Waived {
				t.Errorf("finding %+v left unwaived", f)
			}
		}
		if len(report.UnusedWaivers) != 0 {
			t.Errorf("waivers reported unused: %+v", report.UnusedWaivers)
		}
	})

	t.Run("T-SAN-012", func(t *testing.T) {
		in, _ := bareBuild(t)
		din := openCapture(t, in)
		entries, suffixes := 0, map[string]bool{}
		for _, r := range din.Requests {
			if entryURL.MatchString(r.URL) {
				entries++
				_, rest, _ := strings.Cut(r.URL, "/LogServices/")
				suffixes[rest] = true
			}
		}
		if entries < 2 {
			t.Fatalf("the fixture has %d log entry lines", entries)
		}
		out, _ := sanitized(t, in, testKey)
		dout := openCapture(t, out)
		if len(dout.Requests) != len(din.Requests)-entries {
			t.Errorf("the output has %d lines; want the input's %d less the %d log entries", len(dout.Requests),
				len(din.Requests), entries)
		}
		dropped := map[string]bool{}
		for _, d := range reportOf(t, out).Drops {
			if _, rest, ok := strings.Cut(d.URL, "/LogServices/"); ok && entryURL.MatchString(d.URL) {
				dropped[rest] = true
			} else {
				t.Errorf("a drop that is not a log entry: %q", d.URL)
			}
		}
		if !maps.Equal(dropped, suffixes) || len(reportOf(t, out).Drops) != len(suffixes) {
			t.Errorf("drops %v; want each log entry once, %v", dropped, suffixes)
		}
		for n, l := range dout.Links {
			if entryURL.MatchString(l.From) || entryURL.MatchString(l.Key) {
				t.Errorf("link %d still names the dropped %s", n+1, l.Key)
			}
		}
		for n, v := range dout.Volatile.Resources {
			if entryURL.MatchString(v.URL) {
				t.Errorf("volatile.json resource %d still names the dropped %s", n, v.URL)
			}
		}
		if bad := unresolved(t, dout); len(bad) > 0 {
			t.Errorf("links that no longer resolve: %v", bad)
		}
		kept, _ := sanitized(t, in, testKey, "--keep-logs")
		if d := openCapture(t, kept); len(d.Requests) != len(din.Requests) || len(reportOf(t, kept).Drops) != 0 {
			t.Errorf("logs kept: %d lines and drops %v; want every line, no drop", len(d.Requests), reportOf(t, kept).Drops)
		}
		entriesByType(t)
		untypedEntries(t)
	})
}

// withEveryResidue is the default set with the residues, and more in every place a capture directory can hold
// them: inside a string, in a nested array, as a member name, under a name holding / and ~, in a link, in a
// header and in the operator note. Those in a body sit in the residue document, which is verbatim.
func withEveryResidue() *fixtures.Plant {
	const chassis = residueDoc
	p := withResidues(planted())
	p.Edits = append(p.Edits,
		fixtures.Add{Path: chassis, Member: "MessageId", JSON: `"seen at 0E:11:22:33:44:58 today"`},
		fixtures.Add{Path: chassis, Member: "PCIeDevices", JSON: `{"Members": ["a", "198.18.7.10"]}`},
		fixtures.Add{Path: chassis, Member: "Drives", JSON: `{"0E:11:22:33:44:59": true}`},
		fixtures.Add{Path: chassis, Member: "IndicatorLED", JSON: `"6c1b0a3e-1f2d-4c5b-9a8e-7d6c5b4a3f30"`},
		fixtures.Add{Path: chassis, Member: "NetworkAdapters", JSON: `{"@odata.id": "` + chassis + `/Extra/0E-11-22-33-44-72"}`},
		fixtures.Add{Path: chassis, Member: "DisplayOrder", JSON: `"0E:11:22:33:44:64 and 0E:11:22:33:44:64"`},
		fixtures.Header{Path: chassis, Name: "X-Residue", Values: []string{"0E:11:22:33:44:71"}})
	p.Note = "crawl of plantedhost 198.18.7.11"
	return p
}

// bodyHolding is the first output body with member at its top level.
func bodyHolding(t *testing.T, out, member string) string {
	t.Helper()
	return bodiesHolding(t, out, member)[0]
}

// managerFile is the output body of the manager, whose path holds no identifier.
func managerFile(t *testing.T, out string) string {
	t.Helper()
	d := openCapture(t, out)
	return d.Requests[lineOf(t, d, managerURL)].Body.File
}

// unlookable is a key in a directory so deep that its .git, were there one, is a path no system call takes: a
// directory that cannot be told from a work tree. The key's own path still fits. The limit is probed, not assumed,
// and the temporary directory is resolved first, as the key's path is when it is read.
func unlookable(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	tooLong := func(p string) bool { _, err := os.Lstat(p); return errors.Is(err, syscall.ENAMETOOLONG) }
	for range 1000 {
		for n := 199; n > 0; n-- {
			next := filepath.Join(dir, strings.Repeat("d", n))
			if tooLong(filepath.Join(next, "k")) {
				continue
			}
			if err := os.Mkdir(next, 0o700); err != nil {
				t.Fatal(err)
			}
			dir = next
			if tooLong(filepath.Join(dir, ".git")) {
				return writtenFile(t, filepath.Join(dir, "k"), testKey)
			}
			break
		}
	}
	t.Fatal("no directory was found whose .git cannot be looked at and whose key can be written")
	return ""
}

func writtenFile(t *testing.T, p string, data []byte) string {
	t.Helper()
	if err := os.WriteFile(p, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// An e-mail-shaped device-tree node is no address under a bus label or a device-tree path, one whose nodes hold a
// bus or a unit address; after a lone slash or a file's path it is an address, and reported.
func TestDeviceTreeNode(t *testing.T) {
	msg := logBody("probe of /ahb/apb/rvbus@1e7a3000.ahbc failed", "bound /soc/rvn@1e6e0000/rvkid@1e7a4000.rvc",
		"gpio node rvmux@1e78a000.gpio")
	out, report, r, v := checked(t, small(t, nil, jsonAt(logEntry, msg)), "--keep-logs")
	if got := scanned(report, fileOf(t, out, logEntry), "email"); len(got) > 0 || r.code != 0 || v.code != 0 {
		t.Errorf("nodes: sanitize %d with %+v, verify %d; want none", r.code, got, v.code)
	}
	nmsg := logBody("mail /rvbob@deadbeef.com now", "/var/rvbob@12345678.internal")
	nout, nreport, _, nv := checked(t, small(t, nil, jsonAt(logEntry, nmsg)), "--keep-logs")
	if got := scanned(nreport, fileOf(t, nout, logEntry), "email"); len(got) != 2 || nv.code != 1 {
		t.Errorf("addresses after a slash: %+v, verify %d; want two email findings", got, nv.code)
	}
}

// A body that is not text gets its own notice, apart from text that is not JSON.
func TestNotTextNotice(t *testing.T) {
	bin := served{sys + "/bin", "\x1f\x8b\x08\x00\xff\xfe binary", [][2]string{{"Content-Type", "application/octet-stream"}}}
	page := served{sys + "/page", "<html><body>a page of text that is long enough to be no error page at all, " +
		"so it is swept as text and noticed</body></html>", [][2]string{{"Content-Type", "text/html"}}}
	out, _ := sanitized(t, small(t, nil, bin, page), testKey)
	report := reportOf(t, out)
	for u, want := range map[string]string{bin.url: "the body is not text: swept as its bytes",
		page.url: "the body is not JSON: swept as text"} {
		if !findingIn(report, fileOf(t, out, u), func(f reportFinding) bool {
			return f.Kind == "notice" && f.Matcher == "not-json" && f.Context == want
		}) {
			t.Errorf("%s: %+v; want the notice %q", u, report.Findings, want)
		}
	}
}

// capture.json's note is an operator's free text: swept, and listed for review whenever it holds anything.
func TestNoteReviewed(t *testing.T) {
	for note, want := range map[string]bool{"racked by the night shift": true, "": false} {
		in := small(t, func(c *capdir.Capture) { c.Note = note }, jsonAt(sys, `{"Name": "clean"}`))
		out, _ := sanitized(t, in, testKey)
		if got := slices.Contains(reportOf(t, out).Review, reviewLine{"capture.json", "/note"}); got != want {
			t.Errorf("a note of %q listed for review: %v, want %v", note, got, want)
		}
	}
}

// capture.json's states are the operator's ids of lower-case words: they come out as they went in, and are not listed
// for review, so that a tagged capture still holds its roost's tags once sanitized. One shaped as an identifier is scanned
// as every member is.
func TestStatesCarried(t *testing.T) {
	const uuidLike = "a1b2c3d4-e5f6-7890-abcd-ef1234567890"
	for _, c := range []struct {
		states []string
		code   int
	}{
		{nil, 0},
		{[]string{"psu2-pulled"}, 0},
		{[]string{"fan3-failed", "a1-b2-c3", "ipmi-10"}, 0},
		{[]string{uuidLike}, 1},
	} {
		in := small(t, func(cp *capdir.Capture) { cp.States = c.states }, jsonAt(sys, `{"Name": "clean"}`))
		out, r := sanitized(t, in, testKey)
		if r.code != c.code {
			t.Errorf("states %q: exit %d, want %d (stderr %q)", c.states, r.code, c.code, r.stderr)
		}
		d, err := capdir.Open(out)
		if err != nil {
			t.Fatalf("states %q: the output does not read: %v (exit %d)", c.states, err, r.code)
		}
		if !slices.Equal(d.Capture.States, c.states) {
			t.Errorf("states %q came out as %q", c.states, d.Capture.States)
		}
		d.Close()
		for _, line := range reportOf(t, out).Review {
			if line.File == "capture.json" && strings.HasPrefix(line.Pointer, "/states") {
				t.Errorf("states %q listed for review at %+v", c.states, line)
			}
		}
	}
}

// A state that holds a value the capture's bodies hold would come out rewritten, no longer the state the roost tags: it is
// refused in words that do not quote it, and nothing is written.
func TestStateOfAValueRefused(t *testing.T) {
	for _, c := range []struct{ state, member string }{
		{"aa-bb-cc-dd-ee-ff", "MACAddress"},
		{"node-a12", "HostName"},
		{"a1b2c3d4-e5f6-7890-abcd-ef1234567890", "UUID"},
	} {
		in := small(t, func(cp *capdir.Capture) { cp.States = []string{"psu2-pulled", c.state} },
			jsonAt(sys, `{"Name": "x", "`+c.member+`": "`+c.state+`"}`))
		r := runSanitize(t, "--in", in, "--out", filepath.Join(t.TempDir(), "out"), "--key", keyFile(t, testKey))
		if r.code != 2 || strings.Contains(r.text(), c.state) {
			t.Errorf("a state of the %s: exit %d, stderr %q; want 2, in words that do not quote it", c.member, r.code, r.stderr)
		}
	}
}

// capture.json's unit is the operator's label: it comes out as it went in and is not listed for review, so that a tagged
// capture still agrees with its roost's entry once sanitized. One shaped as an identifier is scanned as every member is.
func TestUnitCarried(t *testing.T) {
	for _, c := range []struct {
		unit string
		code int
	}{
		{"", 0},
		{"u1", 0},
		{"rack-4-slot-2", 0},
		{"a1b2c3d4e5f67890abcdef1234567890", 1},
	} {
		in := small(t, func(cp *capdir.Capture) { cp.Unit = c.unit }, jsonAt(sys, `{"Name": "clean"}`))
		out, r := sanitized(t, in, testKey)
		if r.code != c.code {
			t.Errorf("unit %q: exit %d, want %d (stderr %q)", c.unit, r.code, c.code, r.stderr)
		}
		d, err := capdir.Open(out)
		if err != nil {
			t.Fatalf("unit %q: the output does not read: %v (exit %d)", c.unit, err, r.code)
		}
		if d.Capture.Unit != c.unit {
			t.Errorf("unit %q came out as %q", c.unit, d.Capture.Unit)
		}
		d.Close()
		for _, line := range reportOf(t, out).Review {
			if line.File == "capture.json" && strings.HasPrefix(line.Pointer, "/unit") {
				t.Errorf("unit %q listed for review at %+v", c.unit, line)
			}
		}
	}
}

// A unit that holds a value the capture's bodies hold would come out rewritten, no longer the unit the roost tags: it is
// refused in words that do not quote it, and nothing is written.
func TestUnitOfAValueRefused(t *testing.T) {
	for _, c := range []struct{ unit, member string }{
		{"aa-bb-cc-dd-ee-ff", "MACAddress"},
		{"node-a12", "HostName"},
		{"a1b2c3d4e5f67890abcdef1234567890", "SerialNumber"},
	} {
		in := small(t, func(cp *capdir.Capture) { cp.Unit = c.unit },
			jsonAt(sys, `{"Name": "x", "`+c.member+`": "`+c.unit+`"}`))
		out := filepath.Join(t.TempDir(), "out")
		r := runSanitize(t, "--in", in, "--out", out, "--key", keyFile(t, testKey))
		if r.code != 2 || strings.Contains(r.text(), c.unit) {
			t.Errorf("a unit of the %s: exit %d, stderr %q; want 2, in words that do not quote it", c.member, r.code, r.stderr)
		}
		if _, err := os.Stat(out); err == nil {
			t.Errorf("a unit of the %s: a refused run left an output", c.member)
		}
	}
}

// A dotted quad a version member holds is a version wherever it stands, so it is kept; where it stands outside a
// version member it may be an address after all, so that place is listed for review. The version member itself is
// not listed, and a version that appears nowhere else lists nothing.
func TestVersionQuadReviewed(t *testing.T) {
	const quad = "10.20.30.40"
	for _, c := range []struct {
		name, note string
		listed     bool
	}{{"elsewhere too", "reach " + quad, true}, {"in its member alone", "reach the host", false}} {
		t.Run(c.name, func(t *testing.T) {
			in := small(t, nil, jsonAt(sys, classify("BiosVersion", quad, "Description", c.note)))
			out, r := sanitized(t, in, testKey)
			doc := decoded(t, bodyFor(t, out, sys))
			if stringAt(t, doc, "/BiosVersion") != quad || stringAt(t, doc, "/Description") != c.note {
				t.Errorf("the version or the note changed: %s (exit %d)", bodyFor(t, out, sys), r.code)
			}
			review := reportOf(t, out).Review
			file := fileOf(t, out, sys)
			if got := slices.Contains(review, reviewLine{file, "/Description"}); got != c.listed {
				t.Errorf("the note listed for review: %v, want %v (%+v)", got, c.listed, review)
			}
			if slices.Contains(review, reviewLine{file, "/BiosVersion"}) {
				t.Errorf("the version member itself is listed for review")
			}
		})
	}
}
