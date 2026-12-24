// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"bytes"
	"compress/gzip"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/asn1"
	"encoding/base64"
	"encoding/hex"
	"encoding/json/v2"
	"encoding/pem"
	"fmt"
	"io/fs"
	"maps"
	"math/big"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/internal/marker"
)

// served is one response a small capture holds.
type served struct {
	url, body string
	headers   [][2]string
}

func jsonAt(url, body string) served {
	return served{url, body, [][2]string{{"Content-Type", "application/json"}}}
}

const sys = "/redfish/v1/Systems/1"

// shapeSchema is a verbatim document, a schema, not on the pinned list, where the scan reports the shapes it
// finds rather than their being collected.
const shapeSchema = "/redfish/v1/Schemas/RvShapes.v1_0_0.json"

// small writes a capture directory of the responses given, one request each, its capture.json as edit leaves it.
func small(t testing.TB, edit func(*capdir.Capture), rs ...served) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "capture")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	c := capdir.Capture{Tool: marker.Fixtures.Name(), Start: now, End: now, Target: "https://bmc.small.example",
		Role: "bmc", Logout: "none", Pass2: "none", Stop: "complete"}
	if edit != nil {
		edit(&c)
	}
	w, err := capdir.Create(dir, marker.Fixtures, c)
	if err != nil {
		t.Fatal(err)
	}
	for i, r := range rs {
		req := capdir.Request{Seq: i + 1, Phase: "crawl", Method: "GET", URL: r.url, Status: 200, Reason: "OK",
			ReqHeaders: [][2]string{}, RespHeaders: r.headers}
		if req.Body, err = w.Body(req.Seq, r.headers, strings.NewReader(r.body)); err != nil {
			t.Fatal(err)
		}
		if err := w.Add(req); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(c); err != nil {
		t.Fatal(err)
	}
	return dir
}

// remaining are the needles found, case aside, in the output's files, their names, the report and what the run
// printed.
func remaining(t *testing.T, out string, r ran, needles ...string) []string {
	t.Helper()
	all := withReport(t, out)
	var b strings.Builder
	for name, data := range all {
		b.WriteString(name + "\n")
		for _, s := range texts(data) {
			b.WriteString(s + "\n")
		}
	}
	b.WriteString(r.stdout + r.stderr)
	text := strings.ToLower(b.String())
	var left []string
	for _, n := range needles {
		if strings.Contains(text, strings.ToLower(n)) {
			left = append(left, n)
		}
	}
	return left
}

// bodyFor is the output body of the line whose URL is url.
func bodyFor(t *testing.T, out, url string) []byte {
	t.Helper()
	d := openCapture(t, out)
	return bodyOf(t, d, lineOf(t, d, url))
}

func findingIn(r wantReport, file string, match func(reportFinding) bool) bool {
	return slices.ContainsFunc(r.Findings, func(f reportFinding) bool { return f.File == file && match(f) })
}

// fixedCert is a self-signed certificate for subject and dns, the same bytes on every run: its Ed25519 key comes
// from them and its signature is deterministic, so no run meets a line the others do not.
func fixedCert(t *testing.T, subject pkix.Name, dns ...string) string {
	t.Helper()
	seed := sha256.Sum256([]byte(subject.String() + "\x00" + strings.Join(dns, "\x00")))
	k := ed25519.NewKeyFromSeed(seed[:])
	tpl := &x509.Certificate{SerialNumber: big.NewInt(77), Subject: subject, NotBefore: now, NotAfter: now.Add(time.Hour),
		DNSNames: dns}
	der, err := x509.CreateCertificate(nil, tpl, tpl, k.Public(), k)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
}

func quoted(s string) string { return strconv.Quote(s) }

// classify is a JSON body naming each value once in a classified property, so the run collects them.
func classify(pairs ...string) string {
	var members []string
	for i := 0; i+1 < len(pairs); i += 2 {
		members = append(members, quoted(pairs[i])+":"+quoted(pairs[i+1]))
	}
	return "{" + strings.Join(members, ",") + "}"
}

// bodiesAndValues sweeps bodies that are not JSON, values that are not UTF-8 and letters beyond ASCII.
func bodiesAndValues(t *testing.T) {
	t.Run("a body that is not JSON is swept as text and reported; a gzip body decoding to no JSON is left whole and reported",
		func(t *testing.T) {
			const serial, host = "RVSERIAL0001", "rvhostname1"
			known := classify("SerialNumber", serial, "HostName", host)
			text := "serial " + serial + " on " + host
			var gz bytes.Buffer
			zw := gzip.NewWriter(&gz)
			if _, err := zw.Write([]byte(strings.Repeat("opaque ", 64))); err != nil || zw.Close() != nil {
				t.Fatal(err)
			}
			deep := strings.Repeat("[", 100) + quoted(text) + strings.Repeat("]", 100)
			bodies := map[string]string{sys + "/bom": "\xef\xbb\xbf" + text,
				sys + "/nul": `{"Note": "` + text + `"}` + "\x00", sys + "/cut": `{"Note": "` + text + `"`,
				sys + "/deep": deep, sys + "/trail": `{"Note": "` + text + `"} trailing`, sys + "/plain": text}
			rs := []served{jsonAt(sys, known), jsonAt(sys+"/clean", `{"Note": "nothing here"}`),
				{sys + "/gz", gz.String(), [][2]string{{"Content-Type", "application/json"}, {"Content-Encoding", "gzip"}}},
				{sys + "/empty", "", [][2]string{{"Content-Type", "text/plain"}}}}
			for _, u := range slices.Sorted(maps.Keys(bodies)) {
				rs = append(rs, jsonAt(u, bodies[u]))
			}
			in := small(t, nil, rs...)
			out, r := sanitized(t, in, testKey)
			if r.code != 1 {
				t.Errorf("exited %d, want 1 for the bodies that are not JSON", r.code)
			}
			if left := remaining(t, out, r, serial, host); len(left) > 0 {
				t.Errorf("%q remain", left)
			}
			d, report := openCapture(t, out), reportOf(t, out)
			for u := range bodies {
				i := lineOf(t, d, u)
				file := d.Requests[i].Body.File
				if !findingIn(report, file, func(f reportFinding) bool { return f.Pointer == "" && f.Kind == "notice" }) {
					t.Errorf("%s, not JSON, is not reported as a whole", u)
				}
			}
			gi := lineOf(t, d, sys+"/gz")
			if !bytes.Equal(bodyOf(t, d, gi), gz.Bytes()) {
				t.Error("the encoded body was changed")
			}
			// It is decoded, found to be no JSON, and swept as text; nothing changed, so it keeps its bytes.
			notice := func(f reportFinding) bool { return f.Pointer == "" && f.Kind == "notice" && f.Matcher == "not-json" }
			if !findingIn(report, d.Requests[gi].Body.File, notice) {
				t.Error("the gzip body that decodes to no JSON has no not-json notice")
			}
			for _, u := range []string{sys + "/clean", sys + "/empty", sys} {
				file := d.Requests[lineOf(t, d, u)].Body.File
				if findingIn(report, file, func(reportFinding) bool { return true }) {
					t.Errorf("%s, clean JSON or empty, is reported", u)
				}
			}
		})
	t.Run("a value that is not UTF-8 is collected and swept as its bytes", func(t *testing.T) {
		body := "{\"SerialNumber\": \"RVFRU\xff1234\", \"AssetTag\": \"RVTAG\\ud800 5678\"," +
			" \"Note\": \"x RVFRU\xff1234 y, RVTAG\\ud800 5678 and RVFRU\xfe1234\"}"
		out, r := sanitized(t, small(t, nil, jsonAt(sys, body)), testKey)
		got := string(bodyFor(t, out, sys))
		if left := remaining(t, out, r, "RVTAG"); len(left) > 0 || strings.Contains(got, "RVFRU\xff") {
			t.Errorf("%q remain: %q", left, got)
		}
		if !strings.Contains(got, "RVFRU\xfe1234") {
			t.Errorf("a value one byte from the original was swept: %q", got)
		}
	})
	t.Run("letters beyond ASCII are replaced by ASCII letters of their case; a value under the floor is kept",
		func(t *testing.T) {
			body := `{"AssetTag": "Москва-ЦОД-7", "SerialNumber": "Франкфурт-зал-1234", "PartNumber": "ЦО",` +
				` "Oem": {"Note": "rack Москва-ЦОД-7 and Франкфурт-зал-1234"}, "Location": {"Placement": {"Row": "ЦО"}}}`
			out, r := sanitized(t, small(t, nil, jsonAt(sys, body)), testKey)
			if left := remaining(t, out, r, "Москва", "Франкфурт"); len(left) > 0 {
				t.Errorf("%q remain", left)
			}
			doc := decoded(t, bodyFor(t, out, sys))
			tag := stringAt(t, doc, "/AssetTag")
			if !regexp.MustCompile(`^[A-Z][a-z]{5}-[A-Z]{3}-[0-9]$`).MatchString(tag) {
				t.Errorf("the asset tag became %q; want ASCII capitals and a digit in its shape", tag)
			}
			sn := stringAt(t, doc, "/SerialNumber")
			if !regexp.MustCompile(`^[A-Z][a-z]{8}-[a-z]{3}-[0-9]{4}$`).MatchString(sn) {
				t.Errorf("the serial became %q; want ASCII letters of each letter's case", sn)
			}
			if row := stringAt(t, doc, "/Location/Placement/Row"); row != "ЦО" {
				t.Errorf("a value of two letters became %q, want it kept", row)
			}
		})
}

// memberNamesKept holds that member names and the schema's path segments stay as they are.
func memberNamesKept(t *testing.T) {
	t.Run("a value equal to a member name leaves every member name; a serial leaves no path segment", func(t *testing.T) {
		root := `{"@odata.id": "/redfish/v1", "@odata.type": "#ServiceRoot.v1_5_0.ServiceRoot", "Systems": {"@odata.id":` +
			` "/redfish/v1/Systems"}}`
		coll := `{"@odata.id": "/redfish/v1/Systems", "Members": [{"@odata.id": "/redfish/v1/Systems/1"}]}`
		system := `{"@odata.id": "/redfish/v1/Systems/1", "@odata.type": "#ComputerSystem.v1_29_0.ComputerSystem",` +
			` "SerialNumber": "Systems", "HostName": "rvhost-a1", "Bios": {"@odata.id": "/redfish/v1/Systems/1/Bios"},` +
			` "Description": "Systems run here", "Oem": {"rvhost-a1": {"Count": 1}, "RVSER12345": {"@odata.id":` +
			` "/redfish/v1/Systems/1/Oem/RVSER12345"}}, "AssetTag": "RVSER12345"}`
		in := small(t, nil, jsonAt("/redfish/v1", root), jsonAt("/redfish/v1/Systems", coll), jsonAt(sys, system))
		out, r := sanitized(t, in, testKey)
		if r.code != 1 {
			t.Errorf("exited %d, want 1 for the originals kept in names", r.code)
		}
		d := openCapture(t, out)
		doc := bodyAt(t, d, 2)
		sn := stringAt(t, doc, "/SerialNumber")
		if sn == "Systems" || !sameShape("Systems", sn) {
			t.Errorf("the serial in its own property became %q", sn)
		}
		// A serial equal to a vocabulary name is a word: the schema's path segments and free text keep it.
		for i, want := range []string{"/redfish/v1", "/redfish/v1/Systems", "/redfish/v1/Systems/1"} {
			if d.Requests[i].URL != want {
				t.Errorf("line %d: url %q, want %q", i, d.Requests[i].URL, want)
			}
		}
		if desc := stringAt(t, doc, "/Description"); desc != "Systems run here" {
			t.Errorf("the serial word in free text became %q", desc)
		}
		if _, ok := valueAt(bodyAt(t, d, 0), "/Systems/@odata.id"); !ok {
			t.Error("the member name equal to the serial was rewritten")
		}
		if _, ok := valueAt(doc, "/Oem/rvhost-a1/Count"); !ok {
			t.Error("a member name was rewritten")
		}
		if id := stringAt(t, doc, "/Oem/RVSER12345/@odata.id"); strings.Contains(id, "RVSER12345") {
			t.Errorf("a path segment equal to an OEM member name was kept: %q", id)
		}
		report := reportOf(t, out)
		file := d.Requests[2].Body.File
		for _, f := range []func(reportFinding) bool{
			func(f reportFinding) bool {
				return f.Pointer == "/Oem/<match>" && f.Kind == "kept" && f.Matcher == "kept-name"
			},
			func(f reportFinding) bool {
				return f.Pointer == "/Oem/<match>" && f.Kind == "kept" && f.Matcher == "kept-serial"
			},
		} {
			if !findingIn(report, file, f) {
				t.Errorf("a kept member name is not reported: %+v", report.Findings)
			}
		}
		if bad := unresolved(t, d); len(bad) > 0 {
			t.Errorf("links that no longer resolve: %v", bad)
		}
	})
}

// verbatimOriginals holds that an original in a verbatim document is replaced there, the rest kept.
func verbatimOriginals(t *testing.T) {
	t.Run("an original in a verbatim document is replaced there, the rest of the document kept", func(t *testing.T) {
		registry := `{"Location": [{"Uri": "https://rvbmchost/redfish/v1/Registries/Base.json"}],` +
			` "Oem": {"sn": "RVSER99887"}}`
		metadata := `<edmx host="rvbmchost" sn="RVSER99887"/>`
		plain := `{"Location": [{"Uri": "/redfish/v1/Registries/Other.json"}]}`
		in := small(t, nil, jsonAt(sys, classify("HostName", "rvbmchost", "SerialNumber", "RVSER99887")),
			jsonAt("/redfish/v1/Registries/Base", registry), jsonAt("/redfish/v1/Registries/Other", plain),
			served{"/redfish/v1/$metadata", metadata, [][2]string{{"Content-Type", "application/xml"}}})
		out, _ := sanitized(t, in, testKey)
		d, report := openCapture(t, out), reportOf(t, out)
		classed := decoded(t, bodyFor(t, out, sys))
		host, serial := stringAt(t, classed, "/HostName"), stringAt(t, classed, "/SerialNumber")
		for url, body := range map[string]string{"/redfish/v1/Registries/Base": registry, "/redfish/v1/$metadata": metadata} {
			i := lineOf(t, d, url)
			want := strings.ReplaceAll(strings.ReplaceAll(body, "rvbmchost", host), "RVSER99887", serial)
			if got := string(bodyOf(t, d, i)); got != want || host == "rvbmchost" || serial == "RVSER99887" {
				t.Errorf("%s became %q, want %q", url, got, want)
			}
			if findingIn(report, d.Requests[i].Body.File, func(reportFinding) bool { return true }) {
				t.Errorf("%s, its originals replaced, is reported", url)
			}
		}
		if f := d.Requests[lineOf(t, d, "/redfish/v1/Registries/Other")].Body.File; findingIn(report, f,
			func(reportFinding) bool { return true }) {
			t.Error("a verbatim document with no original is reported")
		}
	})
}

// classRows holds the class rows the hostile inputs reach: certificates, name parts, secrets, addresses and caps.
func classRows(t *testing.T) {
	t.Run("a certificate's subject and issuer members and its names are collected", func(t *testing.T) {
		cert := fixedCert(t, pkix.Name{CommonName: "rvbmc-rack12.corp.rvacme.example",
			Organization: []string{"Rvacme Holdings"}, Locality: []string{"Rvtown"}, Country: []string{"US"}},
			"rvsan.corp.rvacme.example")
		body := `{"@odata.type": "#Certificate.v1_5_0.Certificate", "CertificateString": ` + quoted(cert) +
			`, "Subject": {"CommonName": "rvbmc-rack12.corp.rvacme.example", "Organization": "Rvacme Holdings",` +
			` "City": "Rvtown", "State": "Rvstate", "Country": "US"}, "Issuer": {"Organization": "Rvissuer Org",` +
			` "Country": "US"}, "Status": {"State": "Enabled"}}`
		note := `{"Description": "served by rvbmc-rack12 at rvsan.corp.rvacme.example for Rvacme Holdings in Rvtown,` +
			` Rvstate; by Rvissuer Org", "Enabled": "Enabled"}`
		in := small(t, nil, jsonAt("/redfish/v1/Managers/1/Certificates/1", body), jsonAt(sys, note))
		out, r := sanitized(t, in, testKey)
		if left := remaining(t, out, r, "rvbmc-rack12", "rvacme", "Rvtown", "rvsan", "Rvstate", "Rvissuer"); len(left) > 0 {
			t.Errorf("%q remain", left)
		}
		doc := decoded(t, bodyFor(t, out, "/redfish/v1/Managers/1/Certificates/1"))
		if stringAt(t, doc, "/Subject/Country") != "US" || stringAt(t, doc, "/Status/State") != "Enabled" {
			t.Error("a country or a status, which are no identifiers, changed")
		}
	})
	t.Run("a name's first label, parent domains and an e-mail's parts are swept consistently, never a top-level domain",
		func(t *testing.T) {
			body := `{"FQDN": "rvbmc-r12.corp.rvacme.example", "EmailAddress": "rvjoe@mail.rvacme.example",` +
				` "Description": "Manager rvbmc-r12 of corp.rvacme.example and rvacme.example; mail rvjoe at` +
				` mail.rvacme.example; an example"}`
			out, r := sanitized(t, small(t, nil, jsonAt(sys, body)), testKey)
			if left := remaining(t, out, r, "rvbmc-r12", "rvacme", "rvjoe"); len(left) > 0 {
				t.Errorf("%q remain", left)
			}
			doc := decoded(t, bodyFor(t, out, sys))
			fqdn, desc := stringAt(t, doc, "/FQDN"), stringAt(t, doc, "/Description")
			label, rest, _ := strings.Cut(fqdn, ".")
			if !fqdnForm.MatchString(fqdn) || !strings.Contains(desc, "Manager "+label+" of "+rest) {
				t.Errorf("the name %q and its parts in %q do not agree", fqdn, desc)
			}
			if !strings.HasSuffix(desc, "an example") {
				t.Errorf("a top-level domain was swept: %q", desc)
			}
		})
	t.Run("a secret is redacted whatever its length, an account under the floor or a placeholder kept", func(t *testing.T) {
		body := `{"A": {"Password": "admin"}, "B": {"Password": "a1!"}, "C": {"CommunityString": "N/A"},` +
			` "D": {"UserName": "Administrator"}, "E": {"UserName": "bob"}}`
		out, _ := sanitized(t, small(t, nil, jsonAt(sys, body)), testKey)
		doc := decoded(t, bodyFor(t, out, sys))
		for ptr, want := range map[string]string{"/A/Password": "<redacted:5>", "/B/Password": "<redacted:3>",
			"/C/CommunityString": "<redacted:3>", "/D/UserName": "Administrator", "/E/UserName": "bob"} {
			if got := stringAt(t, doc, ptr); got != want {
				t.Errorf("%s: %q, want %q", ptr, got, want)
			}
		}
	})
	t.Run("an IPv4-mapped address collects its IPv4, written alike", func(t *testing.T) {
		body := `{"Address": "::ffff:10.77.66.55", "Note": "reach 10.77.66.55 now"}`
		out, r := sanitized(t, small(t, nil, jsonAt(sys, body)), testKey)
		if left := remaining(t, out, r, "10.77.66.55"); len(left) > 0 {
			t.Errorf("%q remain", left)
		}
		doc := decoded(t, bodyFor(t, out, sys))
		v4 := strings.TrimPrefix(stringAt(t, doc, "/Address"), "::ffff:")
		if note := stringAt(t, doc, "/Note"); note != "reach "+v4+" now" || !inReserved(v4) {
			t.Errorf("the mapped %q and the bare %q disagree", stringAt(t, doc, "/Address"), note)
		}
	})
	t.Run("a signed prefix length or an empty alternative name is a serial, not a failure", func(t *testing.T) {
		cert := fixedCert(t, pkix.Name{CommonName: "rvx.example"}, ".")
		body := `{"A": {"Address": "10.1.2.3/+8"}, "B": {"Address": "10.1.2.3/-0"}, "C": {"Address": "fd00::1/+64"},` +
			` "D": {"Address": "10.1.2.3/8"}, "CertificateString": ` + quoted(cert) + `}`
		out, r := sanitized(t, small(t, nil, jsonAt(sys, body)), testKey)
		if left := remaining(t, out, r, "10.1.2.3", "fd00::1", "rvx.example"); len(left) > 0 {
			t.Errorf("%q remain", left)
		}
		if d := stringAt(t, decoded(t, bodyFor(t, out, sys)), "/D/Address"); !strings.HasSuffix(d, "/8") {
			t.Errorf("a prefix length in range became %q, want it kept", d)
		}
	})
	t.Run("originals already in a reserved network fill it: one too many is refused, exit 2", func(t *testing.T) {
		addresses := func(n int, extra string) string {
			var b strings.Builder
			b.WriteString(`{"IPv4Addresses": [`)
			for i := 1; i <= n; i++ {
				fmt.Fprintf(&b, `{"Address": "192.0.2.%d"}, `, i)
			}
			return b.String() + `{"Address": "` + extra + `"}]}`
		}
		refused(t, "254 originals in one network and another", "--in", small(t, nil, jsonAt(sys, addresses(254, "10.9.8.7"))),
			"--out", filepath.Join(t.TempDir(), "out"), "--key", keyFile(t, testKey))
		out, _ := sanitized(t, small(t, nil, jsonAt(sys, addresses(253, "10.9.8.7"))), testKey)
		if strings.Contains(string(bodyFor(t, out, sys)), "10.9.8.7") {
			t.Error("with room left, the address was kept")
		}
	})
	t.Run("a value over 64 KiB is redacted as a secret", func(t *testing.T) {
		long, short := strings.Repeat("A1", 32<<10+1), strings.Repeat("A1", 32<<10)
		body := `{"A": {"SerialNumber": "` + long + `"}, "B": {"SerialNumber": "` + short + `"}}`
		out, _ := sanitized(t, small(t, nil, jsonAt(sys, body)), testKey)
		doc := decoded(t, bodyFor(t, out, sys))
		if a := stringAt(t, doc, "/A/SerialNumber"); a != "<redacted:"+strconv.Itoa(len(long))+">" {
			t.Errorf("a serial of %d bytes became %.40q", len(long), a)
		}
		if b := stringAt(t, doc, "/B/SerialNumber"); b == short || !sameShape(short, b) {
			t.Errorf("a serial of %d bytes became %.40q, want a pseudonym", len(short), b)
		}
	})
	t.Run("more collected bytes than the matcher is allowed are refused, exit 2", func(t *testing.T) {
		var b strings.Builder
		b.WriteString(`{"Oem": [`)
		for i := range 270000 {
			fmt.Fprintf(&b, `{"SerialNumber": "RV%062d"}, `, i)
		}
		b.WriteString(`{}]}`)
		r := runSanitize(t, "--in", small(t, nil, jsonAt(sys, b.String())), "--out", filepath.Join(t.TempDir(), "out"),
			"--key", keyFile(t, testKey))
		if line := "tyto capture sanitize: the input holds too many identifiers"; r.code != 2 || lastLine(r.stderr) != line {
			t.Errorf("over 16 MiB of serials: exit %d (%q), want 2 and %q", r.code, r.stderr, line)
		}
	})
	t.Run("a serial pseudonym the scan would report is drawn again", func(t *testing.T) {
		digits := strings.Repeat("1234567890", 4)
		body := `{"SerialNumber": "` + digits + `"}`
		// The control sits in a verbatim document: in a resource the scan's shape would be collected.
		control := `{"Note": "` + strings.Repeat("9876543210", 4) + `"}`
		out, _ := sanitized(t, small(t, nil, jsonAt(sys, body), jsonAt(shapeSchema, control)), testKey)
		report := reportOf(t, out)
		file := fileOf(t, out, sys)
		if _, ok := findingAt(report, file, "/SerialNumber"); ok {
			t.Errorf("the serial's pseudonym %q is reported", stringAt(t, decoded(t, bodyFor(t, out, sys)), "/SerialNumber"))
		}
		if _, ok := findingAt(report, fileOf(t, out, shapeSchema), "/<match>"); !ok {
			t.Error("the control, a run of 40 digits never collected, is not reported")
		}
	})
}

// escapedForms holds that percent-encoded originals of every class are swept.
func escapedForms(t *testing.T) {
	t.Run("percent-encoded originals of every class are swept and escaped again", func(t *testing.T) {
		eth := sys + "/EthernetInterfaces/06%3A39%3A71%3AAB%3ACD%3AEF"
		body := `{"MACAddress": "06:39:71:AB:CD:EF", "HostName": "rvhost name", "SerialNumber": "RV:SER:1234",` +
			` "IPv6Addresses": [{"Address": "fd12:3456:789a::beef"}], "@odata.id": "` + eth + `",` +
			` "Links": ["/x/fd12%3A3456%3A789a%3A%3Abeef", "/x/rvhost%20name", "/x?q=rvhost+name", "/x/RV%3ASER%3A1234",` +
			` "/x/%ZZ"]}`
		out, r := sanitized(t, small(t, nil, jsonAt(eth, body)), testKey)
		if left := remaining(t, out, r, "AB%3ACD%3AEF", "789a%3A%3Abeef", "rvhost%20name", "rvhost+name",
			"SER%3A1234"); len(left) > 0 {
			t.Errorf("%q remain", left)
		}
		doc := decoded(t, bodyFor(t, out, openCapture(t, out).Requests[0].URL))
		host := stringAt(t, doc, "/HostName")
		if got := stringAt(t, doc, "/Links/1"); got != "/x/"+strings.ReplaceAll(host, " ", "%20") {
			t.Errorf("the escaped name became %q, want the pseudonym %q escaped", got, host)
		}
		if got := stringAt(t, doc, "/Links/4"); got != "/x/%ZZ" {
			t.Errorf("a string with no escape to decode became %q", got)
		}
	})
}

// scanShapes holds the shapes the residual scan reports, and the denylist's folding.
func scanShapes(t *testing.T) {
	t.Run("the scan reads underscores as boundaries, padded quads, bare MACs, keep objects and escapes", func(t *testing.T) {
		// Shapes the scan reports are collected in a body that is not verbatim, so they sit in a schema; the keep
		// members, which a verbatim document does not exempt, sit in a resource.
		body := `{"MessageArgs": ["nic_06:39:71:12:34:56", "ip_10.20.30.40", "010.020.030.040", "0A1B2C3D4E5F",` +
			` ["ETag", "06:39:71:77:88:99"], "06%3A39%3A71%3A11%3A22%3A33", "063971123456", "06:39:71:5A:12:34"],` +
			` "Model": {"Note": "06:39:71:44:55:66"}}`
		keep := `{"FirmwareVersion": "built on 10.99.88.77 by rvbuild@rvcorp.example",` +
			` "BiosVersion": "203.0.113.4-b12", "Version": "10.4.2.17"}`
		out, _ := sanitized(t, small(t, nil, jsonAt(shapeSchema, body), jsonAt(sys, keep)), testKey)
		report := reportOf(t, out)
		file, kept := fileOf(t, out, shapeSchema), fileOf(t, out, sys)
		// The offset is of the text in its value; an escaped value's is not pinned.
		for ptr, offset := range map[string]int{"/MessageArgs/0": len("nic_"), "/MessageArgs/1": len("ip_"),
			"/MessageArgs/3": 0, "/MessageArgs/4/1": 0, "/MessageArgs/5": -1, "/MessageArgs/7": 0, "/Model/<match>": 0} {
			if !findingIn(report, file, func(f reportFinding) bool {
				return f.Pointer == ptr && f.Kind == "scan" && (offset < 0 || f.Offset == offset)
			}) {
				t.Errorf("%s: not reported at offset %d: %+v", ptr, offset, report.Findings)
			}
		}
		// A padded quad in a schema is a version; twelve digits with no letter are no MAC. A MAC in a pseudonym's
		// form is reported: none is written into a verbatim document.
		for _, ptr := range []string{"/MessageArgs/2", "/MessageArgs/6"} {
			if _, ok := findingAt(report, file, ptr); ok {
				t.Errorf("%s is reported", ptr)
			}
		}
		// A keep property's string is exempt from every shape.
		for _, ptr := range []string{"/BiosVersion", "/Version", "/FirmwareVersion"} {
			if _, ok := findingAt(report, kept, ptr); ok {
				t.Errorf("%s is reported", ptr)
			}
		}
	})
	t.Run("a denylist word is matched under Unicode case folding", func(t *testing.T) {
		body := `{"MessageArgs": ["the \u212aelvin site", "ΣΟΦΊΑ hall", "kelvim"]}`
		deny := writeTemp(t, "deny.txt", "kelvin\nσοφία\n")
		out, _ := sanitized(t, small(t, nil, jsonAt(sys, body)), testKey, "--denylist", deny)
		report := reportOf(t, out)
		file := openCapture(t, out).Requests[0].Body.File
		for _, ptr := range []string{"/MessageArgs/0", "/MessageArgs/1"} {
			if _, ok := findingAt(report, file, ptr); !ok {
				t.Errorf("%s, the word in another case, is not reported", ptr)
			}
		}
		if _, ok := findingAt(report, file, "/MessageArgs/2"); ok {
			t.Error("a near miss of the word is reported")
		}
	})
}

// entriesByType holds that log entries are found by their type.
func entriesByType(t *testing.T) {
	t.Run("log entries are found by their type, wherever their URL", func(t *testing.T) {
		entry := `{"@odata.type": "#LogEntry.v1_0_0.LogEntry", "Message": "login by rvsecretuser"}`
		logs := sys + "/LogServices/SEL/Entries"
		in := small(t, nil, jsonAt(sys, classify("UserName", "rvsecretuser")), jsonAt(logs+"/1/", entry),
			jsonAt(logs+"/3/Oem/Detail", entry),
			jsonAt(logs+"/", `{"@odata.type": "#LogEntryCollection.LogEntryCollection", "Members": [`+entry+`],`+
				` "Members@odata.count": 1}`),
			jsonAt(logs+"/7", `{"@odata.type": "#Thing.v1_0_0.Thing", "Note": "kept"}`))
		out, _ := sanitized(t, in, testKey)
		d := openCapture(t, out)
		var urls []string
		for _, r := range d.Requests {
			urls = append(urls, r.URL)
		}
		if !slices.Equal(urls, []string{sys, logs + "/", logs + "/7"}) {
			t.Errorf("lines %q; want the entries dropped and the rest kept", urls)
		}
		doc := decoded(t, bodyFor(t, out, logs+"/"))
		count := fmt.Sprint(orNil(valueAt(doc, "/Members@odata.count")))
		if m, _ := valueAt(doc, "/Members"); fmt.Sprint(m) != "[]" || count != "0" {
			t.Errorf("the collection was not emptied: %v", doc)
		}
		kept, _ := sanitized(t, in, testKey, "--keep-logs")
		if n := len(openCapture(t, kept).Requests); n != 5 {
			t.Errorf("--keep-logs kept %d lines, want 5", n)
		}
	})
}

// inputsBounded holds the checks made before the output, and the bounds on every input file.
func inputsBounded(t *testing.T) {
	in := small(t, nil, jsonAt(sys, classify("SerialNumber", "RVSER12345")))
	t.Run("a report whose directory is missing is refused before anything is made", func(t *testing.T) {
		base := t.TempDir()
		refused(t, "a report in a missing directory", "--in", in, "--out", filepath.Join(base, "a", "b", "c"),
			"--key", keyFile(t, testKey), "--report", filepath.Join(base, "nodir", "r.json"))
		if entries, err := os.ReadDir(base); err != nil || len(entries) != 0 {
			t.Errorf("the run left %v (%v)", entries, err)
		}
	})
	t.Run("a report in a directory that cannot be written is refused before anything is made", func(t *testing.T) {
		base, locked := t.TempDir(), t.TempDir()
		if err := os.Chmod(locked, 0o500); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.Chmod(locked, 0o700) })
		refused(t, "a report in a read-only directory", "--in", in, "--out", filepath.Join(base, "a", "out"),
			"--key", keyFile(t, testKey), "--report", filepath.Join(locked, "r.json"))
		if entries, err := os.ReadDir(base); err != nil || len(entries) != 0 {
			t.Errorf("the run left %v (%v)", entries, err)
		}
	})
	t.Run("a failure once the output is made leaves only the empty directories above it, no data", func(t *testing.T) {
		many := small(t, nil, jsonAt(sys, `["`+strings.Repeat(`zz", "`, 1<<20)+`zz"]`))
		base := t.TempDir()
		r := runSanitize(t, "--in", many, "--out", filepath.Join(base, "a", "b", "out"), "--key", keyFile(t, testKey),
			"--report", filepath.Join(base, "r.json"), "--denylist", writeTemp(t, "deny.txt", "zz\n"))
		if r.code != 2 || !strings.Contains(r.stderr, "too many residual findings") {
			t.Errorf("more findings than a report holds: exited %d, want 2 (%q)", r.code, r.stderr)
		}
		var left []string
		err := filepath.WalkDir(base, func(p string, d fs.DirEntry, err error) error {
			if rel, _ := filepath.Rel(base, p); err == nil && rel != "." {
				left = append(left, rel)
			}
			return err
		})
		if want := []string{"a", filepath.Join("a", "b")}; err != nil || !slices.Equal(left, want) {
			t.Errorf("the run left %v (%v); want only %v, empty", left, err, want)
		}
	})
	t.Run("an input file too long to read is refused unread", func(t *testing.T) {
		sparse := copyTree(t, in)
		if err := os.Truncate(filepath.Join(sparse, "links.jsonl"), capdir.MaxLinkFile+1); err != nil {
			t.Fatal(err)
		}
		refused(t, "a links.jsonl over its limit", "--in", sparse, "--out", filepath.Join(t.TempDir(), "out"), "--key",
			keyFile(t, testKey))
	})
	t.Run("a body over the capture's own limit is refused", func(t *testing.T) {
		limited := small(t, func(c *capdir.Capture) { c.Limits.MaxBody = 16 },
			jsonAt(sys, classify("SerialNumber", "RVSER12345")))
		refused(t, "a body over maxBody", "--in", limited, "--out", filepath.Join(t.TempDir(), "out"), "--key",
			keyFile(t, testKey))
		roomy := small(t, func(c *capdir.Capture) { c.Limits.MaxBody = 64 },
			jsonAt(sys, classify("SerialNumber", "RVSER12345")))
		sanitized(t, roomy, testKey)
	})
}

// captureFacts holds that capture.json's subject and host state are swept.
func captureFacts(t *testing.T) {
	t.Run("a subject with escapes and a hex value is rebuilt from pseudonyms; host-state values swept", func(t *testing.T) {
		mail, err := asn1.MarshalWithParams("a@rv.example", "ia5")
		if err != nil {
			t.Fatal(err)
		}
		subject := `CN=rvleaf,O=Rvacme\, Inc,C=US,1.2.840.113549.1.9.1=#` + hex.EncodeToString(mail)
		changed := true
		in := small(t, func(c *capdir.Capture) {
			c.TLS = capdir.TLSFacts{Version: "TLS 1.3", Cipher: "x", LeafSHA256: strings.Repeat("ab", 32),
				Subject: subject, Issuer: subject}
			c.HostState = capdir.HostState{Start: map[string]string{sys: "On RVSER12345"}, End: map[string]string{sys: "On"},
				Changed: &changed}
		}, jsonAt(sys, classify("SerialNumber", "RVSER12345")))
		out, r := sanitized(t, in, testKey)
		needles := []string{"rvleaf", "Rvacme", "rv.example", hex.EncodeToString(mail)[4:], "RVSER12345"}
		if left := remaining(t, out, r, needles...); len(left) > 0 {
			t.Errorf("%q remain", left)
		}
		c := openCapture(t, out).Capture
		if !strings.Contains(c.TLS.Subject, ",C=US,") || strings.Count(c.TLS.Subject, "=") != 4 {
			t.Errorf("the subject became %q; want its four attributes, the country kept", c.TLS.Subject)
		}
	})
}

// hiddenMatches holds that a finding never shows its match or an original.
func hiddenMatches(t *testing.T) {
	t.Run("a finding's pointer never shows its match, nor its context any match or original", func(t *testing.T) {
		// The residue sits in a verbatim document, where its shape is reported rather than collected.
		body := `{"Oem": {"06:39:71:12:34:56": {"x": 1}, "rvopshost": {"y": "0E:11:22:33:44:77"}}}`
		out, _ := sanitized(t, small(t, nil, jsonAt(sys, classify("HostName", "rvopshost")), jsonAt(shapeSchema, body)),
			testKey)
		report := reportOf(t, out)
		file := fileOf(t, out, shapeSchema)
		// A member name the output keeps shows in the pointers under it, as verify, which knows no original,
		// shows it: one waiver holds in both.
		for _, want := range []struct{ ptr, kind string }{{"/Oem/<match>", "scan"}, {"/Oem/<match>", "kept"},
			{"/Oem/<match>/<match>", "scan"}} {
			if !findingIn(report, file, func(f reportFinding) bool { return f.Pointer == want.ptr && f.Kind == want.kind }) {
				t.Errorf("no %s finding at %s: %+v", want.kind, want.ptr, report.Findings)
			}
		}
		for _, f := range report.Findings {
			for _, v := range []string{"rvopshost", "06:39:71:12:34:56", "0E:11:22:33:44:77"} {
				if strings.Contains(f.Context, v) || f.Pointer == "/Oem/"+v {
					t.Errorf("finding %+v shows %q", f, v)
				}
			}
		}
	})
	t.Run("the report holds no original: types, drops, review pointers and contexts hide them", func(t *testing.T) {
		u := "/redfish/v1/Systems/RVSER12345"
		in := small(t, nil,
			jsonAt(u, `{"@odata.type": "#ComputerSystem.v1_0_0.RVSER12345", "SerialNumber": "RVSER12345",`+
				` "RVSER12345": {"TrayIndex": "x"}, "HostName": "rvoem77host"}`),
			jsonAt(u+"/LogServices/Log/Entries/1", `{"@odata.type": "#LogEntry.v1_0_0.LogEntry", "Message": "x"}`),
			jsonAt(sys, `{"Address": "10.77.66.55", "Note": "see 10.77.66.55.nip.io or v1.10.77.66.55 there"}`))
		out, _ := sanitized(t, in, testKey)
		data, err := os.ReadFile(defaultReport(out))
		if err != nil {
			t.Fatal(err)
		}
		for _, v := range []string{"RVSER12345", "10.77.66.55"} {
			if bytes.Contains(data, []byte(v)) {
				t.Errorf("the report holds %q: %s", v, data)
			}
		}
		r := reportOf(t, out)
		// The serial in the drop's path is swept, so the drop shows its pseudonym.
		if r.Counts.Types["<match>"] == 0 || len(r.Drops) != 1 ||
			!strings.HasSuffix(r.Drops[0].URL, "/LogServices/Log/Entries/1") {
			t.Errorf("counts %v, drops %+v; want the type shown as <match> and the one drop", r.Counts.Types, r.Drops)
		}
		// The serial is a member name but no vocabulary name, so no word: nothing but the review property is listed.
		if len(r.Review) != 1 || r.Review[0].Pointer != "/<match>/<match>" {
			t.Errorf("review %+v; want /<match>/<match> alone: neither the serial nor TrayIndex is a DMTF name", r.Review)
		}
	})
}

func orNil(v any, ok bool) any {
	if !ok {
		return nil
	}
	return v
}

// captureOf writes a capture directory of one request, given whole, with links and volatile entries.
func captureOf(t *testing.T, edit func(*capdir.Capture), req capdir.Request, body string, extra func(*capdir.Writer)) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "capture")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	c := capdir.Capture{Tool: marker.Fixtures.Name(), Start: now, End: now, Target: "https://bmc.small.example",
		Role: "bmc", Logout: "none", Pass2: "none", Stop: "complete"}
	if edit != nil {
		edit(&c)
	}
	w, err := capdir.Create(dir, marker.Fixtures, c)
	if err != nil {
		t.Fatal(err)
	}
	if req.Body, err = w.Body(req.Seq, req.RespHeaders, strings.NewReader(body)); err != nil {
		t.Fatal(err)
	}
	if err := w.Add(req); err != nil {
		t.Fatal(err)
	}
	if extra != nil {
		extra(w)
	}
	if err := w.Close(c); err != nil {
		t.Fatal(err)
	}
	return dir
}

// keptIn says whether the report has a finding in file of an original of class the output keeps.
func keptIn(r wantReport, file, class string) bool {
	return findingIn(r, file, func(f reportFinding) bool { return f.Kind == "kept" && f.Matcher == "kept-"+class })
}

// valuesNotUTF8 holds that a value of a legacy encoding or of marks and other numerals is no less an identifier.
func valuesNotUTF8(t *testing.T) {
	t.Run("a value in another encoding, or of marks and other numerals, passes the floor and leaves no rune", func(t *testing.T) {
		const moscow, dc = "\xcc\xee\xf1\xea\xe2\xe0", "\xd6\xce\xc4" // Windows-1251
		const delhi, thai, circled = "दिल्ली", "ห้องเซิร์ฟ", "①②③④⑤⑥"
		body := `{"AssetTag": "` + moscow + `-` + dc + `", "SerialNumber": "` + moscow + `-` + dc + `-1234", "HostName": "` +
			moscow + `", "Note": "rack in ` + moscow + `", "A": {"AssetTag": "` + delhi + `"}, "B": {"SerialNumber": "` +
			thai + `"}, "C": {"SerialNumber": "` + circled + `"}, ` + "\"D\": {\"AssetTag\": \"\xcc\xee7\"}}"
		out, _ := sanitized(t, small(t, nil, jsonAt(sys, body)), testKey)
		got := string(bodyFor(t, out, sys))
		for _, v := range []string{moscow, delhi, thai, circled, "้", "ิ"} {
			if strings.Contains(got, v) {
				t.Errorf("%q survives: %q", v, got)
			}
		}
		doc := decoded(t, []byte(got))
		for _, ptr := range []string{"/B/SerialNumber", "/C/SerialNumber"} {
			if v := stringAt(t, doc, ptr); !regexp.MustCompile(`^[A-Za-z0-9]+$`).MatchString(v) {
				t.Errorf("%s became %q, want ASCII letters and digits alone", ptr, v)
			}
		}
		if !strings.Contains(got, "\xcc\xee7") {
			t.Error("a value of three bytes and a digit, under the floor, was swept")
		}
	})
}

// numbersClassed holds that a number under an identifier rule is collected and replaced by a number, and that a
// number is swept only for an original that was a number.
func numbersClassed(t *testing.T) {
	t.Run("a number under an identifier rule, or equal to a number original, becomes a keyed number", func(t *testing.T) {
		body := `{"SerialNumber": 9988776655, "PostalCode": 90210, "AssetTag": 778899001, "B": {"SerialNumber": "5544332211"},` +
			` "Oem": {"sn": 5544332211, "tag": 778899001, "other": 1234567890, "small": 90, "arr": [5544332211, 55443322110]}}`
		out, r := sanitized(t, small(t, nil, jsonAt(sys, body)), testKey)
		got := bodyFor(t, out, sys)
		for _, n := range []string{"9988776655", "90210", "778899001", `"5544332211"`} {
			if strings.Contains(string(got), n) {
				t.Errorf("%s survives: %s", n, got)
			}
		}
		for name, digits := range map[string]int{"SerialNumber": 10, "PostalCode": 5, "AssetTag": 9, "tag": 9} {
			m := regexp.MustCompile(`"` + name + `": ([0-9]+)[,}]`).FindSubmatch(got)
			if m == nil || len(m[1]) != digits || m[1][0] == '0' {
				t.Errorf("%s became %q; want a number of %d digits, no leading zero", name, m, digits)
			}
		}
		for _, kept := range []string{`"sn": 5544332211`, `"other": 1234567890`, `"small": 90`, `[5544332211, 55443322110]`} {
			if !strings.Contains(string(got), kept) {
				t.Errorf("%s, a number no rule classes and no number original equals, changed: %s", kept, got)
			}
		}
		// Inside a JSON document held in a string the token is swept as text, as everything there is.
		embedded := `{"SerialNumber": "5544332211", "Oem": {"emb": "{\"n\": 5544332211}"}}`
		emb, _ := sanitized(t, small(t, nil, jsonAt(sys, embedded)), testKey)
		if v := stringAt(t, decoded(t, bodyFor(t, emb, sys)), "/Oem/emb"); strings.Contains(v, "5544332211") {
			t.Errorf("the embedded number became %q, want it replaced", v)
		}
		// A number that is a string original's whole token is kept, so it is listed; one that only holds it is not.
		var listed []string
		for _, f := range reportOf(t, out).Findings {
			if f.Kind == "kept" && f.Matcher == "kept-serial" {
				listed = append(listed, f.Pointer)
			}
		}
		if slices.Sort(listed); r.code != 1 || !slices.Equal(listed, []string{"/Oem/<match>", "/Oem/<match>/0"}) {
			t.Errorf("exit %d, kept serials at %q; want 1 and the two tokens equal to the string serial", r.code, listed)
		}
		if a, b := numberIn(got, "AssetTag"), numberIn(got, "tag"); a != b {
			t.Errorf("the number equal to the asset tag became %s, the tag %s", b, a)
		}
	})
	t.Run("a number original matches only its own token, and its pseudonym keeps the token's form", func(t *testing.T) {
		body := `{"SerialNumber": -77123456, "Room": 902.10, "Floor": 1.5e9, "Oem": {"neg": -77123456,` +
			` "unsigned": 77123456, "dec": 902.10, "short": 902.1, "exp": 1.5e9, "upper": 1.5E9}}`
		out, _ := sanitized(t, small(t, nil, jsonAt(sys, body)), testKey)
		got := bodyFor(t, out, sys)
		for _, c := range []struct{ original, twin, form string }{
			{"SerialNumber", "neg", `^-[1-9][0-9]{7}$`}, {"Room", "dec", `^[1-9][0-9]{2}\.[0-9]{2}$`},
			{"Floor", "exp", `^[1-9]\.[0-9]e9$`},
		} {
			v := numberIn(got, c.original)
			if !regexp.MustCompile(c.form).MatchString(v) || strings.Contains(body, `": `+v+`,`) {
				t.Errorf("%s became %s; want a new number of the form %s", c.original, v, c.form)
			}
			if w := numberIn(got, c.twin); w != v {
				t.Errorf("%s, the same token as %s, became %s, not %s", c.twin, c.original, w, v)
			}
		}
		for _, kept := range []string{`"unsigned": 77123456`, `"short": 902.1`, `"upper": 1.5E9`} {
			if !strings.Contains(string(got), kept) {
				t.Errorf("%s, a number that is not an original's token, changed: %s", kept, got)
			}
		}
	})
}

// numberIn is the text of the first number a member of that name holds in body.
func numberIn(body []byte, name string) string {
	m := regexp.MustCompile(`"` + name + `": (-?[0-9][0-9.eE+-]*)[,}]`).FindSubmatch(body)
	if m == nil {
		return ""
	}
	return string(m[1])
}

// certificateNames holds that a certificate's URI names and private keys anywhere are swept.
func certificateNames(t *testing.T) {
	t.Run("a certificate's URI names collect their hosts", func(t *testing.T) {
		pub, priv, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		uri, _ := url.Parse("https://rvurihost.corp.example/id")
		tpl := &x509.Certificate{SerialNumber: big.NewInt(5), NotBefore: now, NotAfter: now.Add(time.Hour),
			Subject: pkix.Name{CommonName: "rvcn.corp.example"}, URIs: []*url.URL{uri}}
		der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, pub, priv)
		if err != nil {
			t.Fatal(err)
		}
		text := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
		body := `{"CertificateString": ` + quoted(text) + `, "Description": "issued to rvurihost.corp.example"}`
		out, r := sanitized(t, small(t, nil, jsonAt(sys, body)), testKey)
		// A short needle can turn up in the base64 of the certificate the run makes; one with a dot cannot.
		if left := remaining(t, out, r, "rvurihost.corp", "rvcn.corp"); len(left) > 0 {
			t.Errorf("%q remain", left)
		}
	})
	t.Run("a private key is redacted wherever it stands, behind a stray BEGIN too; a certificate is not", func(t *testing.T) {
		const line = "MC4CAQAwBQYDK2VwBCIEIJ1hsZ3v/VpguoRK9JLsLMREScVpezJpGXA7rAMcrn9g"
		key := "-----BEGIN PRIVATE KEY-----\n" + line + "\n-----END PRIVATE KEY-----"
		cut := quoted("x -----BEGIN EC PRIVATE KEY-----\n" + line)
		body := `{"Oem": {"Blob": ` + quoted("before "+key+" after") + `, "Cut": ` + cut +
			`, "Cert": "-----BEGIN CERTIFICATE-----\nAAAA\n-----END CERTIFICATE-----"}}`
		out, _ := sanitized(t, small(t, nil, jsonAt(sys, body)), testKey)
		doc := decoded(t, bodyFor(t, out, sys))
		if got := stringAt(t, doc, "/Oem/Blob"); got != "before <redacted:"+strconv.Itoa(len(key))+"> after" {
			t.Errorf("the key became %q", got)
		}
		if got := stringAt(t, doc, "/Oem/Cut"); strings.Contains(got, line) || !strings.HasPrefix(got, "x <redacted:") {
			t.Errorf("a key never ended became %q", got)
		}
		if got := stringAt(t, doc, "/Oem/Cert"); !strings.Contains(got, "BEGIN CERTIFICATE") {
			t.Errorf("a certificate block was redacted: %q", got)
		}
		// Lines under 40 characters, so the scan's base64 shape cannot see the key either.
		short := "-----BEGIN PRIVATE KEY-----\nMC4CAQAwBQYDK2VwBCIEIJ1hsZ3v\n/VpguoRK9JLsLMREScVpezJpGXA7\nrAMcrn9g\n" +
			"-----END PRIVATE KEY-----"
		out, _ = sanitized(t, small(t, nil, jsonAt(sys, `{"Oem": {"Blob": `+quoted("-----BEGIN x\n"+short)+`}}`)), testKey)
		if got := stringAt(t, decoded(t, bodyFor(t, out, sys)), "/Oem/Blob"); got != "-----BEGIN x\n<redacted:"+
			strconv.Itoa(len(short))+">" {
			t.Errorf("a key behind a stray BEGIN line became %q", got)
		}
	})
	t.Run("a name's parts past the collected-bytes cap are refused, exit 2", func(t *testing.T) {
		long := small(t, nil, jsonAt(sys, `{"HostName": "h0`+strings.Repeat(".ab", 8000)+`"}`))
		refused(t, "a name of 8000 labels", "--in", long,
			"--out", filepath.Join(t.TempDir(), "out"), "--key", keyFile(t, testKey))
		out, _ := sanitized(t, small(t, nil, jsonAt(sys, `{"HostName": "h0`+strings.Repeat(".ab", 1000)+`"}`)), testKey)
		if strings.Contains(string(bodyFor(t, out, sys)), ".ab.ab") {
			t.Error("a name of 1000 labels, within the cap, was kept")
		}
	})
}

// overlapping holds that overlapping originals are replaced as one run, and twice-escaped ones are read.
func overlapping(t *testing.T) {
	t.Run("an original overlapping an earlier match is replaced with it, its tail too", func(t *testing.T) {
		body := `{"Room": "ROOM 1234", "SerialNumber": "1234-5678-9ABC", "Note": "in ROOM 1234-5678-9ABC today",` +
			` "Other": "in ROOM 1234 today"}`
		out, _ := sanitized(t, small(t, nil, jsonAt(sys, body)), testKey)
		doc := decoded(t, bodyFor(t, out, sys))
		room, serial := stringAt(t, doc, "/Room"), stringAt(t, doc, "/SerialNumber")
		if got := stringAt(t, doc, "/Note"); got != "in "+room+serial+" today" {
			t.Errorf("the run became %q; want %q", got, "in "+room+serial+" today")
		}
		if got := stringAt(t, doc, "/Other"); got != "in "+room+" today" {
			t.Errorf("a lone original became %q", got)
		}
	})
	t.Run("an original percent-encoded twice is swept, escaped twice again", func(t *testing.T) {
		body := `{"SerialNumber": "RV SER/12345", "@odata.id": "/redfish/v1/Systems/RV%2520SER%252F12345", "Once":` +
			` "/x/RV%20SER%2F12345"}`
		out, _ := sanitized(t, small(t, nil, jsonAt(sys, body)), testKey)
		doc := decoded(t, bodyFor(t, out, sys))
		p := stringAt(t, doc, "/SerialNumber")
		once := url.PathEscape(p)
		if got := stringAt(t, doc, "/@odata.id"); got != "/redfish/v1/Systems/"+url.PathEscape(once) {
			t.Errorf("the twice-escaped serial became %q, want %q escaped twice", got, p)
		}
		if got := stringAt(t, doc, "/Once"); got != "/x/"+once {
			t.Errorf("the once-escaped serial became %q", got)
		}
	})
}

// fieldsOutsideBodies holds that every original the output keeps outside a body, and in a header, is reported.
func fieldsOutsideBodies(t *testing.T) {
	t.Run("originals kept in header names and pointers are reported there, swept from URLs", func(t *testing.T) {
		u := "/redfish/v1/Systems/RVSER12345"
		hs := [][2]string{{"Content-Type", "application/json"}, {"Location", u}, {"X-Chassis-RVSER12345", "1"}}
		req := capdir.Request{Seq: 1, Phase: "crawl", Method: "GET", URL: u, Status: 200, Reason: "OK",
			ReqHeaders: [][2]string{}, RespHeaders: hs}
		in := captureOf(t, func(c *capdir.Capture) {
			c.Note = "/see/RVSER12345"
			c.Caps = []capdir.Cap{{Collection: u + "/LogServices/Log/Entries"}}
		}, req, `{"SerialNumber": "RVSER12345", "HostName": "rvoem77host", "Oem": {"rvoem77host": 2, "RVSER12345": 1}}`,
			func(w *capdir.Writer) {
				if err := w.AddLink(capdir.Link{From: u, Pointer: "/Oem/rvoem77host", Raw: u + "#/Oem/rvoem77host", Key: u,
					Action: "fetched"}); err != nil {
					t.Fatal(err)
				}
				if err := w.Volatile(capdir.Volatile{Complete: true, Resources: []capdir.Refetch{{URL: u, First: 1, Second: 2,
					Compared: true, Status: 200, Capped: new(bool), ETagChanged: new(bool), LengthChanged: new(bool),
					Changes: []capdir.Change{{Pointer: "/Oem/RVSER12345", Kind: "value"}}}}}); err != nil {
					t.Fatal(err)
				}
			})
		out, r := sanitized(t, in, testKey)
		if r.code != 1 {
			t.Errorf("exited %d, want 1", r.code)
		}
		report := reportOf(t, out)
		for _, f := range []struct{ file, class string }{{"links.jsonl", "name"}, {"volatile.json", "serial"}} {
			if !keptIn(report, f.file, f.class) {
				t.Errorf("%s keeps a %s with no finding of its own: %+v", f.file, f.class, report.Findings)
			}
		}
		d := openCapture(t, out)
		if line := d.Requests[0]; strings.Contains(line.URL, "RVSER12345") || strings.Contains(d.Capture.Note, "RVSER12345") ||
			strings.Contains(line.RespHeaders[1][1], "RVSER12345") {
			t.Errorf("a serial that is no member name of the schema is kept: url %q, note %q, Location %q", line.URL,
				d.Capture.Note, line.RespHeaders[1][1])
		}
		name := findingIn(report, "requests.jsonl", func(f reportFinding) bool {
			return f.Pointer == "/0/respHeaders/2/0" && f.Kind == "kept" && f.Matcher == "kept-serial"
		})
		if !name {
			t.Error("the header name holding the serial is not reported")
		}
	})
	t.Run("a header or reason that is not UTF-8 is swept as its bytes", func(t *testing.T) {
		value, _ := capdir.EscapeNonUTF8("unit RVSER\xff12345 here")
		clean, _ := capdir.EscapeNonUTF8("unit \xfe here")
		hs := [][2]string{{"Content-Type", "application/json"}, {"Server", value}, {"X-Other", clean}}
		req := capdir.Request{Seq: 1, Phase: "crawl", Method: "GET", URL: sys, Status: 200, Reason: value, RawReason: true,
			ReqHeaders: [][2]string{}, RespHeaders: hs, RawHeaders: []int{1, 2}}
		in := captureOf(t, nil, req, "{\"SerialNumber\": \"RVSER\xff12345\"}", nil)
		out, _ := sanitized(t, in, testKey)
		line := openCapture(t, out).Requests[0]
		if strings.Contains(line.Reason, "RVSER") || strings.Contains(line.RespHeaders[1][1], "RVSER") {
			t.Errorf("the serial survives: reason %q, header %q", line.Reason, line.RespHeaders[1][1])
		}
		if line.RespHeaders[2][1] != clean || !slices.Contains(line.RawHeaders, 2) {
			t.Errorf("a raw header holding no original became %q, raw %v", line.RespHeaders[2][1], line.RawHeaders)
		}
	})
}

// growsPastLimit holds that a header the sweep grows past the most a reader takes is refused.
func growsPastLimit(t *testing.T) {
	t.Run("a header the sweep grows past the header limit is exit 2, nothing left", func(t *testing.T) {
		in := small(t, nil, served{sys, `{"HostName": "rvh1"}`, [][2]string{{"Content-Type", "application/json"},
			{"X-Note", strings.Repeat("rvh1 ", 50000)}}})
		base := t.TempDir()
		refused(t, "a header of short originals", "--in", in, "--out", filepath.Join(base, "out"), "--key", keyFile(t, testKey))
		fits := small(t, nil, served{sys, `{"HostName": "rvh1"}`, [][2]string{{"Content-Type", "application/json"},
			{"X-Note", strings.Repeat("rvh1 ", 1000)}}})
		sanitized(t, fits, testKey)
	})
	t.Run("a line the sweep grows past the line limit, each header within its own, is exit 2, nothing left", func(t *testing.T) {
		headers := [][2]string{{"Content-Type", "application/json"}}
		for i := range 5 {
			headers = append(headers, [2]string{"X-Note" + strconv.Itoa(i), strings.Repeat("rvh1 ", 18000)})
		}
		in := small(t, nil, served{sys, `{"HostName": "rvh1"}`, headers})
		refused(t, "headers of short originals", "--in", in, "--out", filepath.Join(t.TempDir(), "out"),
			"--key", keyFile(t, testKey))
	})
}

// untypedEntries holds that a collection's member lacking a type is dropped as an entry.
func untypedEntries(t *testing.T) {
	t.Run("a log entry collection's member with no type of its own is dropped", func(t *testing.T) {
		col := sys + "/LogServices/SEL/Entries"
		in := small(t, nil, jsonAt(sys, classify("UserName", "rvsecretuser")),
			jsonAt(col, `{"@odata.type": "#LogEntryCollection.LogEntryCollection", "Members": [{"@odata.id": "`+col+`/1"}],`+
				` "Members@odata.count": 1}`),
			jsonAt(col+"/1", `{"@odata.id": "`+col+`/1", "Id": "1", "Message": "login by rvsecretuser"}`),
			jsonAt(col+"/2", `{"@odata.id": "`+col+`/2", "Id": "2", "Message": "not a member"}`))
		out, _ := sanitized(t, in, testKey)
		var urls []string
		for _, r := range openCapture(t, out).Requests {
			urls = append(urls, r.URL)
		}
		if !slices.Equal(urls, []string{sys, col, col + "/2"}) {
			t.Errorf("lines %q; want the untyped member dropped, the rest kept", urls)
		}
	})
}

// waiversAgree holds that sanitize and verify show a pointer by one rule that needs no original: a schema member
// name outside Oem and an array index stay, every other segment is <match>; so a waiver of one holds in the other.
func waiversAgree(t *testing.T) {
	t.Run("a waiver for a finding under a kept member name holds in sanitize and verify alike", func(t *testing.T) {
		// The residues are e-mail addresses and a base64 run, which no collection takes: a MAC or address would be
		// collected.
		in := small(t, nil, jsonAt(sys, `{"SerialNumber": "RVSER12345", "Status": {"Health": "a0@rv-agree.example"},`+
			` "MessageArgs": ["x", "a1@rv-agree.example"], "RvExtra": {"Health": "a3@rv-agree.example"},`+
			` "ProcessorSummary": {"Status": {"Health": "a4@rv-agree.example"}},`+
			` "Oem": {"RVSER12345": {"Addr": "a9@rv-agree.example"}, "Status": {"Health": "a5@rv-agree.example"},`+
			` "RvVendor": {"Addr": "`+strings.Repeat("zQ7", 15)+`"}}}`))
		first, _ := sanitized(t, in, testKey)
		report := reportOf(t, first)
		file := fileOf(t, first, sys)
		var shown, scanned []string
		var lines []waiverLine
		for _, f := range report.Findings {
			lines = append(lines, waiverFor(f, "reviewed"))
			if f.File == file {
				shown = append(shown, f.Pointer)
				if f.Kind == "scan" {
					scanned = append(scanned, f.Pointer)
				}
			}
			if f.SHA256 != wantPlaceSum(f.File, f.Pointer, f.Offset, f.Matcher, f.Kind) {
				t.Errorf("finding %+v: its hash is not of its masked place", f)
			}
		}
		slices.Sort(shown)
		slices.Sort(scanned)
		// The kept serial and an OEM name that is no original alike: neither is a DMTF name, which shows wherever
		// it stands, under Oem too, a name the fixtures use nowhere else included.
		// Two places masked alike, told apart by their matchers, an e-mail address and a base64 run.
		want := []string{"/<match>/Health", "/MessageArgs/1", "/Oem/<match>/<match>", "/Oem/<match>/<match>",
			"/Oem/Status/Health",
			"/ProcessorSummary/Status/Health", "/Status/Health"}
		if !slices.Equal(scanned, want) {
			t.Errorf("sanitize shows scan pointers %q, want %q", scanned, want)
		}
		if !findingIn(report, file, func(f reportFinding) bool {
			return f.Pointer == "/Oem/<match>" && f.Kind == "kept" && f.Matcher == "kept-serial"
		}) || len(shown) != len(want)+1 {
			t.Errorf("sanitize shows %q; want the scan pointers and the kept serial at /Oem/<match>", shown)
		}
		w := writeTemp(t, "w.jsonl", waivers(lines...))
		out, r := sanitized(t, in, testKey, "--waivers", w)
		if r.code != 0 {
			t.Fatalf("sanitize with its findings waived exited %d", r.code)
		}
		if v := runVerify(t, "--in", out, "--waivers", w); v.code != 0 {
			t.Errorf("verify with sanitize's waivers exited %d: %q", v.code, v.stderr)
		}
		v := runVerify(t, "--in", out)
		if v.code != 1 {
			t.Errorf("verify unwaived exited %d", v.code)
		}
		for _, p := range want {
			if !strings.Contains(v.stderr, fmt.Sprintf("%q at %q", file, p)) {
				t.Errorf("verify said %q; want %s shown as sanitize shows it", v.stderr, p)
			}
		}
		if strings.Contains(v.stderr, "RVSER12345") || strings.Contains(v.stderr, "RvVendor") ||
			strings.Contains(v.stderr, "RvExtra") {
			t.Errorf("verify shows a segment that is no schema member name: %q", v.stderr)
		}
	})
}

// certificateArmour holds that verify exempts a certificate in pseudonym form, whatever its line endings, and not
// what stands after an earlier BEGIN that has no END of its own.
func certificateArmour(t *testing.T) {
	t.Run("verify exempts a certificate of pseudonym form, CRLF too, from its own BEGIN", func(t *testing.T) {
		pub, priv, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		tpl := &x509.Certificate{SerialNumber: big.NewInt(5), NotBefore: now, NotAfter: now.Add(time.Hour),
			Subject: pkix.Name{CommonName: "host-deadbeef.invalid"}, DNSNames: []string{"host-deadbeef.invalid"}}
		der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, pub, priv)
		if err != nil {
			t.Fatal(err)
		}
		b64 := base64.StdEncoding.EncodeToString(der)
		const begin, end = "-----BEGIN CERTIFICATE-----", "-----END CERTIFICATE-----"
		broken := begin + "\n06:39:71:AA:BB:CC at 10.20.30.40\n" + begin + "\n" + b64 + "\n" + end
		if v := runVerify(t, "--in", small(t, nil, jsonAt(sys, `{"MessageArgs": [`+quoted(broken)+`]}`))); v.code != 1 ||
			!strings.Contains(v.stderr, argAt(0)) {
			t.Errorf("a block before it: verify exited %d, not reporting the address before the certificate", v.code)
		}
		clean := small(t, nil, jsonAt(sys, `{"MessageArgs": [`+quoted(begin+"\r\n"+b64+"\r\n"+end)+`]}`))
		if v := runVerify(t, "--in", clean); v.code != 0 {
			t.Errorf("verify of the certificate alone, CRLF, exited %d: %q", v.code, v.stderr)
		}
	})
}

// numberWords holds that a denylist word written as a JSON number is reported, and an original as one in a
// verbatim document.
func numberWords(t *testing.T) {
	t.Run("a denylist word written as a number is reported by sanitize and verify", func(t *testing.T) {
		deny := writeTemp(t, "deny.txt", "20451234\n")
		for name, body := range map[string]string{"a string": `{"Oem": {"Asset": "20451234"}}`,
			"a number": `{"Oem": {"Asset": 20451234}}`} {
			out, r := sanitized(t, small(t, nil, jsonAt(sys, body)), testKey, "--denylist", deny)
			if v := runVerify(t, "--in", out, "--denylist", deny); r.code != 1 || v.code != 1 {
				t.Errorf("%s: sanitize exited %d, verify %d; want the word reported by both", name, r.code, v.code)
			}
		}
		out, r := sanitized(t, small(t, nil, jsonAt(sys, `{"Oem": {"Asset": 20451235}}`)), testKey, "--denylist", deny)
		if r.code != 0 {
			t.Errorf("a number one from the word: exited %d", r.code)
		}
		if v := runVerify(t, "--in", out, "--denylist", deny); v.code != 0 {
			t.Errorf("verify of a number one from the word exited %d", v.code)
		}
	})
}

// verbatimNumbers holds that an original written as a number in a verbatim document is reported.
func verbatimNumbers(t *testing.T) {
	t.Run("an original as a number in a verbatim document is reported, the document kept", func(t *testing.T) {
		registry := `{"Oem": {"sn": 9988776655, "other": 1234567890}}`
		in := small(t, nil, jsonAt(sys, `{"SerialNumber": 9988776655}`), jsonAt("/redfish/v1/Registries/Base", registry))
		out, _ := sanitized(t, in, testKey)
		d := openCapture(t, out)
		i := lineOf(t, d, "/redfish/v1/Registries/Base")
		if string(bodyOf(t, d, i)) != registry {
			t.Error("the verbatim document changed")
		}
		file := d.Requests[i].Body.File
		var there []reportFinding
		for _, f := range reportOf(t, out).Findings {
			if f.File == file {
				there = append(there, f)
			}
		}
		if len(there) != 1 || there[0].Pointer != "/Oem/<match>" || there[0].Kind != "kept" {
			t.Errorf("findings %+v; want the original number alone, kept", there)
		}
	})
}

// longLinkLine holds that a links.jsonl line past the line limit is refused unread.
func longLinkLine(t *testing.T) {
	t.Run("a links.jsonl line past the line limit is refused", func(t *testing.T) {
		in := small(t, nil, jsonAt(sys, classify("SerialNumber", "RVSER12345")))
		long := copyTree(t, in)
		writtenFile(t, filepath.Join(long, "links.jsonl"), []byte(strings.Repeat("x", capdir.MaxLine+1)))
		refused(t, "a line over the limit", "--in", long, "--out", filepath.Join(t.TempDir(), "out"),
			"--key", keyFile(t, testKey))
		ok := copyTree(t, in)
		line := `{"from":"/redfish/v1","pointer":"/Systems","raw":"/redfish/v1/Systems","key":"/redfish/v1/Systems",` +
			`"action":"unfetched"}` + "\n"
		writtenFile(t, filepath.Join(ok, "links.jsonl"), []byte(line))
		sanitized(t, ok, testKey)
	})
}

// The bounds a capture directory is read under: the headers of one list of one line, those of one list of every line,
// and the bytes of volatile.json.
const (
	lineHeaders = 4096
	listHeaders = 1 << 21
	volatileCap = 16 << 20
)

const (
	amplifiedSerial = "RVSER0001AMP"
	amplifiedBody   = `{"Id":"` + amplifiedSerial + `","SerialNumber":"` + amplifiedSerial + `"}`
)

// amplifier is a marked capture of one line with a body holding a collected serial, then lines more lines each
// with req request and resp response headers of a few bytes, its URL holding the serial; volatile and links, when
// set, are written as they are. Its capture.json records limit requests and bodies of maxBody bytes at most; a body
// of bigBody bytes, when set, takes the place of the first line's, its file sparse and its record's hash left stale.
type amplifier struct {
	lines, req, resp int
	volatile         *capdir.Volatile
	links            int
	unmarked         bool
	limit            int
	maxBody, bigBody int64
}

func (a amplifier) write(t testing.TB) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "capture")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	c := capdir.Capture{Tool: marker.Fixtures.Name(), Start: now, End: now, Target: "https://bmc.amp.example",
		Role: "bmc", Logout: "none", Pass2: "none", Stop: "complete",
		Limits: capdir.Limits{MaxRequests: a.limit, MaxBody: a.maxBody}}
	w, err := capdir.Create(dir, marker.Fixtures, c)
	if err != nil {
		t.Fatal(err)
	}
	typed := [][2]string{{"Content-Type", "application/json"}}
	first := capdir.Request{Seq: 1, Phase: "crawl", Method: "GET", URL: "/redfish/v1/Systems/" + amplifiedSerial,
		Status: 200, Reason: "OK", ReqHeaders: [][2]string{}, RespHeaders: typed}
	body := amplifiedBody
	if first.Body, err = w.Body(1, typed, strings.NewReader(body)); err != nil {
		t.Fatal(err)
	}
	if err := w.Add(first); err != nil {
		t.Fatal(err)
	}
	filled := func(n int) [][2]string {
		hs := make([][2]string, n)
		for i := range hs {
			hs[i] = [2]string{"X-A", "b"}
		}
		return hs
	}
	req, resp := filled(a.req), filled(a.resp)
	for i := range a.lines {
		r := capdir.Request{Seq: i + 2, Phase: "crawl", Method: "GET", Status: 404, Reason: "Not Found",
			URL: fmt.Sprintf("/redfish/v1/Systems/%s/X%d", amplifiedSerial, i), ReqHeaders: req, RespHeaders: resp}
		if err := w.Add(r); err != nil {
			t.Fatal(err)
		}
	}
	for i := range a.links {
		l := capdir.Link{From: "/redfish/v1/Systems/" + amplifiedSerial, Pointer: fmt.Sprintf("/Links/%d", i),
			Raw: fmt.Sprintf("/redfish/v1/Systems/%s/L%d", amplifiedSerial, i), Key: "/redfish/v1/x", Action: "external"}
		if err := w.AddLink(l); err != nil {
			t.Fatal(err)
		}
	}
	if a.volatile != nil {
		if err := w.Volatile(*a.volatile); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(c); err != nil {
		t.Fatal(err)
	}
	if a.unmarked {
		if err := os.Remove(filepath.Join(dir, marker.Name)); err != nil {
			t.Fatal(err)
		}
	}
	if a.bigBody > 0 {
		p := filepath.Join(dir, "requests.jsonl")
		data, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		was := fmt.Sprintf(`"len":%d,`, len(body))
		if !strings.Contains(string(data), was) {
			t.Fatal("the first line's body record is not where it was written")
		}
		data = []byte(strings.Replace(string(data), was, fmt.Sprintf(`"len":%d,`, a.bigBody), 1))
		if err := os.WriteFile(p, data, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Truncate(filepath.Join(dir, first.Body.File), a.bigBody); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// volatileOf is a record of resources not compared, its URLs holding the serial, that writes to exactly size bytes.
func volatileOf(t testing.TB, size int) *capdir.Volatile {
	t.Helper()
	record := func(n int) (*capdir.Volatile, int) {
		v := &capdir.Volatile{Resources: make([]capdir.Refetch, n)}
		for i := range n {
			v.Resources[i] = capdir.Refetch{URL: fmt.Sprintf("/redfish/v1/Systems/%s/V%d", amplifiedSerial, i),
				First: i + 1, Second: n + 1 + i, Reason: "none"}
		}
		data, err := json.Marshal(v, json.Deterministic(true))
		if err != nil {
			t.Fatal(err)
		}
		return v, len(data) + 1
	}
	n := size / 100
	v, got := record(n)
	for got > size {
		n -= (got-size)/100 + 1
		v, got = record(n)
	}
	v.Resources[0].URL += strings.Repeat("a", size-got)
	return v
}

// fileSize is the size of the file name in dir.
func fileSize(t *testing.T, dir, name string) int64 {
	t.Helper()
	info, err := os.Stat(filepath.Join(dir, name))
	if err != nil {
		t.Fatal(err)
	}
	return info.Size()
}

// allocated is what f allocates, the whole process counted.
func allocated(f func()) uint64 {
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	f()
	runtime.ReadMemStats(&after)
	return after.TotalAlloc - before.TotalAlloc
}

// wantBoundedRefusal runs sanitize, then verify, on in, and requires each to refuse it as past a limit, allocating
// no more than room.
func wantBoundedRefusal(t *testing.T, in string, room uint64) {
	t.Helper()
	key := keyFile(t, testKey)
	for _, verify := range []bool{false, true} {
		args := []string{"--in", in, "--out", filepath.Join(t.TempDir(), "sanitized"), "--key", key}
		name, line := "sanitize", "tyto capture sanitize: the input passes a limit"
		if verify {
			args, name, line = []string{"verify", "--in", in}, "verify", "tyto capture verify: the input passes a limit"
		}
		var r ran
		n := allocated(func() { r = runCommand(t, args...) })
		if r.code != 2 || lastLine(r.stderr) != line {
			t.Errorf("%s: exit %d (%q), want 2 for a limit", name, r.code, r.stderr)
		}
		if n > room {
			t.Errorf("%s: refusing allocated %d bytes, past %d", name, n, room)
		}
	}
}

// wantSanitized runs sanitize on in, which must give an output with the serial swept, and verify on that output.
func wantSanitized(t *testing.T, in string, extra ...string) {
	t.Helper()
	out, r := sanitized(t, in, testKey, extra...)
	if left := remaining(t, out, r, amplifiedSerial); len(left) != 0 {
		t.Errorf("the serial is left in the output")
	}
	if v := runVerify(t, "--in", out); v.code != 0 && v.code != 1 {
		t.Errorf("verify of the output: exit %d (%q), want it scanned", v.code, v.stderr)
	}
}

// lastLine is the last line text holds.
func lastLine(text string) string {
	lines := strings.Split(strings.TrimRight(text, "\n"), "\n")
	return lines[len(lines)-1]
}

// A capture directory's headers are bounded per list, request and response apart, on one line and on every line
// together, so many small ones are refused before they take memory far past the file's. The per-list bound is held
// at its own number here for the response list; the request list, and the lists not summed, with it lowered.
func TestDirHeaderBounds(t *testing.T) {
	// The lines are read only until the bound is passed, so a file of twice the headers allocates as much as one at
	// it, the race detector's share included.
	t.Run("response headers in all past the bound", func(t *testing.T) {
		in := amplifier{lines: 2 * listHeaders / 2048, resp: 2048}.write(t)
		wantBoundedRefusal(t, in, 14*uint64(fileSize(t, in, "requests.jsonl"))+32<<20)
	})
	for _, side := range []string{"request", "response"} {
		set := func(lines, n int) amplifier {
			if side == "request" {
				return amplifier{lines: lines, req: n}
			}
			return amplifier{lines: lines, resp: n}
		}
		t.Run(side+" headers of one line at the bound", func(t *testing.T) {
			wantSanitized(t, set(1, lineHeaders).write(t))
		})
		t.Run(side+" headers of one line past the bound", func(t *testing.T) {
			wantBoundedRefusal(t, set(1, lineHeaders+1).write(t), 64<<20)
		})
	}
}

// A capture the capture tool makes at its defaults, 50,000 requests of some twenty headers each, is never refused.
func TestDirDefaultCapture(t *testing.T) {
	if testing.Short() {
		t.Skip("writes a capture of 50,000 requests")
	}
	wantSanitized(t, amplifier{lines: 49999, resp: 22, limit: 50000}.write(t))
}

// A capture directory's lines are bounded by the request limit its capture.json records, and the session DELETEs a
// run writes past it.
func TestDirLineBounds(t *testing.T) {
	t.Run("at the limit and its DELETEs", func(t *testing.T) {
		wantSanitized(t, amplifier{lines: 7, limit: 5}.write(t))
	})
	t.Run("a line past them", func(t *testing.T) {
		wantBoundedRefusal(t, amplifier{lines: 8, limit: 5}.write(t), 32<<20)
	})
}

// A body is bounded by the limit capture.json records, and at most 64 MiB whatever it records, refused unread; the
// operator raises the ceiling explicitly.
func TestDirBodyBounds(t *testing.T) {
	for name, a := range map[string]amplifier{
		"a body of 512 MiB with no limit recorded": {bigBody: 512 << 20},
		"a body of 512 MiB under a recorded 1 GiB": {bigBody: 512 << 20, maxBody: 1 << 30},
		"a body one byte past the limit it records": {bigBody: int64(len(amplifiedBody)) + 1,
			maxBody: int64(len(amplifiedBody))},
	} {
		t.Run(name, func(t *testing.T) {
			wantBoundedRefusal(t, a.write(t), 32<<20)
		})
	}
	t.Run("a body at the limit it records", func(t *testing.T) {
		wantSanitized(t, amplifier{maxBody: int64(len(amplifiedBody))}.write(t))
	})
	t.Run("a body past 64 MiB under a raised ceiling", func(t *testing.T) {
		if testing.Short() {
			t.Skip("builds a body past 64 MiB")
		}
		in := filepath.Join(t.TempDir(), "capture")
		if err := os.Mkdir(in, 0o700); err != nil {
			t.Fatal(err)
		}
		c := capdir.Capture{Tool: marker.Fixtures.Name(), Start: now, End: now, Target: "https://bmc.amp.example",
			Role: "bmc", Logout: "none", Pass2: "none", Stop: "complete", Limits: capdir.Limits{MaxBody: 1 << 30}}
		w, err := capdir.Create(in, marker.Fixtures, c)
		if err != nil {
			t.Fatal(err)
		}
		typed := [][2]string{{"Content-Type", "application/octet-stream"}}
		r := capdir.Request{Seq: 1, Phase: "crawl", Method: "GET", URL: "/redfish/v1/Blob", Status: 200, Reason: "OK",
			ReqHeaders: [][2]string{}, RespHeaders: typed}
		if r.Body, err = w.Body(1, typed, strings.NewReader(strings.Repeat("\x00", 64<<20+1))); err != nil {
			t.Fatal(err)
		}
		if err := w.Add(r); err != nil {
			t.Fatal(err)
		}
		if err := w.Close(c); err != nil {
			t.Fatal(err)
		}
		raised := fmt.Sprint(64<<20 + 1)
		out, _ := sanitized(t, in, testKey, "--max-body", raised)
		if v := runVerify(t, "--in", out, "--max-body", raised); v.code != 0 && v.code != 1 {
			t.Errorf("verify of the output under the raised ceiling: exit %d (%q)", v.code, v.stderr)
		}
		if v := runVerify(t, "--in", out); v.code != 2 || lastLine(v.stderr) != "tyto capture verify: the input passes a limit" {
			t.Errorf("verify of the output under the default ceiling: exit %d (%q), want 2 for a limit", v.code, v.stderr)
		}
	})
}

// The operator's ceilings are raised, never lowered, and never past what a reader may hold.
func TestDirCeilingFlags(t *testing.T) {
	in := amplifier{}.write(t)
	for _, args := range [][]string{{"--max-body", fmt.Sprint(64<<20 - 1)}, {"--max-body", fmt.Sprint(1<<30 + 1)},
		{"--max-input", fmt.Sprint(4<<30 - 1)}, {"--max-body", "64MiB"}} {
		r := runSanitize(t, append([]string{"--in", in, "--out", filepath.Join(t.TempDir(), "sanitized"), "--key",
			keyFile(t, testKey)}, args...)...)
		if r.code != 2 {
			t.Errorf("%q: exit %d, want 2", args, r.code)
		}
		if v := runVerify(t, append([]string{"--in", in}, args...)...); v.code != 2 {
			t.Errorf("verify %q: exit %d, want 2", args, v.code)
		}
	}
	wantSanitized(t, in, "--max-body", fmt.Sprint(1<<30), "--max-input", fmt.Sprint(int64(1)<<40))
}

// volatile.json is bounded by its size, unread past it, and by its entries, counted before they are decoded.
func TestDirVolatileBounds(t *testing.T) {
	t.Run("a record of many resources at the size bound", func(t *testing.T) {
		// Lowered, as the bound's size is held where the hook sees it and one byte past it is refused below.
		const bound = 64 << 10
		lowerVolatile(t, bound)
		a := amplifier{volatile: volatileOf(t, bound)}
		in := a.write(t)
		if got := fileSize(t, in, "volatile.json"); got != bound {
			t.Fatalf("volatile.json of %d bytes, want %d", got, bound)
		}
		wantSanitized(t, in)
	})
	t.Run("a record one byte past the size bound", func(t *testing.T) {
		a := amplifier{volatile: volatileOf(t, volatileCap+1)}
		wantBoundedRefusal(t, a.write(t), 32<<20)
	})
	t.Run("a record of empty entries, each far smaller than it decodes to", func(t *testing.T) {
		in := amplifier{}.write(t)
		entries := strings.Repeat("{},", 4<<20/3)
		data := `{"complete":false,"resources":[` + entries[:len(entries)-1] + "]}\n"
		if err := os.WriteFile(filepath.Join(in, "volatile.json"), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
		wantBoundedRefusal(t, in, 4*uint64(len(data))+64<<20)
	})
}

// A directory with no usable marker is refused before anything else of it is read.
func TestDirMarkerFirst(t *testing.T) {
	a := amplifier{lines: 1024, req: 1025, unmarked: true}
	in := a.write(t)
	var r ran
	n := allocated(func() {
		r = runCommand(t, "--in", in, "--out", filepath.Join(t.TempDir(), "sanitized"), "--key", keyFile(t, testKey))
	})
	if r.code != 2 || !strings.Contains(r.stderr, "no usable marker") {
		t.Errorf("exit %d (%q), want 2 for the marker", r.code, r.stderr)
	}
	if size := uint64(fileSize(t, in, "requests.jsonl")); n > size {
		t.Errorf("refusing allocated %d bytes, past the %d of requests.jsonl", n, size)
	}
	t.Run("negative: a marked directory is read past its marker", func(t *testing.T) {
		wantSanitized(t, amplifier{lines: 1, req: 1}.write(t))
	})
}
