// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"crypto/md5"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sineferro/tyto/internal/format/capdir"
)

// fourHex finds what a context must never show of an identifier-shaped run: four hex digits, or two pairs
// across a separator.
var fourHex = regexp.MustCompile(`[0-9A-Fa-f]{2}[:-]?[0-9A-Fa-f]{2}`)

// jsonText is v as JSON text.
func jsonText(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// argued is a body holding each named value as an element of one DMTF-named array, and each name's pointer
// there, so a value no rule reads is shown at its own place.
func argued(t *testing.T, named map[string]string) (string, map[string]string) {
	t.Helper()
	at := map[string]string{}
	var values []string
	for i, k := range slices.Sorted(maps.Keys(named)) {
		at[k] = fmt.Sprintf("/%s/%d", residueArray, i)
		values = append(values, named[k])
	}
	return jsonText(t, map[string][]string{residueArray: values}), at
}

// matchers are the matchers of fs.
func matchers(fs []reportFinding) []string {
	var out []string
	for _, f := range fs {
		out = append(out, f.Matcher)
	}
	slices.Sort(out)
	return out
}

// ruleMatching holds how member names find their rules: annotations whole, dotted names by digit runs and last
// part, suffix rules past trailing digits alone.
func ruleMatching(t *testing.T) {
	t.Run("rules read dotted names by digit runs and trailing digits, annotations whole", func(t *testing.T) {
		const ctx = "/redfish/v1/$metadata#RvThing.RvThing"
		body := `{"@odata.context": "` + ctx + `", "Note": "` + ctx + `", "Attributes": {"SysLog.12.Server10":` +
			` "203.0.113.85", "NIC.1.MACAddressCafe": "RVNICCAFE01", "CurrentNIC.1.MACAddress3": "02:00:00:C1:D2:E8"},` +
			` "MACAddress12": "02:00:00:C1:D2:E9"}`
		out, _ := sanitized(t, small(t, nil, jsonAt(sys, body)), testKey)
		doc := decoded(t, bodyFor(t, out, sys))
		if g := stringAt(t, doc, "/Note"); g != ctx {
			t.Errorf("a value equal to an @odata.context became %q: the annotation was collected", g)
		}
		if findingIn(reportOf(t, out), fileOf(t, out, sys), func(f reportFinding) bool { return f.Kind == "kept" }) {
			t.Errorf("the @odata.context value was collected and kept: %+v", reportOf(t, out).Findings)
		}
		if g := stringAt(t, doc, "/Attributes/SysLog.12.Server10"); !inReserved(g) {
			t.Errorf("SysLog.12.Server10 became %q, want an IP pseudonym", g)
		}
		// A value no shape: one a MAC rule took would be replaced, as a serial.
		if g := stringAt(t, doc, "/Attributes/NIC.1.MACAddressCafe"); g != "RVNICCAFE01" {
			t.Errorf("a name ending in hex letters after a suffix rule became %q", g)
		}
		for p, v := range map[string]string{"/Attributes/CurrentNIC.1.MACAddress3": "02:00:00:C1:D2:E8",
			"/MACAddress12": "02:00:00:C1:D2:E9"} {
			if g := stringAt(t, doc, p); !isMacPseudonym(v, g) {
				t.Errorf("%s became %q, want a MAC pseudonym", p, g)
			}
		}
	})
}

// schemaBodies holds that the JSON Schema keywords stop a rule at their object alone, and that a body named a
// schema by its URL or its root is verbatim whatever its members.
func schemaBodies(t *testing.T) {
	t.Run("in a live body a rule is inherited whatever schema keywords an object holds", func(t *testing.T) {
		objects := map[string]string{"Ref": `{"$ref": "#/definitions/RvRef"}`, "Any": `{"anyOf": [{"$ref": "#/x/RvAny"}]}`,
			"Props": `{"properties": {"x": {"description": "RvPropText"}}}`, "After": `{"a": {}, "b": 1, "type": "RvAfterText"}`,
			"Valued": `{"Mode": "type", "Text": "RvValuedText"}`, "Escaped": `{"` + "\\" + `u0074ype": "RvEscapedText"}`}
		var members []string
		for _, k := range slices.Sorted(maps.Keys(objects)) {
			members = append(members, quoted(k)+`: {"Password": `+objects[k]+`}`)
		}
		out, r := sanitized(t, small(t, nil, jsonAt(sys, `{"Oem": {`+strings.Join(members, ", ")+`}}`)), testKey)
		texts := []string{"RvRef", "RvAny", "RvPropText", "RvAfterText", "RvValuedText", "RvEscapedText"}
		if left := remaining(t, out, r, texts...); len(left) > 0 {
			t.Errorf("strings under a secret's member name were kept: %q", left)
		}
	})
	t.Run("a Schemas URL makes any body verbatim; a root naming its schema elsewhere makes a resource", func(t *testing.T) {
		base39 := strings.Repeat("zQ7", 13)
		member := `"SerialNumber": {"description": "The unit serial text", "readonly": true}, "default": 9988776650`
		const plainURL = "/redfish/v1/Schemas/RvPlain.json"
		plain := `{"$schema": "https://schemas.example/` + base39[:21] + "/" + base39[:19] + `", "title": "RvPlain",` +
			` "SerialNumber": {"description": "The plain serial text"}, "default": 9988776651}`
		rooted := map[string]string{
			"/redfish/v1/Managers/1/Oem/S1": `{"$schema": "https://rvschemahost.example/x", ` + member + `}`,
			"/redfish/v1/Managers/1/Oem/S2": `{"$id": "https://rvschemahost.example/RvId", ` + member + `}`,
			"/redfish/v1/Managers/1/Oem/S3": `{"title": "RvLater", ` + member + `, "$schema": "https://rvschemahost.example/x"}`,
		}
		rs := []served{jsonAt(sys, `{"SerialNumber": 9988776651, "Description": "The plain serial text"}`),
			jsonAt(plainURL, plain)}
		for _, u := range slices.Sorted(maps.Keys(rooted)) {
			rs = append(rs, jsonAt(u, rooted[u]))
		}
		out, _ := sanitized(t, small(t, nil, rs...), testKey)
		report := reportOf(t, out)
		if g := stringAt(t, decoded(t, bodyFor(t, out, sys)), "/Description"); g != "The plain serial text" {
			t.Errorf("text a verbatim body's rule-named member holds was collected: %q", g)
		}
		file := fileOf(t, out, plainURL)
		if got := string(bodyFor(t, out, plainURL)); got != plain || noticeIn(report, file, "schema") {
			t.Errorf("%s, verbatim, became %q, or was noticed", plainURL, got)
		}
		if !findingIn(report, file, func(f reportFinding) bool { return f.Kind == "kept" }) {
			t.Errorf("%s: the original number it keeps is not reported", plainURL)
		}
		if findingIn(report, file, func(f reportFinding) bool { return f.Matcher == "base64" }) {
			t.Errorf("%s: a run broken by / in its schema URL is reported", plainURL)
		}
		for u, body := range rooted {
			got := string(bodyFor(t, out, u))
			if got == body || strings.Contains(got, "The unit serial text") || !noticeIn(report, fileOf(t, out, u), "schema") {
				t.Errorf("%s became %q; want it swept as a resource, with a notice", u, got)
			}
		}
	})
}

// verbatimLinks holds that a link found in a verbatim document is swept as the document is.
func verbatimLinks(t *testing.T) {
	t.Run("a link found in a registry is swept like the registry", func(t *testing.T) {
		const (
			reg = "/redfish/v1/Registries/RvLinks"
			uri = "https://rvlinkhost13/redfish/v1/Registries/RvLinks.json"
		)
		req := capdir.Request{Seq: 1, Phase: "crawl", Method: "GET", URL: reg, Status: 200, Reason: "OK",
			ReqHeaders: [][2]string{}, RespHeaders: [][2]string{{"Content-Type", "application/json"}}}
		in := captureOf(t, func(c *capdir.Capture) { c.Target = "https://rvlinkhost13" }, req,
			`{"Location": [{"Uri": "`+uri+`"}]}`, func(w *capdir.Writer) {
				if err := w.AddLink(capdir.Link{From: reg, Pointer: "/Location/0/Uri", Raw: uri,
					Key: uri, Action: "external"}); err != nil {
					t.Fatal(err)
				}
			})
		out, _ := sanitized(t, in, testKey)
		d := openCapture(t, out)
		if len(d.Links) != 1 || strings.Contains(d.Links[0].Raw, "rvlinkhost13") {
			t.Fatalf("links %+v; want the link's host replaced", d.Links)
		}
		if body := string(bodyOf(t, d, 0)); !strings.Contains(body, d.Links[0].Raw) {
			t.Errorf("the link %q no longer reads as the registry's %s", d.Links[0].Raw, body)
		}
	})
}

// wordPlaces holds where a word stands and where it is replaced: never an array's, at
// capture.json's classed places, its review pointers masked, its vocabulary bounded.
func wordPlaces(t *testing.T) {
	t.Run("words come from a vocabulary member's own value alone, never an array's", func(t *testing.T) {
		in := small(t, nil,
			jsonAt("/redfish/v1/Chassis/1", `{"Power": {"@odata.id": "/redfish/v1/Chassis/1/Power"}}`),
			jsonAt("/redfish/v1/AccountService/Accounts/1", classify("Id", "1", "UserName", "Power")),
			jsonAt(sys, `{"AssetTag": "Power", "HostName": "rvarrayvendor", "Description": "Power for rvarrayvendor"}`),
			jsonAt(sys+"/Processors/1", `{"Manufacturer": ["rvarrayvendor"]}`))
		out, _ := sanitized(t, in, testKey)
		if g := stringAt(t, decoded(t, bodyFor(t, out, sys)), "/Description"); !strings.HasPrefix(g, "Power for ") ||
			strings.Contains(g, "rvarrayvendor") {
			t.Errorf("free text became %q; want the vocabulary word left and the name no array makes a word swept", g)
		}
	})
	t.Run("a word at capture.json's target and TLS subject is replaced there, its classed places", func(t *testing.T) {
		in := small(t, func(c *capdir.Capture) {
			c.Target = "https://Thermal"
			c.TLS = capdir.TLSFacts{Version: "TLS 1.3", Cipher: "x", LeafSHA256: strings.Repeat("ab", 32),
				Subject: "CN=Storage", Issuer: "CN=Storage"}
		}, jsonAt(sys, `{"Thermal": {"a": 1}, "Storage": {"b": 1}}`))
		out, _ := sanitized(t, in, testKey)
		c := openCapture(t, out).Capture
		if strings.Contains(c.Target, "Thermal") || strings.Contains(c.TLS.Subject, "Storage") {
			t.Errorf("target %q, subject %q; want the words replaced at their classed places", c.Target, c.TLS.Subject)
		}
	})
	t.Run("a word's review pointer hides the other originals in it", func(t *testing.T) {
		in := small(t, nil,
			jsonAt("/redfish/v1/Chassis/1", `{"Power": {"@odata.id": "/redfish/v1/Chassis/1/Power"}, "AssetTag": "RVSER16401"}`),
			jsonAt(sys, `{"Oem": {"RVSER16401": {"UserName": "Power"}}}`))
		out, _ := sanitized(t, in, testKey)
		r, file := reportOf(t, out), fileOf(t, out, sys)
		if !slices.Contains(r.Review, reviewLine{file, "/Oem/<match>/UserName"}) {
			t.Errorf("review %+v; want the word's place with the serial above it hidden", r.Review)
		}
	})
	t.Run("more vocabulary values than the member names allowed are refused, exit 2", func(t *testing.T) {
		var b strings.Builder
		b.WriteString(`{"Members": [`)
		for i := range 1<<20 + 1 {
			if i > 0 {
				b.WriteByte(',')
			}
			fmt.Fprintf(&b, `{"Manufacturer": "w%d"}`, i)
		}
		b.WriteString(`]}`)
		in := small(t, nil, jsonAt(sys, b.String()))
		refused(t, "too many vocabulary values", "--in", in, "--out", t.TempDir()+"/out", "--key", keyFile(t, testKey))
	})
}

// findingPlaces holds how a place is known: two matchers at one offset are two, a view of escapes is one place
// at its offset as written, and a kept original is never a scan finding where both stand.
func findingPlaces(t *testing.T) {
	t.Run("places are told by offset as written and matcher", func(t *testing.T) {
		const both = "0123456789abcdefABCDEF0123456789abcdefAB"
		der := pemDER(t, fixedCert(t, pkix.Name{CommonName: "rvprint.small.example"}))
		digest := sha256.Sum256(der)
		body := jsonText(t, map[string]any{"CertificateString": string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE",
			Bytes: der})), "HostName": "rvoemhost7", "MACAddress": "02:00:00:E1:F2:A4",
			residueArray: []string{"/redfish/v1/Systems/a%20b#/Oem/rvoemhost7"},
			"Oem": map[string]any{"rvoemhost7": map[string]any{"a": 1}, "nic 02:00:00:E1:F2:A4": map[string]any{"b": 1},
				colonPairs(hex.EncodeToString(digest[:])): map[string]any{"c": 1}}})
		// Shapes the scan reports are collected outside a verbatim document, so they sit in one.
		shapes := jsonText(t, map[string][]string{residueArray: {both, "x%20y 0E:11:22:33:44:91",
			"x%20y 06%3A39%3A71%3A11%3A22%3A33"}})
		out, _ := sanitized(t, small(t, nil, jsonAt(sys, body), jsonAt(shapeSchema, shapes)), testKey)
		r, file, doc := reportOf(t, out), fileOf(t, out, sys), fileOf(t, out, shapeSchema)
		if got := matchers(placesIn(r, doc, "/MessageArgs/0")); !slices.Equal(got, []string{"base64", "hex"}) {
			t.Errorf("/Both: matchers %v, want base64 and hex at one offset as two findings", got)
		}
		for p, offset := range map[string]int{"/MessageArgs/1": 6, "/MessageArgs/2": 6} {
			f := placesIn(r, doc, p)
			if len(f) != 1 || f[0].Offset != offset || f[0].Matcher != "mac" {
				t.Errorf("%s: %+v; want one mac finding at offset %d of the value as written", p, f, offset)
			}
		}
		ref := placesIn(r, file, "/MessageArgs/0")
		if len(ref) != 1 || ref[0].Kind != "kept" || ref[0].Offset != len("/redfish/v1/Systems/a%20b#/Oem/") {
			t.Errorf("/Ref: %+v; want the kept name at its offset as written", ref)
		}
		nic := slices.DeleteFunc(placesIn(r, file, "/Oem/<match>"), func(f reportFinding) bool { return f.Offset != 4 })
		if len(nic) != 1 || nic[0].Kind != "kept" || nic[0].Context != "<match>" {
			t.Errorf("a kept MAC the scan also matches: %+v; want one kept finding, its context <match>", nic)
		}
		cert := func(f reportFinding) bool {
			return f.Pointer == "/Oem/<match>" && f.Kind == "kept" && f.Matcher == "kept-cert"
		}
		if !findingIn(r, file, cert) {
			t.Errorf("a kept certificate fingerprint has no kept cert finding: %+v", r.Findings)
		}
	})
}

// pemDER is the DER of a PEM certificate.
func pemDER(t *testing.T, text string) []byte {
	t.Helper()
	b, _ := pem.Decode([]byte(text))
	if b == nil {
		t.Fatal("not PEM")
	}
	return b.Bytes
}

// scanLabels holds the scan's labelled MACs and matcher names, and what contexts hide, in a verbatim document,
// where the shapes are reported rather than collected.
func scanLabels(t *testing.T) {
	t.Run("a bare MAC needs a label of two letters, one not hex, before : or =, standing apart", func(t *testing.T) {
		quiet := map[string]string{"GluedRight": "MAC:0A1B2C3D4E5Fg", "NoSeparator": "MACx0A1B2C3D4E5F",
			"Dash": "MAC-0A1B2C3D4E5F", "HexLabel": "DEAD:0A1B2C3D4E5F", "GluedLeft": "7MAC:0A1B2C3D4E5F",
			"OneLetter": " M:0A1B2C3D4E5F", "Uuid": "6c1b0a3e-1f2d-4c5b-AEAC-0a1b2c3d4e5f"}
		loud := map[string]string{"Equals": "MAC=0A1B2C3D4E5F", "Colon": "NIC MAC:0A1B2C3D4E5F", "Lower": "mac:0A1B2C3D4E61",
			"Mixed": "Mac=0A1B2C3D4E62", "Hw": "HWaddr:0A1B2C3D4E63"}
		all := maps.Clone(quiet)
		maps.Copy(all, loud)
		body, ptr := argued(t, all)
		out, _ := sanitized(t, small(t, nil, jsonAt(shapeSchema, body)), testKey)
		r, file := reportOf(t, out), fileOf(t, out, shapeSchema)
		for k := range quiet {
			if f := placesIn(r, file, ptr[k]); slices.ContainsFunc(f, func(f reportFinding) bool { return f.Matcher == "mac" }) {
				t.Errorf("%s: %+v; want no MAC finding", k, f)
			}
		}
		for k, v := range loud {
			f := placesIn(r, file, ptr[k])
			if len(f) != 1 || f[0].Matcher != "mac" || f[0].Offset != strings.Index(v, "0A1B") {
				t.Errorf("%s: %+v; want the labelled MAC", k, f)
			}
		}
	})
	t.Run("the matchers are named, a dotted MAC's and a UUID's included", func(t *testing.T) {
		body, ptr := argued(t, map[string]string{"Dots": "0e11.2233.4459", "Ident": "6c1b0a3e-1f2d-4c5b-9a8e-7d6c5b4a3f31"})
		out, _ := sanitized(t, small(t, nil, jsonAt(shapeSchema, body)), testKey)
		r, file := reportOf(t, out), fileOf(t, out, shapeSchema)
		if got := matchers(placesIn(r, file, ptr["Dots"])); !slices.Equal(got, []string{"mac"}) {
			t.Errorf("a dotted MAC: matchers %v", got)
		}
		if got := matchers(placesIn(r, file, ptr["Ident"])); !slices.Equal(got, []string{"uuid"}) {
			t.Errorf("a UUID: matchers %v", got)
		}
	})
	t.Run("a context hides long pair runs, pseudonym-shaped bare runs and runs its window cuts", func(t *testing.T) {
		h31 := "0123456789abcdef0123456789abcde"
		dashed := "012-345-678-9ab-cde-f01-234-567"
		pad := strings.Repeat(" ", 10)
		values := map[string]string{"Seven": "id 00:11:22:33:44:55:66 near 0E:11:22:33:44:92",
			"Bare": "b 0200005A1122 near 0E:11:22:33:44:93", "Left": h31 + pad + "0E:11:22:33:44:94",
			"Right": "0E:11:22:33:44:95" + pad + h31, "Dashed": "0E:11:22:33:44:96" + pad + dashed}
		body, ptr := argued(t, values)
		out, _ := sanitized(t, small(t, nil, jsonAt(shapeSchema, body)), testKey)
		r, file := reportOf(t, out), fileOf(t, out, shapeSchema)
		// A run of seven pairs is no MAC, but no pair of it shows.
		if f := placesIn(r, file, ptr["Seven"]); len(f) != 1 || f[0].Context != "id <match> near <match>" {
			t.Errorf("/Seven: %+v; want its one finding's context to hide the seven pairs whole", f)
		}
		for k := range values {
			f := placesIn(r, file, ptr[k])
			if len(f) == 0 {
				t.Errorf("/%s: no finding", k)
			}
			for _, x := range f {
				if fourHex.MatchString(strings.ReplaceAll(x.Context, "<match>", "")) {
					t.Errorf("/%s: context %q shows part of a hex run", k, x.Context)
				}
			}
		}
	})
}

// freeTextForms holds the free text read for shapes: a dotted boot option, and a padded address alone.
func freeTextForms(t *testing.T) {
	t.Run("a dotted boot option is read, and a padded address alone becomes a padded pseudonym", func(t *testing.T) {
		out, _ := sanitized(t, small(t, nil, jsonAt(sys+"/Bios", `{"Attributes": {"BIOS.Setup.1-1.BootOption1":`+
			` "UEFI PXE (MAC:020000D1E2A1)"}}`), jsonAt(sys, classify("DisplayName", "Port 203.000.113.131"))), testKey)
		if g := stringAt(t, decoded(t, bodyFor(t, out, sys+"/Bios")), "/Attributes/BIOS.Setup.1-1.BootOption1"); !regexp.
			MustCompile(`^UEFI PXE \(MAC:0200005A[0-9A-F]{4}\)$`).MatchString(g) {
			t.Errorf("a dotted boot option became %q", g)
		}
		if g := stringAt(t, decoded(t, bodyFor(t, out, sys)), "/DisplayName"); !regexp.
			MustCompile(`^Port (192\.000\.002|198\.051\.100)\.[0-9]{3}$`).MatchString(g) {
			t.Errorf("a padded address alone became %q, want a padded IP pseudonym", g)
		}
	})
}

// embeddedDepth holds how far embedded JSON is read and what it gives the string holding it.
func embeddedDepth(t *testing.T) {
	t.Run("embedded JSON is read two deep, gives its identifiers alone, and a word at its place", func(t *testing.T) {
		three := jsonText(t, map[string]string{"SerialNumber": "RVSER21803"})
		two := jsonText(t, map[string]string{"SerialNumber": "RVSER21802", "Inner": three})
		one := jsonText(t, map[string]string{"Next": two, "UserName": "Power"})
		blob := jsonText(t, map[string]string{"Hash": strings.Repeat("9f86d081", 8)})
		in := small(t, nil, jsonAt("/redfish/v1/Chassis/1", `{"Power": {"@odata.id": "/redfish/v1/Chassis/1/Power"}}`),
			jsonAt(sys, jsonText(t, map[string]any{"Oem": map[string]string{"One": one, "Blob": blob}})))
		out, _ := sanitized(t, in, testKey)
		doc := decoded(t, bodyFor(t, out, sys))
		lone := decoded(t, []byte(stringAt(t, doc, "/Oem/One")))
		if g := stringAt(t, lone, "/UserName"); !userForm.MatchString(g) {
			t.Errorf("a word account in embedded JSON, at its classed place, became %q", g)
		}
		ltwo := decoded(t, []byte(stringAt(t, lone, "/Next")))
		if g := stringAt(t, ltwo, "/SerialNumber"); g == "RVSER21802" || !sameShape("RVSER21802", g) {
			t.Errorf("a serial two deep became %q, want a pseudonym", g)
		}
		if g := stringAt(t, decoded(t, []byte(stringAt(t, ltwo, "/Inner"))), "/SerialNumber"); g != "RVSER21803" {
			t.Errorf("a serial three deep became %q; embedded JSON is read two deep", g)
		}
		if f := placesIn(reportOf(t, out), fileOf(t, out, sys), "/Oem/<match>"); len(f) == 0 {
			t.Error("a hash in a string holding JSON is exempt: a keep member inside it exempts nothing outside")
		}
	})
}

// keepAnyValue holds that a keep member exempts its own string whatever it starts with.
func keepAnyValue(t *testing.T) {
	t.Run("MenuPath exempts its shapes in any value", func(t *testing.T) {
		out, _ := sanitized(t, small(t, nil, jsonAt(sys, classify("MenuPath", "at 0E:11:22:33:44:97"))), testKey)
		if f := slices.DeleteFunc(slices.Clone(reportOf(t, out).Findings), func(f reportFinding) bool {
			return f.File != fileOf(t, out, sys)
		}); len(f) > 0 {
			t.Errorf("MenuPath is reported: %+v", f)
		}
	})
}

// reasonKept holds that a volatile reason equal to an original is kept and reported there.
func reasonKept(t *testing.T) {
	t.Run("a volatile reason equal to an original is a kept finding there", func(t *testing.T) {
		req := capdir.Request{Seq: 1, Phase: "crawl", Method: "GET", URL: sys, Status: 200, Reason: "OK",
			ReqHeaders: [][2]string{}, RespHeaders: [][2]string{{"Content-Type", "application/json"}}}
		in := captureOf(t, nil, req, `{"SerialNumber": "media"}`, func(w *capdir.Writer) {
			res := []capdir.Refetch{{URL: sys, First: 1, Second: 2, Status: 200, Reason: "media"}}
			if err := w.Volatile(capdir.Volatile{Complete: true, Resources: res}); err != nil {
				t.Fatal(err)
			}
		})
		out, _ := sanitized(t, in, testKey)
		if f := placesIn(reportOf(t, out), "volatile.json", "/resources/0/reason"); len(f) != 1 || f[0].Kind != "kept" ||
			f[0].Matcher != "kept-serial" {
			t.Errorf("the reason: %+v; want one kept serial finding", f)
		}
	})
}

// keyed says whether p is a pseudonym of o drawn by the key: o's shape, and another key's pseudonym of o differs.
func keyed(o, p, q string) bool { return p != o && sameShape(o, p) && q != p && sameShape(o, q) }

// urlHosts holds that every URL value has its host classed, its userinfo and query values redacted, whatever
// its scheme or form; an image's path, or a relative image, is an image pseudonym.
func urlHosts(t *testing.T) {
	t.Run("every URL value loses its host, userinfo and query values; an image's path is a pseudonym", func(t *testing.T) {
		images := map[string]string{
			"CD":  "https://rvuser95:rvpass95secret@203.0.113.95/iso/install.iso?token=rvtoken95abcdef",
			"CD2": "//rvsmbhost95/share/install.iso", "CD3": "rvnfshost95.example:/export/install.iso",
			"CD4": "HTTPS://RVUPPERHOST95.example/install.iso", "CD5": "nfs://rvnfs95/export/install.iso",
			"USB": "install.iso"}
		var rs []served
		for _, k := range slices.Sorted(maps.Keys(images)) {
			rs = append(rs, jsonAt("/redfish/v1/Managers/1/VirtualMedia/"+k,
				classify("@odata.type", "#VirtualMedia.v1_6_0.VirtualMedia", "Image", images[k])))
		}
		rs = append(rs, jsonAt(sys, `{"Boot": {"HttpBootUri": "http://rvboothost14.example/boot.efi"}, "Oem": {"Rv":`+
			` {"Share": "nfs://rvnfs14/export", "Mail": "smtp://relay.rvcorp14.example:25"}}}`))
		out, r := sanitized(t, small(t, nil, rs...), testKey)
		if left := remaining(t, out, r, "rvuser95", "rvpass95secret", "rvtoken95abcdef", "203.0.113.95", "rvsmbhost95",
			"rvnfshost95", "rvupperhost95", "rvnfs95", "rvboothost14", "rvnfs14", "rvcorp14"); len(left) > 0 {
			t.Errorf("URL hosts or credentials remain: %q", left)
		}
		for k, v := range images {
			g := stringAt(t, decoded(t, bodyFor(t, out, "/redfish/v1/Managers/1/VirtualMedia/"+k)), "/Image")
			path, _, _ := strings.Cut(g, "?")
			if strings.Contains(g, "install.iso") || !strings.HasSuffix(path, ".iso") || k == "USB" && !imageForm(v, g) {
				t.Errorf("Image %s became %q; want its path an image pseudonym, its extension kept", k, g)
			}
		}
	})
}

// everyClassGone holds the planted values of every class absent from the output, report and stdout, and
// its serial pseudonyms drawn by the key.
func everyClassGone(t *testing.T, out string, r ran, in string, gone []string) {
	t.Helper()
	if left := remaining(t, out, r, gone...); len(left) > 0 {
		t.Errorf("planted values remain in the output, its report or what the run printed: %q", left)
	}
	other, _ := sanitized(t, in, otherKey)
	a, b := decoded(t, bodyFor(t, out, sys)), decoded(t, bodyFor(t, other, sys))
	for p, v := range map[string]string{"/Oem/Contoso/ExpressServiceCode": "40819273651",
		"/Oem/Contoso/EntitlementID": "RVENT0042ABCD",
		"/Oem/Contoso/LicenseList/0": "RVLIC9001XYZ"} {
		if g, h := stringAt(t, a, p), stringAt(t, b, p); !keyed(v, g, h) {
			t.Errorf("%s: %q and, under another key, %q; want pseudonyms the key draws", p, g, h)
		}
	}
}

// liveSchemas holds that a live resource is sanitized whatever schema words it holds.
func liveSchemas(t *testing.T) {
	t.Run("a live resource with a root $id or $schema, or schema words anywhere, is sanitized", func(t *testing.T) {
		in := small(t, nil,
			jsonAt(sys, `{"$id": "x", "@odata.type": "#ComputerSystem.v1_29_0.ComputerSystem", "SerialNumber": "RVSER32001"}`),
			jsonAt(sys+"/2", `{"$schema": "x", "@odata.id": "/redfish/v1/Systems/1/2", "SerialNumber": "RVSER32002"}`),
			jsonAt(sys+"/3", `{"title": "x", "Oem": {"$id": "y"}, "SerialNumber": "RVSER32003"}`),
			jsonAt(sys+"/4", `{"Password": {"type": "plain", "Value": "rvpw31secret"}, "Oem": {"SerialNumber":`+
				` {"type": "str", "Value": "RVSER31001"}}, "NameServers": [{"type": "static", "Value": "rvdns31.example"}],`+
				` "Inline": {"Password": {"type": ["string", "null"]}}}`),
			jsonAt(sys+"/5", `{"type": "x", "Password": "rvpw34secret", "SerialNumber": "RVSER34001"}`))
		out, r := sanitized(t, in, testKey)
		if left := remaining(t, out, r, "RVSER32001", "RVSER32002", "RVSER32003", "rvpw31secret", "RVSER31001", "rvdns31",
			"rvpw34secret", "RVSER34001"); len(left) > 0 {
			t.Errorf("a live resource kept %q", left)
		}
		if v, _ := valueAt(decoded(t, bodyFor(t, out, sys+"/4")), "/Inline/Password/type"); jsonText(t, v) ==
			`["string","null"]` {
			t.Error("strings under a secret's member name, in an object holding a schema keyword, were kept")
		}
	})
}

// encodedVerbatim holds that a gzip registry is decoded, swept and re-encoded like any body.
func encodedVerbatim(t *testing.T) {
	t.Run("a gzip body at a verbatim URL is decoded, its original replaced, and re-encoded", func(t *testing.T) {
		var gz bytes.Buffer
		zw := gzip.NewWriter(&gz)
		if _, err := zw.Write([]byte(`{"SystemId": "RVSER91401"}`)); err != nil || zw.Close() != nil {
			t.Fatal(err)
		}
		const reg = "/redfish/v1/Registries/RvGz.json"
		in := small(t, nil, jsonAt(sys, classify("SerialNumber", "RVSER91401")),
			served{reg, gz.String(), [][2]string{{"Content-Type", "application/json"}, {"Content-Encoding", "gzip"}}})
		out, r := sanitized(t, in, testKey)
		d := openCapture(t, out)
		i := lineOf(t, d, reg)
		pseudo := stringAt(t, decoded(t, bodyFor(t, out, sys)), "/SerialNumber")
		got, err := gunzipped(bodyOf(t, d, i))
		if r.code != 0 || err != nil || string(got) != `{"SystemId": "`+pseudo+`"}` || pseudo == "RVSER91401" {
			t.Errorf("exited %d, the registry decodes to %q (%v); want its serial replaced, no finding", r.code, got, err)
		}
	})
}

// neverWords holds that an IP or UUID equal to a Manufacturer value is no word.
func neverWords(t *testing.T) {
	t.Run("an IP or UUID equal to a vocabulary value is swept everywhere", func(t *testing.T) {
		const uuid, ip = "3c7e2a91-5b4d-4e6f-8a1b-2c3d4e5f6a94", "203.0.113.94"
		in := small(t, nil,
			jsonAt("/redfish/v1/Chassis/1", `{"`+ip+`": 1}`),
			jsonAt(sys+"/2", `{"Manufacturer": "`+uuid+`", "UUID": "`+uuid+`", "Id": "`+uuid+`", "Note": "u `+uuid+`"}`),
			jsonAt(sys+"/3", `{"Manufacturer": "`+ip+`", "Address": "`+ip+`", "Name": "`+ip+`", "Note": "at `+ip+`"}`))
		out, _ := sanitized(t, in, testKey)
		d, report := openCapture(t, out), reportOf(t, out)
		for i, p := range map[int][]string{1: {"/Id", "/Note"}, 2: {"/Name", "/Note"}} {
			doc := bodyAt(t, d, i)
			for _, ptr := range p {
				if g := stringAt(t, doc, ptr); strings.Contains(g, uuid) || strings.Contains(g, ip) {
					t.Errorf("line %d %s kept %q", i, ptr, g)
				}
			}
			inFile := func(e reviewLine) bool { return e.File == d.Requests[i].Body.File }
			if slices.ContainsFunc(report.Review, inFile) {
				t.Errorf("line %d, holding no word, is listed for review: %+v", i, report.Review)
			}
		}
	})
	t.Run("vocabulary values past the collected bytes allowed are refused, exit 2", func(t *testing.T) {
		var b strings.Builder
		b.WriteString(`{"Members": [`)
		for i := range 270 {
			if i > 0 {
				b.WriteByte(',')
			}
			id := hex.EncodeToString([]byte{byte(i >> 8), byte(i), 0, 0})
			b.WriteString(`{"Manufacturer": "` + strings.Repeat(string(rune('a'+i%26)), 64000-8) + id + `"}`)
		}
		b.WriteString(`]}`)
		refused(t, "vocabulary over the collected bytes", "--in", small(t, nil, jsonAt(sys, b.String())), "--out",
			t.TempDir()+"/out", "--key", keyFile(t, testKey))
	})
}

// strictReport holds the report's exact keys and that no hash of a matched text, whole or cut, is in it.
func strictReport(t *testing.T, report []byte, texts []string) {
	t.Helper()
	var top map[string]json.RawMessage
	if err := json.Unmarshal(report, &top); err != nil {
		t.Fatal(err)
	}
	wantTop := []string{"counts", "droppedETags", "drops", "findings", "ignored", "outputSha256", "report", "review", "rules",
		"unusedWaivers"}
	if got := slices.Sorted(maps.Keys(top)); !slices.Equal(got, wantTop) {
		t.Errorf("report keys %v, want %v", got, wantTop)
	}
	var fs []map[string]json.RawMessage
	if err := json.Unmarshal(top["findings"], &fs); err != nil || len(fs) == 0 {
		t.Fatalf("findings %s: %v", top["findings"], err)
	}
	wantKeys := []string{"context", "file", "kind", "matcher", "offset", "pointer", "sha256", "waived"}
	for _, f := range fs {
		if got := slices.Sorted(maps.Keys(f)); !slices.Equal(got, wantKeys) {
			t.Errorf("finding keys %v, want %v", got, wantKeys)
		}
	}
	lower := strings.ToLower(string(report))
	for _, s := range texts {
		s1, m5, s256 := sha1.Sum([]byte(s)), md5.Sum([]byte(s)), sha256.Sum256([]byte(s))
		full := hex.EncodeToString(s256[:])
		for _, h := range []string{hex.EncodeToString(s1[:]), hex.EncodeToString(m5[:]), full[:16], full[:32], full} {
			if strings.Contains(lower, h) {
				t.Errorf("the report holds a hash of %q", s)
			}
		}
	}
}

// contextShapes holds that a context hides every shape in its window, those the scan does not report there too.
func contextShapes(t *testing.T) {
	t.Run("a finding's context hides addresses, UUIDs, hex runs and e-mail in its window", func(t *testing.T) {
		const v = "umbrellacorp 10.20.30.40 6c1b0a3e-1f2d-4c5b-9a8e-7d6c5b4a3f40 0123456789abcdef0123456789abcdef ops@rv.example"
		deny := writeTemp(t, "deny.txt", denyWord+"\n")
		out, _ := sanitized(t, small(t, nil, jsonAt(sys, classify("MenuPath", v))), testKey, "--denylist", deny)
		f := slices.DeleteFunc(slices.Clone(reportOf(t, out).Findings), func(f reportFinding) bool {
			return f.File != fileOf(t, out, sys)
		})
		if len(f) != 1 || f[0].Matcher != "denylist" {
			t.Fatalf("/MenuPath: %+v; want the denylist word alone, the keep member's shapes exempt", f)
		}
		for _, s := range []string{"10.20.30.40", "6c1b0a3e", "0123456789abcdef", "ops@rv.example"} {
			if strings.Contains(f[0].Context, s) {
				t.Errorf("the context %q shows %q", f[0].Context, s)
			}
		}
	})
}

// maskedPointers holds that no original shows in a displayed pointer, and the place hash is over the masked one.
func maskedPointers(t *testing.T) {
	t.Run("originals above a kept member name are hidden in every pointer shown", func(t *testing.T) {
		// The residue sits in a verbatim document, where its shape is reported rather than collected.
		body := `{"Oem": {"rvhost93": {"RVSER93001": {"a": "0E:11:22:33:44:98"}}, "rvacct93": {"RVSER93001": 1}}}`
		in := small(t, nil, jsonAt(sys, classify("HostName", "rvhost93", "UserName", "rvacct93", "SerialNumber", "RVSER93001")),
			jsonAt(shapeSchema, body))
		out, r := sanitized(t, in, testKey)
		report := reportOf(t, out)
		var lines []waiverLine
		for _, f := range report.Findings {
			lines = append(lines, waiverFor(f, "reviewed"))
			if f.SHA256 != wantPlaceSum(f.File, f.Pointer, f.Offset, f.Matcher, f.Kind) {
				t.Errorf("finding %+v: its hash is not of its place as shown", f)
			}
		}
		deep := func(f reportFinding) bool { return f.Pointer == "/Oem/<match>/<match>/<match>" }
		if !findingIn(report, fileOf(t, out, shapeSchema), deep) {
			t.Errorf("findings %+v; want the residue at /Oem/<match>/<match>/<match>", report.Findings)
		}
		w := writeTemp(t, "w.jsonl", waivers(lines...))
		again, r2 := sanitized(t, in, testKey, "--waivers", w)
		if r2.code != 0 {
			t.Errorf("the run with its own waivers exited %d", r2.code)
		}
		wdata, err := os.ReadFile(w)
		if err != nil {
			t.Fatal(err)
		}
		all := withReport(t, again)
		firstReport, err := os.ReadFile(defaultReport(out))
		if err != nil {
			t.Fatal(err)
		}
		all["(waivers)"], all["(stdout)"] = wdata, []byte(r.stdout+r.stderr+r2.stdout+r2.stderr)
		all["(report)"] = append(all["(report)"], firstReport...)
		for name, data := range all {
			if name == "(waivers)" || name == "(stdout)" || name == "(report)" {
				for _, v := range []string{"rvhost93", "rvacct93", "RVSER93001"} {
					if bytes.Contains(data, []byte(v)) {
						t.Errorf("%s shows %q", name, v)
					}
				}
			}
		}
	})
}

// macForms holds that any twelve hex digits in a shape member's MAC(...) or after a label are a MAC.
func macForms(t *testing.T) {
	t.Run("twelve hex digits in MAC(...) or after a label are a MAC, whatever their letters or fourth octet", func(t *testing.T) {
		in := small(t, nil, jsonAt(sys, classify(
			"UefiDevicePath", "PciRoot(0x0)/Pci(0x1C,0x0)/MAC(001122334455,0x1)/MAC(AABBCCDDEEFA,0x1)/MAC(0ECE7F5A1123,0x1)",
			"DisplayName", "NIC MAC:001122334477 and 0E:CE:7F:5A:11:22",
			"BootOption3", "PXE (MAC:AABBCCDDEEFB)",
			"Note", "001122334455 AABBCCDDEEFA 0ece7f5a1123 001122334477 aabbccddeefb")))
		out, r := sanitized(t, in, testKey)
		if left := remaining(t, out, r, "001122334455", "aabbccddeefa", "0ece7f5a1123", "001122334477", "aabbccddeefb",
			"0E:CE:7F:5A:11:22"); len(left) > 0 {
			t.Errorf("MACs remain: %q", left)
		}
	})
}

// paddedForms holds the zero-padded address forms collected and swept.
func paddedForms(t *testing.T) {
	t.Run("a padded address under an ip rule and every padding of an original are replaced", func(t *testing.T) {
		in := small(t, nil, jsonAt(sys, classify("Address", "203.000.113.150", "SubnetMask", "255.255.255.0")),
			jsonAt(sys+"/2", classify("Address", "10.20.30.47", "DisplayName", "PXE 010.020.030.046",
				"Note", "010.020.030.047 and 10.020.030.047")))
		out, r := sanitized(t, in, testKey)
		if g := stringAt(t, decoded(t, bodyFor(t, out, sys)), "/Address"); !regexp.MustCompile(
			`^(192\.000\.002|198\.051\.100)\.[0-9]{3}$`).MatchString(g) {
			t.Errorf("a padded address under an ip rule became %q, want a padded IP pseudonym", g)
		}
		if left := remaining(t, out, r, "010.020.030.046", "10.20.30.47", "010.020.030.047", "10.020.030.047"); len(left) > 0 {
			t.Errorf("padded forms remain: %q", left)
		}
	})
	t.Run("URLs of any scheme and every boot option are read; any partition and GUID case", func(t *testing.T) {
		in := small(t, nil,
			jsonAt(sys+"/Bios", `{"Attributes": {"BootOption2": "PXE (MAC:020000D1E2B2)",`+
				` "BootOption12": "PXE (MAC:020000D1E2B3)"}}`),
			jsonAt(sys, classify("Tftp", "tftp://10.20.30.48/boot/02-00-00-D1-E2-B1.cfg", "Https", "https://10.20.30.49/x",
				"UefiDevicePath", "HD(2,GPT,6b3a0c5e-1d2f-4a8b-9c7d-0e1f2a3b4c6e,0x800,0x100)")))
		out, r := sanitized(t, in, testKey)
		if left := remaining(t, out, r, "020000d1e2b2", "020000d1e2b3", "10.20.30.48", "02-00-00-d1-e2-b1", "10.20.30.49",
			"6b3a0c5e-1d2f-4a8b-9c7d-0e1f2a3b4c6e"); len(left) > 0 {
			t.Errorf("originals remain: %q", left)
		}
		g := stringAt(t, decoded(t, bodyFor(t, out, sys)), "/UefiDevicePath")
		if !regexp.MustCompile(`^HD\(2,GPT,5a5a5a5a-[0-9a-f-]{27},0x800,0x100\)$`).MatchString(g) {
			t.Errorf("the second partition's lower-case GUID became %q", g)
		}
	})
}

// embeddedForms holds that embedded JSON with escapes, leading space or an array root is read.
func embeddedForms(t *testing.T) {
	t.Run("embedded JSON with inner escapes, leading space or an array root is read", func(t *testing.T) {
		bs := `\`
		inner := `{"Signature": "UExBTlRFRC1MSUNFTlNFLVNJR05BVFVSRS1FTUJFRERFRC0w` + bs + `/RVSIG1", "SerialNumber": "RVSER` +
			bs + `u00391805", "Password": "rv` + bs + `"pw91806"}`
		in := small(t, nil, jsonAt(sys, `{"Oem": {"Rv": `+classify("Escaped", inner, "Spaced", ` {"SerialNumber": "RVSER21810"}`,
			"Listed", `[{"SerialNumber": "RVSER21811"}]`)+`}}`))
		out, r := sanitized(t, in, testKey)
		doc := decoded(t, bodyFor(t, out, sys))
		e := decoded(t, []byte(stringAt(t, doc, "/Oem/Rv/Escaped")))
		for p, v := range map[string]string{"/Signature": "RVSIG1", "/SerialNumber": "RVSER91805", "/Password": "pw91806"} {
			if g := stringAt(t, e, p); strings.Contains(g, v) {
				t.Errorf("the embedded %s kept %q: %q", p, v, g)
			}
		}
		if left := remaining(t, out, r, "RVSER21810", "RVSER21811", `RVSER91805`, "pw91806", "RVSIG1"); len(left) > 0 {
			t.Errorf("embedded originals remain: %q", left)
		}
	})
}

// registriesByType holds that a body is a registry by its type, not its URL.
func registriesByType(t *testing.T) {
	t.Run("a body of another type is rewritten wherever it is served", func(t *testing.T) {
		bios := func(host string) string { return `{"@odata.type": "#Bios.v1_0_0.Bios", "HostName": "` + host + `"}` }
		in := small(t, nil, jsonAt("/registries/Other.json", bios("rvother223")),
			jsonAt("/redfish/v1/Managers/1/Oem/MoreMessages", bios("rvmore223")))
		out, r := sanitized(t, in, testKey)
		if left := remaining(t, out, r, "rvother223", "rvmore223"); len(left) > 0 {
			t.Errorf("bodies that are no registry kept %q", left)
		}
	})
}

// spareCollected holds that a MAC and address in text no rule names are collected, so not reported there.
func spareCollected(t *testing.T, out string) {
	t.Helper()
	if f := placesIn(reportOf(t, out), fileOf(t, out, sys), "/Oem/<match>/<match>"); len(f) > 0 {
		t.Errorf("the spare MAC and address, collected, are reported: %+v", f)
	}
}

// everySegment holds every class but names and accounts swept from link and request URL segments that equal
// member names, a word's segment kept and listed, a real account swept, every link resolving.
func everySegment(t *testing.T) {
	t.Run("member-name segments of every class but a word's are replaced in every URL", func(t *testing.T) {
		const (
			from    = "/redfish/v1/Chassis/1"
			uuid    = "4d3c2b1a-0f9e-4d8c-8b7a-695847362515"
			ip      = "203.0.113.142"
			secret  = "rvsecret224x"
			session = "RVSESSION224A"
			mac     = "02:00:00:F2:24:01"
			acct    = "rvacct224"
		)
		segs := []string{uuid, ip, secret, mac, "Thermal"}
		body := `{"@odata.id": "` + from + `", "UUID": "` + uuid + `", "Address": "` + ip + `", "Password": "` + secret +
			`", "MACAddress": "` + mac + `", "HostName": "Thermal", "UserName": "` + acct + `", "Session": {"@odata.id":` +
			` "/redfish/v1/SessionService/Sessions/` + session + `"}, "` + session + `": 1, "Acct": {"@odata.id":` +
			` "/redfish/v1/AccountService/Accounts/` + acct + `"}`
		var links []capdir.Link
		for _, s := range segs {
			body += `, "` + s + `": {"@odata.id": "` + from + "/" + s + `"}`
			u := from + "/" + s
			links = append(links, capdir.Link{From: from, Pointer: "/" + s + "/@odata.id", Raw: u, Key: u, Action: "unfetched"})
		}
		body += "}"
		links = append(links, capdir.Link{From: from, Pointer: "/Session/@odata.id", Raw: "/redfish/v1/SessionService/Sessions/" +
			session, Key: "/redfish/v1/SessionService/Sessions/" + session, Action: "unfetched"},
			capdir.Link{From: from, Pointer: "/Acct/@odata.id", Raw: "/redfish/v1/AccountService/Accounts/" + acct,
				Key: "/redfish/v1/AccountService/Accounts/" + acct, Action: "unfetched"})
		req := capdir.Request{Seq: 1, Phase: "crawl", Method: "GET", URL: from, Status: 200, Reason: "OK",
			ReqHeaders: [][2]string{}, RespHeaders: [][2]string{{"Content-Type", "application/json"}}}
		in := captureOf(t, nil, req, body, func(w *capdir.Writer) {
			for _, l := range links {
				if err := w.AddLink(l); err != nil {
					t.Fatal(err)
				}
			}
		})
		out, r := sanitized(t, in, testKey)
		d := openCapture(t, out)
		doc := bodyAt(t, d, 0)
		report := reportOf(t, out)
		for _, class := range []string{"uuid", "ip", "secret", "session", "mac"} {
			if !findingIn(report, d.Requests[0].Body.File, func(f reportFinding) bool {
				return f.Pointer == "/<match>" && f.Kind == "kept" && f.Matcher == "kept-"+class
			}) {
				t.Errorf("no kept %s member name at /<match>: %+v", class, report.Findings)
			}
		}
		if r.code != 1 {
			t.Errorf("exited %d, want 1 for the member names kept", r.code)
		}
		for n, l := range d.Links {
			for _, v := range []string{uuid, ip, secret, session, mac, acct} {
				if strings.Contains(strings.ToLower(l.Raw+l.Key+l.From), strings.ToLower(v)) {
					t.Errorf("link %d keeps %q: %+v", n, v, l)
				}
			}
			if g, ok := valueAt(doc, l.Pointer); !ok || g != l.Raw {
				t.Errorf("link %d: %q at %s in the body, %q in links.jsonl", n, g, l.Pointer, l.Raw)
			}
		}
		if len(d.Links) != len(links) || !strings.HasSuffix(d.Links[4].Raw, "/Thermal") {
			t.Errorf("links %+v; want the word's segment kept", d.Links)
		}
		if !slices.Contains(reportOf(t, out).Review, reviewLine{d.Requests[0].Body.File, "/HostName"}) {
			t.Errorf("review %+v; want the word's classed place listed", reportOf(t, out).Review)
		}
	})
}

// The shipped DMTF vocabulary's file; the tests leave the package directory, so it is made absolute first.
var vocabularyPath = "../../internal/rules/files/dmtf-vocabulary.txt"

// The release and checksum of the vocabulary's names, set when it is vendored. The checksum is set anew when
// the release's enum values join its member names; an empty one fails.
const (
	vocabularyRelease = "2026.2"
	vocabularySHA256  = "2dd477c4248900a724fd0e1139235591ff39f4e6fea37460c1a7a0f13599c1c2"
)

// vocabulary reads the shipped file: a "# DSP8010 <release>" line, a "# sha256 <hex of the name lines>" line,
// then one member name a line.
func vocabulary(t *testing.T) (release, sum string, names map[string]bool) {
	t.Helper()
	data, err := os.ReadFile(vocabularyPath)
	if err != nil {
		t.Fatalf("the shipped vocabulary cannot be read: %v", err)
	}
	head, body, _ := bytes.Cut(data, []byte("\n"))
	second, rest, _ := bytes.Cut(body, []byte("\n"))
	release, _ = strings.CutPrefix(string(head), "# DSP8010 ")
	sum, _ = strings.CutPrefix(string(second), "# sha256 ")
	got := sha256.Sum256(rest)
	if hex.EncodeToString(got[:]) != sum {
		t.Errorf("the vocabulary's names hash to %x, its header says %s", got, sum)
	}
	names = map[string]bool{}
	sc := bufio.NewScanner(bytes.NewReader(rest))
	for sc.Scan() {
		names[sc.Text()] = true
	}
	return release, sum, names
}

// vocabularyPinned holds the shipped vocabulary to its pinned release and checksum, with the names the tests
// rely on and none of theirs.
func vocabularyPinned(t *testing.T) {
	t.Run("the shipped vocabulary is the pinned DMTF release", func(t *testing.T) {
		release, sum, names := vocabulary(t)
		if vocabularyRelease == "" || vocabularySHA256 == "" || release != vocabularyRelease || sum != vocabularySHA256 {
			t.Errorf("release %q and checksum %q; want the pinned %q and %q", release, sum, vocabularyRelease, vocabularySHA256)
		}
		for _, n := range []string{"MessageArgs", "Description", "Status", "Health", "Oem", "Members", "UserName", "HostName",
			"ProcessorSummary", "AccountLockoutThreshold", "Thermal", "Power", "Storage", "Systems", "@odata.id"} {
			if !names[n] {
				t.Errorf("the vocabulary lacks the DMTF name %s", n)
			}
		}
		for _, n := range []string{"RvExtra", "RvVendor", "TraySlot", "sha256", "Planted"} {
			if names[n] {
				t.Errorf("the vocabulary holds %s, no DMTF name", n)
			}
		}
	})
}

// ownFindingsShape checks the pinned own findings without the tool: version 2, no hash field, and every body
// pointer segment <match>, <match>#n, an index, a DMTF annotation or action, or a vocabulary name.
func ownFindingsShape(t *testing.T) {
	t.Run("the fixture's pinned findings show only what the vocabulary allows", func(t *testing.T) {
		_, _, names := vocabulary(t)
		data, err := os.ReadFile(pinnedPath)
		if err != nil {
			t.Fatal(err)
		}
		lines := strings.Split(strings.TrimSpace(string(data)), "\n")
		if lines[0] != `{"waivers": 2}` {
			t.Fatalf("%s starts %q", pinnedPath, lines[0])
		}
		for _, line := range lines[1:] {
			var w map[string]any
			if err := json.Unmarshal([]byte(line), &w); err != nil {
				t.Fatal(err)
			}
			if _, ok := w["sha256"]; ok {
				t.Errorf("an entry holds a sha256: %s", line)
			}
			file, _ := w["file"].(string)
			ptr, _ := w["pointer"].(string)
			if !strings.HasPrefix(file, "bodies/") || ptr == "" {
				continue
			}
			for _, seg := range strings.Split(ptr[1:], "/") {
				if !segmentShown(names, seg) {
					t.Errorf("%s shows the segment %q", file, seg)
				}
			}
		}
	})
}

var maskedSegment = regexp.MustCompile(`^(<match>(#[0-9]+)?|[0-9]+)$`)

// segmentShown says whether a pointer segment may be displayed: masked, an index, or a vocabulary name, an action
// or annotation among them only as listed whole.
func segmentShown(names map[string]bool, seg string) bool {
	return maskedSegment.MatchString(seg) || names[seg]
}

// shownOutside are the displayed texts of a run: the report, what it printed, and a waiver file of its findings.
func shownOutside(t *testing.T, out string, r ran) string {
	t.Helper()
	data, err := os.ReadFile(defaultReport(out))
	if err != nil {
		t.Fatal(err)
	}
	var lines []waiverLine
	for _, f := range reportOf(t, out).Findings {
		lines = append(lines, waiverFor(f, "reviewed"))
	}
	return string(data) + r.stdout + r.stderr + waivers(lines...)
}

// nonDMTFNames holds the word test: a name or account equal to a member name of the capture that no DMTF
// schema names is no word; one equal to a DMTF name is, though the capture has no such member.
func nonDMTFNames(t *testing.T) {
	t.Run("a name or account equal to a member name no DMTF schema has is swept everywhere", func(t *testing.T) {
		const (
			acct = "RvCustom"
			host = "rvcustomhost"
			from = "/redfish/v1/AccountService/Accounts/" + acct
		)
		body := `{"@odata.id": "` + from + `", "Id": "` + acct + `", "Name": "` + acct + `", "UserName": "` + acct +
			`", "HostName": "` + host + `", "Description": "` + acct + ` on ` + host + `", "` + acct + `": {"@odata.id": "` +
			from + `/x"}, "` + host + `": 1}`
		req := capdir.Request{Seq: 1, Phase: "crawl", Method: "GET", URL: from, Status: 200, Reason: "OK",
			ReqHeaders: [][2]string{}, RespHeaders: [][2]string{{"Content-Type", "application/json"}}}
		in := captureOf(t, nil, req, body, func(w *capdir.Writer) {
			if err := w.AddLink(capdir.Link{From: from, Pointer: "/" + acct + "/@odata.id", Raw: from + "/x", Key: from + "/x",
				Action: "unfetched"}); err != nil {
				t.Fatal(err)
			}
		})
		out, r := sanitized(t, in, testKey)
		values := withoutNames(t, withReport(t, out))
		values["(printed)"] = []byte(r.stdout + r.stderr)
		for name, data := range values {
			for _, v := range []string{acct, host} {
				if bytes.Contains(bytes.ToLower(data), []byte(strings.ToLower(v))) {
					t.Errorf("%s keeps %q outside member names", name, v)
				}
			}
		}
		if rv := reportOf(t, out).Review; len(rv) != 0 {
			t.Errorf("review %+v; want none, no word in the capture", rv)
		}
	})
	t.Run("an account equal to a DMTF name the capture never uses is a word", func(t *testing.T) {
		const acct = "Thermal"
		in := small(t, nil, jsonAt("/redfish/v1/AccountService/Accounts/1", classify("Id", acct, "UserName", acct)))
		out, _ := sanitized(t, in, testKey)
		doc := decoded(t, bodyFor(t, out, "/redfish/v1/AccountService/Accounts/1"))
		if stringAt(t, doc, "/Id") != acct || stringAt(t, doc, "/UserName") == acct {
			t.Errorf("Id %q, UserName %q; want the word kept but at its classed place", stringAt(t, doc, "/Id"),
				stringAt(t, doc, "/UserName"))
		}
		file := fileOf(t, out, "/redfish/v1/AccountService/Accounts/1")
		if !slices.Contains(reportOf(t, out).Review, reviewLine{file, "/UserName"}) {
			t.Errorf("review %+v; want the word's classed place", reportOf(t, out).Review)
		}
	})
}

// lateAnnotations holds that a body with an @odata.id or @odata.type anywhere at its root is a resource, and one
// with neither that names its schema outside the schemas is noticed.
func lateAnnotations(t *testing.T) {
	t.Run("a root @odata member late or before $schema makes a body a resource; a nested one does not", func(t *testing.T) {
		member := `"SerialNumber": {"description": "The unit serial text"}`
		live := map[string]string{
			sys + "/a": `{"$id": "x", "Description": "y", "SerialNumber": "RVSER32101",` +
				` "@odata.type": "#ComputerSystem.v1_0_0.ComputerSystem"}`,
			sys + "/b": `{"SerialNumber": "RVSER32102", "@odata.id": "/redfish/v1/Systems/1/b", "$schema": "x"}`}
		schemas := map[string]string{
			sys + "/c": `{"$id": "x", "Nested": {"@odata.id": "/y"}, ` + member + `}`,
			sys + "/d": `{"$id": "x", "@odata.context": "/z", ` + member + `}`}
		rs := []served{jsonAt(sys, `{"Description": "The unit serial text"}`)}
		for _, m := range []map[string]string{live, schemas} {
			for _, u := range slices.Sorted(maps.Keys(m)) {
				rs = append(rs, jsonAt(u, m[u]))
			}
		}
		out, r := sanitized(t, small(t, nil, rs...), testKey)
		if left := remaining(t, out, r, "RVSER32101", "RVSER32102"); len(left) > 0 {
			t.Errorf("live bodies kept %q", left)
		}
		report := reportOf(t, out)
		for _, m := range []map[string]string{live, schemas} {
			for u := range m {
				if got, want := noticeIn(report, fileOf(t, out, u), "schema"), m[u] == schemas[u]; got != want {
					t.Errorf("%s: schema notice %v, want %v", u, got, want)
				}
			}
		}
	})
}

// keyedMembers holds that all-digit member names and annotations or actions with no DMTF term are masked in
// every pointer shown, by both tools, and that DMTF annotations, actions and array indexes stay. An action or an
// annotation shows only when the vocabulary lists it whole. A kept member name is its finding's own match, so it is
// masked even when a pointer could show it.
func keyedMembers(t *testing.T) {
	t.Run("digit member names, foreign annotations and actions are <match>; DMTF ones stay", func(t *testing.T) {
		// The MACs no rule names sit in a verbatim document, where they are reported rather than collected.
		named := classify("SerialNumber", "804193726551", "MACAddress", "00:11:22:33:44:55", "HostName", "rvhost44.example",
			"AssetTag", "RVSER44001")
		body := `{"804193726551": {"Description": "0E:11:22:33:44:c1"}, "001122334455": {"Status": "0E:11:22:33:44:c2"},` +
			` "Oem": {"804193726551": {"Health": "0E:11:22:33:44:c3"}}, "MessageArgs": ["x", "0E:11:22:33:44:c4"],` +
			` "@RVSER44001": {"State": "0E:11:22:33:44:d1"}, "Members@rvhost44.example": {"Name": "0E:11:22:33:44:d2"},` +
			` "Members@Rv.Unknown": {"Id": "0E:11:22:33:44:d7"}, "Members@odata.count": "0E:11:22:33:44:d3",` +
			` "@odata.id": "/redfish/v1/Systems/1/0E:11:22:33:44:d4",` +
			` "Actions": {"#ComputerSystem.Reset": {"target": "0E:11:22:33:44:d5", "RVSER44001": 1},` +
			` "#RvVendor.Reset": {"target": "0E:11:22:33:44:d6"}, "#System.Reset": {"Id": "0E:11:22:33:44:d8"}},` +
			` "Status@odata.id": {"Health": "0E:11:22:33:44:d9"}, "Members@Redfish.Alias": {"Severity": "0E:11:22:33:44:da"}}`
		// Originals of vocabulary parts, an action no DMTF schema has and annotations it does not list, so no words.
		planted := classify("AssetTag", "#System.Reset")
		annotated := `{"AssetTag": "Status@odata.id", "Status@odata.id": {"Name": "x"}}`
		alias := classify("AssetTag", "Members@Redfish.Alias")
		out, r := sanitized(t, small(t, nil, jsonAt(sys, named), jsonAt(sys+"/2", planted), jsonAt(sys+"/3", annotated),
			jsonAt(sys+"/4", alias), jsonAt(shapeSchema, body)), testKey)
		report, file, live := reportOf(t, out), fileOf(t, out, shapeSchema), fileOf(t, out, sys+"/3")
		var shown, kept []string
		for _, f := range report.Findings {
			switch {
			case f.File == file && f.Kind == "scan":
				shown = append(shown, f.Pointer)
			case (f.File == file || f.File == live) && f.Kind == "kept":
				kept = append(kept, f.Pointer)
			}
		}
		for _, want := range []string{"/MessageArgs/1", "/Members@odata.count", "/@odata.id",
			"/Actions/#ComputerSystem.Reset/target", "/Actions/<match>/target", "/Actions/<match>/Id", "/<match>/Health",
			"/<match>/Severity"} {
			if !slices.Contains(shown, want) {
				t.Errorf("pointers %q; want %s shown", shown, want)
			}
		}
		for _, want := range []string{"/Actions/<match>", "/Actions/#ComputerSystem.Reset/<match>", "/<match>"} {
			if !slices.Contains(kept, want) {
				t.Errorf("kept pointers %q; want %s", kept, want)
			}
		}
		v := runVerify(t, "--in", out)
		text := shownOutside(t, out, r) + v.stderr
		for _, s := range []string{"804193726551", "001122334455", "RVSER44001", "rvhost44", "Rv.Unknown", "RvVendor",
			"#System.Reset", "Status@odata.id", "Members@Redfish.Alias"} {
			if strings.Contains(text, s) {
				t.Errorf("a pointer shown by sanitize or verify holds %q", s)
			}
		}
		if !strings.Contains(v.stderr, argAt(1)) {
			t.Errorf("verify said %q; want /MessageArgs/1 shown", v.stderr)
		}
	})
	t.Run("an original inside a listed member name is masked in the name's kept finding, which stays", func(t *testing.T) {
		out, r := sanitized(t, small(t, nil, jsonAt(sys, `{"HostName": "odata", "Members@odata.count": 3}`)), testKey)
		var kept []string
		for _, f := range reportOf(t, out).Findings {
			if f.Kind == "kept" && f.Matcher == "kept-name" {
				kept = append(kept, f.Pointer)
			}
		}
		if !slices.Equal(kept, []string{"/<match>"}) {
			t.Errorf("kept name findings %q; want one at /<match>", kept)
		}
		if strings.Contains(shownOutside(t, out, r), "Members@odata.count") {
			t.Error("a pointer shown holds the member name that holds the original")
		}
	})
}

// siblingPlaces holds that findings sharing a masked place are told apart by an ordinal, which a waiver names.
func siblingPlaces(t *testing.T) {
	t.Run("same-shape siblings are two places; a waiver no longer holds once one is added", func(t *testing.T) {
		// In a verbatim document, where the MACs are reported rather than collected.
		one := small(t, nil, jsonAt(shapeSchema, `{"RvA": "0E:11:22:33:44:e1"}`))
		two := small(t, nil, jsonAt(shapeSchema, `{"RvA": "0E:11:22:33:44:e1", "RvB": "0E:11:22:33:44:e2"}`))
		outTwo, _ := sanitized(t, two, testKey)
		var ptrs []string
		for _, f := range reportOf(t, outTwo).Findings {
			if f.File == fileOf(t, outTwo, shapeSchema) {
				ptrs = append(ptrs, f.Pointer)
			}
		}
		slices.Sort(ptrs)
		if !slices.Equal(ptrs, []string{"/<match>#1", "/<match>#2"}) {
			t.Errorf("pointers %q; want /<match>#1 and /<match>#2", ptrs)
		}
		outOne, _ := sanitized(t, one, testKey)
		var lines []waiverLine
		for _, f := range reportOf(t, outOne).Findings {
			lines = append(lines, waiverFor(f, "reviewed"))
		}
		w := writeTemp(t, "w.jsonl", waivers(lines...))
		if _, r := sanitized(t, one, testKey, "--waivers", w); r.code != 0 {
			t.Errorf("one sibling with its waiver exited %d", r.code)
		}
		_, r := sanitized(t, two, testKey, "--waivers", w)
		if r.code != 1 || !strings.Contains(r.stderr, "2 residual findings") {
			t.Errorf("a sibling added: exited %d, said %q; want 1 and both findings counted", r.code, r.stderr)
		}
	})
	t.Run("a scan waiver never waives a kept original at the same place", func(t *testing.T) {
		in := small(t, nil, jsonAt(sys, `{"MACAddress": "02:00:00:E1:F2:A6", "Oem": {"02:00:00:E1:F2:A6": {"a": 1}}}`))
		out, _ := sanitized(t, in, testKey)
		var scanOnly []waiverLine
		kinds := map[string]int{}
		for _, f := range reportOf(t, out).Findings {
			kinds[f.Kind]++
			if f.Kind == "scan" {
				scanOnly = append(scanOnly, waiverFor(f, "reviewed"))
			}
		}
		if kinds["scan"] != 1 || kinds["kept"] != 1 {
			t.Fatalf("findings %+v; want one scan and one kept finding for the MAC member name", reportOf(t, out).Findings)
		}
		again, r := sanitized(t, in, testKey, "--waivers", writeTemp(t, "w.jsonl", waivers(scanOnly...)))
		if r.code != 1 || !findingIn(reportOf(t, again), fileOf(t, again, sys), func(f reportFinding) bool {
			return f.Kind == "kept" && !f.Waived
		}) {
			t.Errorf("exited %d; want the kept original unwaived by the scan finding's waiver", r.code)
		}
	})
}

// urlForms holds credentials and hosts gone from every URL form in any value; a device path is no URL.
func urlForms(t *testing.T) {
	t.Run("credentials and hosts of every URL form leave any value; device paths stay", func(t *testing.T) {
		values := []string{
			"see https://rvu1:rvp1secret@rvhostc1.example:8443/x?token=rvtokc1&sig=rvsigc1 now",
			"ftp://rvu2@rvhostc2.example/a", "https://rv%40u3:rv%3Ap3secret@rvhostc3.example/",
			"http://[2001:db8:8000::c4]:8080/x", "//rvu5:rvp5secret@rvsmbc5/share", "203.0.113.166:/export/x",
			"a https://rvhostc7.example/x and https://rvhostc8.example/y", "Slot 1: /dev/sda", "sda1:/boot"}
		out, r := sanitized(t, small(t, nil, jsonAt(sys, jsonText(t, map[string][]string{residueArray: values}))), testKey)
		if left := remaining(t, out, r, "rvu1", "rvp1secret", "rvhostc1", "rvtokc1", "rvsigc1", "rvu2", "rvhostc2", "rv%40u3",
			"rv@u3", "p3secret", "rvhostc3", "2001:db8:8000::c4", "rvu5", "rvp5secret", "rvsmbc5", "203.0.113.166", "rvhostc7",
			"rvhostc8"); len(left) > 0 {
			t.Errorf("URL credentials or hosts remain: %q", left)
		}
		doc := decoded(t, bodyFor(t, out, sys))
		for i, want := range map[int]string{7: "Slot 1: /dev/sda", 8: "sda1:/boot"} {
			if g := stringAt(t, doc, "/"+residueArray+"/"+strconv.Itoa(i)); g != want {
				t.Errorf("a value that is no URL became %q", g)
			}
		}
	})
}

// labelForms holds each label form's MAC collected and replaced in a shape member.
func labelForms(t *testing.T) {
	t.Run("a MAC after mac:, Mac= or HWaddr: in a shape member is collected and replaced", func(t *testing.T) {
		in := small(t, nil, jsonAt(sys, classify("DisplayName", "a mac:0A1B2C3D4E71 b Mac=0A1B2C3D4E72 c HWaddr:0A1B2C3D4E73",
			"Note", "0a1b2c3d4e71 0a1b2c3d4e72 0a1b2c3d4e73")))
		out, r := sanitized(t, in, testKey)
		if left := remaining(t, out, r, "0a1b2c3d4e71", "0a1b2c3d4e72", "0a1b2c3d4e73"); len(left) > 0 {
			t.Errorf("labelled MACs remain: %q", left)
		}
		g := stringAt(t, decoded(t, bodyFor(t, out, sys)), "/DisplayName")
		form := regexp.MustCompile(`^a mac:0A1B2C5A[0-9A-F]{4} b Mac=0A1B2C5A[0-9A-F]{4} c HWaddr:0A1B2C5A[0-9A-F]{4}$`)
		if !form.MatchString(g) {
			t.Errorf("the display name became %q", g)
		}
	})
}

// hookChecks are the checks of faults a testhooks build injects, by the name of the case that runs them.
var hookChecks = map[string][]func(*testing.T){}

func runHooks(t *testing.T, name string) {
	t.Helper()
	for _, f := range hookChecks[name] {
		f(t)
	}
}

// threeDigits is a dotted quad with every octet written in three digits.
func threeDigits(quad string) string {
	parts := strings.Split(quad, ".")
	for i, p := range parts {
		n, _ := strconv.Atoi(p)
		parts[i] = fmt.Sprintf("%03d", n)
	}
	return strings.Join(parts, ".")
}

// prefixedAddresses holds an address written with its prefix length replaced in every form, the length kept.
func prefixedAddresses(t *testing.T) {
	t.Run("an address with a prefix length is replaced as written and padded; its length stays", func(t *testing.T) {
		in := small(t, nil, jsonAt(sys, classify("SyslogServer", "203.0.113.47/24",
			"Description", "via 203.000.113.047/24 or 203.0.113.47, not 203.0.113.4/8")))
		out, r := sanitized(t, in, testKey)
		doc := decoded(t, bodyFor(t, out, sys))
		ip, ok := strings.CutSuffix(stringAt(t, doc, "/SyslogServer"), "/24")
		if !ok || !inReserved(ip) {
			t.Fatalf("the syslog server became %q; want a reserved address and its prefix length",
				stringAt(t, doc, "/SyslogServer"))
		}
		// The /8 address is another the scan would report, so it is collected and replaced with its length kept.
		g := stringAt(t, doc, "/Description")
		other, ok := strings.CutSuffix(strings.TrimPrefix(g, "via "+threeDigits(ip)+"/24 or "+ip+", not "), "/8")
		if !ok || !inReserved(other) || other == ip {
			t.Errorf("the description became %q; want each address replaced, its prefix length kept", g)
		}
		if left := remaining(t, out, r, "203.0.113.47", "203.000.113.047"); len(left) > 0 {
			t.Errorf("%q remain", left)
		}
	})
}

// annotationURLs holds the URLs of annotations, and of a member whose name holds an @, read like any value's.
func annotationURLs(t *testing.T) {
	t.Run("URLs in annotations and names holding @ lose hosts and credentials; relative links stay", func(t *testing.T) {
		const self = "/redfish/v1/Systems/1/Bios"
		body := `{"@odata.type": "#ComputerSystem.v1_29_0.ComputerSystem",` +
			` "@odata.id": "https://rvann1.example/redfish/v1/Systems/1",` +
			` "Members@odata.nextLink": "https://rvann2.example/redfish/v1/X?$skip=5",` +
			` "Rv@Redfish.Deprecated": "see http://rvannu1:rvannpw1x@rvann3.example/x?token=rvanntok9",` +
			` "Boot@Rv.DisplayName": "NIC 0E:11:22:33:44:a1", "Bios": {"@odata.id": "` + self + `"}}`
		out, r := sanitized(t, small(t, nil, jsonAt(sys, body)), testKey)
		if left := remaining(t, out, r, "rvann1", "rvann2", "rvann3", "rvannu1", "rvannpw1x", "rvanntok9",
			"0E:11:22:33:44:a1"); len(left) > 0 {
			t.Errorf("%q remain in the output, its report or what the run printed", left)
		}
		doc := decoded(t, bodyFor(t, out, sys))
		if g := stringAt(t, doc, "/Bios/@odata.id"); g != self {
			t.Errorf("a relative link became %q", g)
		}
		if g := stringAt(t, doc, "/@odata.type"); g != "#ComputerSystem.v1_29_0.ComputerSystem" {
			t.Errorf("the type became %q", g)
		}
	})
}

// hostForms holds a URL's host ended by the punctuation around it, and the share and export forms found inside a
// text; a userinfo holding punctuation still ends at its @.
func hostForms(t *testing.T) {
	t.Run("hosts are cut at the punctuation after them and found after any blank", func(t *testing.T) {
		values := []string{"Uri(http://rvpun1.example)", "PXE (http://rvpun2.example, slot 1)", "mount //rvpun3.example/share",
			"nfs rvpun4.example:/export", "also http://rvpun5.example;x", "[http://rvpun6.example]", "see http://rvpun7.example.",
			"ftp://rvpu8:rv,pw8x@rvpun8.example/", "http://[2001:db8:8000::c9]:443/", "Slot 1: /dev/sda", "ratio 1//2 and a:/b"}
		out, r := sanitized(t, small(t, nil, jsonAt(sys, jsonText(t, map[string][]string{residueArray: values}))), testKey)
		if left := remaining(t, out, r, "rvpun1", "rvpun2", "rvpun3", "rvpun4", "rvpun5", "rvpun6", "rvpun7", "rvpun8", "rvpu8",
			"rv,pw8x", "2001:db8:8000::c9"); len(left) > 0 {
			t.Errorf("%q remain in the output, its report or what the run printed", left)
		}
		doc := decoded(t, bodyFor(t, out, sys))
		host := `host-[0-9a-f]{8}\.dom-[0-9a-f]{8}\.invalid`
		for i, form := range map[int]string{0: `^Uri\(http://` + host + `\)$`, 1: `^PXE \(http://` + host + `, slot 1\)$`,
			2: `^mount //` + host + `/share$`, 3: `^nfs ` + host + `:/export$`, 4: `^also http://` + host + `;x$`,
			5: `^\[http://` + host + `\]$`, 7: `^ftp://<redacted:5>:<redacted:7>@` + host + `/$`,
			9: `^Slot 1: /dev/sda$`, 10: `^ratio 1//2 and a:/b$`} {
			if g := stringAt(t, doc, "/"+residueArray+"/"+strconv.Itoa(i)); !regexp.MustCompile(form).MatchString(g) {
				t.Errorf("value %d became %q, want %s", i, g, form)
			}
		}
	})
}

// macReaders holds MACs after a label or in MAC(...), any case and spacing, collected whatever their digits, in
// shape members and in any URL value; the tail of an IPv6 address is no MAC.
func macReaders(t *testing.T) {
	t.Run("labelled, MAC(...) and URL MACs are collected whatever their fourth octet or letters", func(t *testing.T) {
		in := small(t, nil, jsonAt(sys, classify(
			"DisplayName", "NIC (MAC:0A1B2C5A4D5E) mac: AABBCCDDEEFA",
			"UefiDevicePath", "PciRoot(0x0)/Mac(0A1B2C5A4D5F,0x1)/MAC( 0A1B2C5A4D60 )/IPv6(fd12::11:22:33:44:55:66)/"+
				"Pci(11:22:33:44:55:67)/IPv6(11:22:33:44:55:68::1)/Port:0011.2233.4469",
			"Image", "file:///boot/0a:1b:2c:5a:4d:61/img",
			"Description", "MAC:0A1B2C5B4D62 and Mac(0A1B2C5A4D6)")))
		out, r := sanitized(t, in, testKey)
		if left := remaining(t, out, r, "0A1B2C5A4D5E", "AABBCCDDEEFA", "0A1B2C5A4D5F", "0A1B2C5A4D60", "0a:1b:2c:5a:4d:61",
			"11:22:33:44:55:67", "0011.2233.4469"); len(left) > 0 {
			t.Errorf("%q remain in the output, its report or what the run printed", left)
		}
		doc := decoded(t, bodyFor(t, out, sys))
		// An IPv6 address's head or tail is no MAC: each address is collected whole, as an address.
		if g := stringAt(t, doc, "/UefiDevicePath"); strings.Count(g, "/IPv6(2001:db8:") != 2 {
			t.Errorf("the device path became %q; want each IPv6 address an address pseudonym", g)
		}
		if g := stringAt(t, doc, "/Description"); g != "MAC:0A1B2C5B4D62 and Mac(0A1B2C5A4D6)" {
			t.Errorf("text in no shape member and no URL became %q", g)
		}
	})
}

// urlValues holds URL credentials and query values redacted where they stand, and swept elsewhere only when
// strong: eight characters or more, a letter and a digit, no number and no vocabulary word.
func urlValues(t *testing.T) {
	t.Run("weak URL credentials and query values are redacted in place alone; a strong one everywhere", func(t *testing.T) {
		body := `{"@odata.id": "/redfish/v1/Systems/1", "Id": "1", "Name": "System 1", "Count": 1000,` +
			` "Status": {"State": "Enabled"}, "Description": "Enabled by default; 1000 units",` +
			` "Rv": "ftp://bob:1@203.0.113.42/x", "Image": "http://203.0.113.41/x?mode=Enabled&n=1000&k=ab",` +
			` "Location": "http://rvh211.example/?token=rvtok1234x", "Note": "token rvtok1234x seen"}`
		out, r := sanitized(t, small(t, nil, jsonAt(sys, body)), testKey)
		doc := decoded(t, bodyFor(t, out, sys))
		for p, want := range map[string]string{"/@odata.id": "/redfish/v1/Systems/1", "/Id": "1", "/Name": "System 1",
			"/Status/State": "Enabled", "/Description": "Enabled by default; 1000 units",
			"/Note": "token <redacted:10> seen"} {
			if g := stringAt(t, doc, p); g != want {
				t.Errorf("%s became %q, want %q", p, g, want)
			}
		}
		if n, _ := valueAt(doc, "/Count"); fmt.Sprint(n) != "1000" {
			t.Errorf("the count became %v", n)
		}
		for p, form := range map[string]string{"/Rv": `^ftp://<redacted:3>:<redacted:1>@(192\.0\.2|198\.51\.100)\.[0-9]+/x$`,
			"/Image": `^http://(192\.0\.2|198\.51\.100)\.[0-9]+/x\?mode=<redacted:7>&n=<redacted:4>&k=<redacted:2>$`} {
			if g := stringAt(t, doc, p); !regexp.MustCompile(form).MatchString(g) {
				t.Errorf("%s became %q, want %s", p, g, form)
			}
		}
		if left := remaining(t, out, r, "rvtok1234x", "rvh211"); len(left) > 0 {
			t.Errorf("%q remain", left)
		}
	})
}

// keptMatchers holds kept findings named kept-<class>, beside the scan finding of other text at their place and
// alone for the very text, so a waiver file made from sanitize's report holds for sanitize and verify, and a scan
// waiver never waives a kept one.
func keptMatchers(t *testing.T) {
	for name, c := range map[string]struct {
		body, scan string
		want       []string
		twin       bool // the scan finding is the kept one's very text, which its waiver waives in verify
	}{
		"32 hex digits": {`{"SerialNumber": "0123456789abcdef0123456789abcdee",` +
			` "Oem": {"id 0123456789abcdef0123456789abcdee": 1}}`, "hex", []string{"hex", "kept-serial"}, false},
		"a MAC with more pairs": {`{"MACAddress": "0E:11:22:33:44:b6", "Oem": {"0E:11:22:33:44:b6:9C:4D x": 1}}`, "hex",
			[]string{"hex", "kept-mac"}, false},
		"a MAC after a word": {`{"MACAddress": "0E:11:22:33:44:b7", "Oem": {"eth 0E:11:22:33:44:b7": {"a": 1}}}`, "mac",
			[]string{"kept-mac"}, true},
	} {
		t.Run(name+": one waiver file for both tools; a scan waiver leaves the kept one open", func(t *testing.T) {
			in := small(t, nil, jsonAt(sys, c.body))
			out, r := sanitized(t, in, testKey)
			at := placesIn(reportOf(t, out), fileOf(t, out, sys), "/Oem/<match>")
			got := matchers(at)
			slices.Sort(got)
			if r.code != 1 || !slices.Equal(got, c.want) {
				t.Fatalf("exit %d, matchers %v at /Oem/<match>; want 1 and %v", r.code, got, c.want)
			}
			var all, scanOnly, keptOnly, elsewhere []waiverLine
			for _, f := range reportOf(t, out).Findings {
				all = append(all, waiverFor(f, "reviewed"))
				if f.Kind == "kept" {
					keptOnly = append(keptOnly, waiverFor(f, "reviewed"))
					moved := waiverFor(f, "reviewed")
					moved.Offset++
					elsewhere = append(elsewhere, moved)
					f.Matcher = c.scan
				}
				scanOnly = append(scanOnly, waiverFor(f, "reviewed"))
			}
			want := 1
			if c.twin {
				want = 0
			}
			if v := runVerify(t, "--in", out, "--waivers", writeTemp(t, "k.jsonl", waivers(keptOnly...))); v.code != want {
				t.Errorf("verify with the kept waivers alone exited %d, want %d", v.code, want)
			}
			if v := runVerify(t, "--in", out, "--waivers", writeTemp(t, "e.jsonl", waivers(elsewhere...))); v.code != 1 {
				t.Errorf("verify with kept waivers at another offset exited %d, want 1", v.code)
			}
			w := writeTemp(t, "w.jsonl", waivers(all...))
			if _, r := sanitized(t, in, testKey, "--waivers", w); r.code != 0 {
				t.Errorf("sanitize with its own waivers exited %d", r.code)
			}
			if v := runVerify(t, "--in", out); v.code != 1 {
				t.Errorf("verify without waivers exited %d, want 1", v.code)
			}
			if v := runVerify(t, "--in", out, "--waivers", w); v.code != 0 {
				t.Errorf("verify with sanitize's waivers exited %d: %s", v.code, v.stderr)
			}
			_, again := sanitized(t, in, testKey, "--waivers", writeTemp(t, "s.jsonl", waivers(scanOnly...)))
			if again.code != 1 {
				t.Errorf("sanitize with scan waivers alone exited %d; the kept original must stay open", again.code)
			}
		})
	}
}

// nested is v held as a JSON string's text depth times over.
func nested(t *testing.T, v any, depth int) string {
	t.Helper()
	for range depth {
		v = jsonText(t, v)
	}
	return v.(string)
}

// embeddedNames holds an embedded document's member names swept like its values, escapes read; text past the
// document and documents past the depth read are swept as text.
func embeddedNames(t *testing.T) {
	t.Run("an embedded document's names equal to an original are replaced; text past it and deeper is swept", func(t *testing.T) {
		const serial = "RVEMB21801"
		blob := `{"\u0052VEMB21801": 1, "RVEMB21801": {"Ok": 2}}`
		deep := nested(t, map[string]string{"c": serial}, 1)
		deep = nested(t, map[string]string{"b": deep}, 1)
		body := jsonText(t, map[string]string{"SerialNumber": serial, "Blob": blob, "Tail": `{"a": "` + serial + `"} trailing`,
			"Deep": nested(t, map[string]string{"a": deep}, 1)})
		out, r := sanitized(t, small(t, nil, jsonAt(sys, body)), testKey)
		doc := decoded(t, bodyFor(t, out, sys))
		pseudo := stringAt(t, doc, "/SerialNumber")
		if pseudo == serial {
			t.Fatal("the serial was not replaced")
		}
		if g, want := stringAt(t, doc, "/Blob"), `{"`+pseudo+`": 1, "`+pseudo+`": {"Ok": 2}}`; g != want {
			t.Errorf("the embedded document became %q, want %q", g, want)
		}
		if g, want := stringAt(t, doc, "/Tail"), `{"a": "`+pseudo+`"} trailing`; g != want {
			t.Errorf("a document with text after it became %q, want %q", g, want)
		}
		var level any = stringAt(t, doc, "/Deep")
		for _, k := range []string{"a", "b", "c"} {
			var m map[string]any
			if s, ok := level.(string); !ok || json.Unmarshal([]byte(s), &m) != nil {
				t.Fatalf("the deep document no longer holds JSON at %s: %v", k, level)
			}
			level = m[k]
		}
		if level != pseudo {
			t.Errorf("a serial three documents deep became %v", level)
		}
		if left := remaining(t, out, r, serial, `\u0052VEMB21801`); len(left) > 0 {
			t.Errorf("%q remain", left)
		}
	})
}

// opaqueSecret holds a secret that is no valid text replaced in its base64 form too.
func opaqueSecret(t *testing.T) {
	t.Run("a secret that is not UTF-8 is replaced as base64 in bodies and headers", func(t *testing.T) {
		enc := base64.StdEncoding.EncodeToString([]byte("\xffrvsecret91"))
		other := base64.StdEncoding.EncodeToString([]byte("\xfervsecret91"))
		in := small(t, nil, served{sys, "{\"Password\": \"\xffrvsecret91\", \"Description\": \"enc " + enc + " end\"," +
			" \"Note\": \"" + other + "\"}", [][2]string{{"Content-Type", "application/json"}, {"X-Rv", enc}}})
		out, r := sanitized(t, in, testKey)
		if left := remaining(t, out, r, strings.TrimRight(enc, "=")); len(left) > 0 {
			t.Errorf("the base64 form remains")
		}
		if g := stringAt(t, decoded(t, bodyFor(t, out, sys)), "/Note"); g != other {
			t.Errorf("another secret's base64 became %q", g)
		}
	})
}

// misplacedRegistry holds a registry served outside the registries sanitized as any body, with a notice; one
// under /registries/ stays verbatim with none.
func misplacedRegistry(t *testing.T) {
	t.Run("a registry outside the registries is sanitized with a notice; one inside has none", func(t *testing.T) {
		const inside, outside = "/registries/RvAttrs.json", "/redfish/v1/Managers/1/Oem/RvMessages"
		reg := func(host string) string {
			return `{"@odata.type": "#MessageRegistry.v1_4_0.MessageRegistry", "HostName": "` + host + `"}`
		}
		out, _ := sanitized(t, small(t, nil, jsonAt(inside, reg("rvinreg223")), jsonAt(outside, reg("rvoutreg223"))), testKey)
		if g := stringAt(t, decoded(t, bodyFor(t, out, outside)), "/HostName"); !hostForm.MatchString(g) {
			t.Errorf("the registry outside the registries kept %q; its rules apply", g)
		}
		if g := stringAt(t, decoded(t, bodyFor(t, out, inside)), "/HostName"); g != "rvinreg223" {
			t.Errorf("the registry under /registries/ became %q; it is verbatim", g)
		}
		report := reportOf(t, out)
		notice := func(f reportFinding) bool { return f.Kind == "notice" && f.Matcher == "registry" }
		if !findingIn(report, fileOf(t, out, outside), notice) {
			t.Errorf("no registry notice for the body outside the registries: %+v", report.Findings)
		}
		if findingIn(report, fileOf(t, out, inside), notice) {
			t.Errorf("a registry notice for the body under /registries/")
		}
	})
}

// manufacturerNames holds a Manufacturer value equal to a name original no word: the name is swept everywhere.
func manufacturerNames(t *testing.T) {
	t.Run("a Manufacturer value equal to a host name makes no word of it", func(t *testing.T) {
		in := small(t, nil, jsonAt(sys, classify("Manufacturer", "rvacme214", "HostName", "rvacme214",
			"Description", "see rvacme214")))
		out, r := sanitized(t, in, testKey)
		if left := remaining(t, out, r, "rvacme214"); len(left) > 0 {
			t.Errorf("the host name equal to a Manufacturer value remains")
		}
		if g := stringAt(t, decoded(t, bodyFor(t, out, sys)), "/Description"); !regexp.MustCompile(`^see host-[0-9a-f]{8}$`).
			MatchString(g) {
			t.Errorf("the description became %q", g)
		}
	})
}

// urlWords holds a word host replaced in its URL and the URL listed for review, the word kept elsewhere.
func urlWords(t *testing.T) {
	t.Run("a word in a URL is replaced there and listed; elsewhere it stays", func(t *testing.T) {
		in := small(t, nil, jsonAt(sys, classify("Image", "http://Password:pw1234567x@Storage/x",
			"Location", "http://rvhost214.example/x", "Description", "Storage ok; Password set")))
		out, r := sanitized(t, in, testKey)
		doc := decoded(t, bodyFor(t, out, sys))
		if g := stringAt(t, doc, "/Image"); !regexp.MustCompile(`^http://<redacted:8>:<redacted:10>@host-[0-9a-f]{8}/x$`).
			MatchString(g) {
			t.Errorf("the URL with a word host became %q", g)
		}
		if g := stringAt(t, doc, "/Description"); g != "Storage ok; Password set" {
			t.Errorf("the words elsewhere became %q", g)
		}
		review := reportOf(t, out).Review
		file := fileOf(t, out, sys)
		if !slices.Contains(review, reviewLine{file, "/Image"}) {
			t.Errorf("review %+v lacks the URL holding the word", review)
		}
		if slices.Contains(review, reviewLine{file, "/Location"}) {
			t.Errorf("review %+v lists a URL holding no word", review)
		}
		if left := remaining(t, out, r, "pw1234567x", "rvhost214"); len(left) > 0 {
			t.Errorf("%q remain", left)
		}
	})
}

// buildNames holds a model's configuration suffix counted as a name original, not a serial.
func buildNames(t *testing.T) {
	t.Run("a configuration suffix is a name original", func(t *testing.T) {
		model := func(m string) wantReport {
			out, _ := sanitized(t, small(t, nil, jsonAt(sys, `{"@odata.type": "#ComputerSystem.v1_29_0.ComputerSystem",`+
				` "Model": "`+m+`"}`)), testKey)
			return reportOf(t, out)
		}
		with, without := model("RVS-A99GE-QX124"), model("RVS-A99GE")
		if with.Counts.Classes["serial"] != 0 || with.Counts.Classes["name"] != without.Counts.Classes["name"]+1 {
			t.Errorf("classes %v with the suffix, %v without; want one more name and no serial", with.Counts.Classes,
				without.Counts.Classes)
		}
	})
}

const pseudoHost = `host-[0-9a-f]{8}\.dom-[0-9a-f]{8}\.invalid`

// formsAt holds each value of the system body against its form, regexp-quoted text with HOST for a host pseudonym.
func formsAt(t *testing.T, out string, forms map[string]string) {
	t.Helper()
	doc := decoded(t, bodyFor(t, out, sys))
	for p, form := range forms {
		re := "^" + strings.ReplaceAll(regexp.QuoteMeta(form), "HOST", pseudoHost) + "$"
		if g := stringAt(t, doc, p); !regexp.MustCompile(re).MatchString(g) {
			t.Errorf("%s became %q, want %s", p, g, form)
		}
	}
}

// nestedURLs holds a URL that starts in another's query carrying that query on; one after a blank does not.
func nestedURLs(t *testing.T) {
	t.Run("a URL inside a query carries the query on; one after a blank starts afresh", func(t *testing.T) {
		in := small(t, nil, jsonAt(sys, classify(
			"Rv", "http://rvn1.example/p?next=http://rvn2.example/q&token=Abcdef12zz&u=rvbob",
			"Rw", "http://rvn3.example/p?a=1&redirect=https://rvu9:Pw9secret1@rvn4.example/z?k=Qwerty1234",
			"Location", "http://rvn5.example/p?a=1 http://rvn6.example/q&tok=keepme")))
		out, r := sanitized(t, in, testKey)
		formsAt(t, out, map[string]string{
			"/Rv":       "http://HOST/p?next=http://HOST/q&token=<redacted:10>&u=<redacted:5>",
			"/Rw":       "http://HOST/p?a=<redacted:1>&redirect=https://<redacted:4>:<redacted:10>@HOST/z?k=<redacted:10>",
			"/Location": "http://HOST/p?a=<redacted:1> http://HOST/q&tok=keepme"})
		if left := remaining(t, out, r, "Abcdef12zz", "rvbob", "Pw9secret1", "Qwerty1234", "rvu9", "rvn1", "rvn2", "rvn4",
			"rvn6"); len(left) > 0 {
			t.Errorf("%q remain", left)
		}
	})
}

// passwordStops holds a password holding a byte that ends an authority read to the last @ of its URL; a path or a
// port holding an @ makes no userinfo.
func passwordStops(t *testing.T) {
	t.Run("a password holding / ? or # ends at the URL's last @; a path @ with no user: is no userinfo", func(t *testing.T) {
		in := small(t, nil, jsonAt(sys, classify(
			"Rv", "smb://rvcarol:pa/ss9word@rvfiler1.example/share", "Rw", "ftp://rvdave:pa?ss9word@rvfiler2.example/x",
			"Rx", "ftp://rverin:pa#ss9word@rvfiler3.example/x", "Ry", "smb://rvcarol:pa/ss9word@203.0.113.77/share",
			"Location", "http://rvfiler5.example/x@y", "Image", "http://rvfiler6.example:8080/a@b")))
		out, r := sanitized(t, in, testKey)
		formsAt(t, out, map[string]string{
			"/Rv": "smb://<redacted:7>:<redacted:10>@HOST/share", "/Rw": "ftp://<redacted:6>:<redacted:10>@HOST/x",
			"/Rx": "ftp://<redacted:6>:<redacted:10>@HOST/x", "/Location": "http://HOST/x@y", "/Image": "http://HOST:8080/a@b"})
		if g := stringAt(t, decoded(t, bodyFor(t, out, sys)), "/Ry"); !regexp.MustCompile(
			`^smb://<redacted:7>:<redacted:10>@(192\.0\.2|198\.51\.100)\.[0-9]+/share$`).MatchString(g) {
			t.Errorf("/Ry became %q", g)
		}
		if left := remaining(t, out, r, "rvcarol", "rvdave", "rverin", "ss9word", "rvfiler", "203.0.113.77"); len(left) > 0 {
			t.Errorf("%q remain", left)
		}
	})
}

// queryForms holds relative URLs' query values, fragment pairs, key-less queries and path parameters redacted in
// place, a relative URL keeping the options replay needs; a value holding a blank is read to the blank.
func queryForms(t *testing.T) {
	t.Run("relative, fragment, key-less and path-parameter values are redacted; replay options and pointers stay",
		func(t *testing.T) {
			in := small(t, nil, jsonAt(sys, jsonText(t, map[string]any{residueArray: []string{
				"/cgi/x?sid=Zqwrtp123456&pw=hunter2", "https://rvf1.example/cb#access_token=Tok3nTok3nZZ&x=1",
				"https://rvf2.example/x?Sess10nKeyZZ", "https://rvf3.example/x;jsessionid=Jsess10nZZ?a=b",
				"https://rvf4.example/x?q=two words5 here&z=1", "/redfish/v1/Systems?$skip=5&$top=2",
				"/redfish/v1/Systems/1?only", "/redfish/v1/$metadata#Thing.Thing", "/redfish/v1/Systems/1#/Oem/x",
				"note Zqwrtp123456 and hunter2", "/redfish/v1/Chassis/1?includeoriginofconditions=true",
				"/redfish/v1/Chassis/1?includeoriginuri=true"}})))
			out, r := sanitized(t, in, testKey)
			want := []string{"/cgi/x?sid=<redacted:12>&pw=<redacted:7>",
				"https://HOST/cb#access_token=<redacted:12>&x=<redacted:1>", "https://HOST/x?<redacted:12>",
				"https://HOST/x;jsessionid=<redacted:10>?a=<redacted:1>", "https://HOST/x?q=<redacted:3> words5 here&z=1",
				"/redfish/v1/Systems?$skip=5&$top=2", "/redfish/v1/Systems/1?only",
				"/redfish/v1/$metadata#Thing.Thing", "/redfish/v1/Systems/1#/Oem/x", "note <redacted:12> and hunter2",
				"/redfish/v1/Chassis/1?includeoriginofconditions=true", "/redfish/v1/Chassis/1?includeoriginuri=<redacted:4>"}
			forms := map[string]string{}
			for i, w := range want {
				forms["/"+residueArray+"/"+strconv.Itoa(i)] = w
			}
			formsAt(t, out, forms)
			if left := remaining(t, out, r, "Zqwrtp123456", "Tok3nTok3nZZ", "Sess10nKeyZZ", "Jsess10nZZ"); len(left) > 0 {
				t.Errorf("%q remain", left)
			}
		})
}

// escapedText holds a redaction in text holding JSON that is not parsed stopping at the escape before a quote.
func escapedText(t *testing.T) {
	t.Run("a value in text holding JSON ends at a backslash, which stays", func(t *testing.T) {
		inner := jsonText(t, map[string]string{"c": "http://u:p@rvt2.example/x?t=vv"})
		tail := jsonText(t, map[string]string{"b": inner}) + " x"
		out, _ := sanitized(t, small(t, nil, jsonAt(sys, classify("Description", tail))), testKey)
		g := stringAt(t, decoded(t, bodyFor(t, out, sys)), "/Description")
		if !strings.Contains(g, `t=<redacted:2>\"}`) || !strings.HasSuffix(g, `"} x`) {
			t.Errorf("the text became %q; want the value redacted before its escaped quote", g)
		}
	})
}

// fieldURLs holds the URLs of headers and bodies that are not JSON collected: their hosts and strong values swept
// everywhere.
func fieldURLs(t *testing.T) {
	t.Run("URL hosts and strong values in headers and text bodies are swept everywhere", func(t *testing.T) {
		in := small(t, nil,
			served{sys, `<a href="http://xu:xp@rvxml1.example/p?tok=Abc12345zz">x</a>`, [][2]string{{"Content-Type", "text/html"},
				{"Location", "https://lu:lp@rvloc1.example/x?tok=Ll12345678"}, {"X-Rv", "plain words"}}},
			jsonAt(sys+"/Other", classify("Description", "see Ll12345678, rvloc1.example, Abc12345zz and rvxml1.example")))
		out, r := sanitized(t, in, testKey)
		if left := remaining(t, out, r, "rvxml1", "rvloc1", "Abc12345zz", "Ll12345678"); len(left) > 0 {
			t.Errorf("%q remain", left)
		}
		d := openCapture(t, out)
		if g := header(d.Requests[lineOf(t, d, sys)].RespHeaders, "X-Rv"); !slices.Equal(g, []string{"plain words"}) {
			t.Errorf("a header holding no URL became %q", g)
		}
	})
}

// verbatimURLs holds URL credentials and query values redacted in verbatim documents and @odata.context, and
// reported where a type or a member name keeps them, no context showing one.
func verbatimURLs(t *testing.T) {
	t.Run("verbatim documents and contexts lose URL credentials; types and names keep them as findings", func(t *testing.T) {
		const reg = "/redfish/v1/Registries/RvX"
		in := small(t, nil,
			jsonAt(reg, `{"Rv": "ftp://rvbob:pw1@127.0.0.1/x?k=77", "Note": "plain"}`),
			jsonAt(sys, `{"@odata.context": "https://rvadmin:pw1@127.0.0.1/redfish/v1/$metadata?tok=rvctx1",`+
				` "@odata.type": "#RvX.v1_0_0.RvX http://rvtu:rvtp1@127.0.0.1/?q=rvtq1 0E:11:22:33:44:c1",`+
				` "ftp://rvnu:rvnp1@127.0.0.1/y?k=rvnq1": 1}`))
		out, _ := sanitized(t, in, testKey)
		const wantReg = `{"Rv": "ftp://<redacted:5>:<redacted:3>@127.0.0.1/x?k=<redacted:2>", "Note": "plain"}`
		if g := string(bodyFor(t, out, reg)); g != wantReg {
			t.Errorf("the registry became %s", g)
		}
		doc := decoded(t, bodyFor(t, out, sys))
		const wantContext = "https://<redacted:7>:<redacted:3>@127.0.0.1/redfish/v1/$metadata?tok=<redacted:6>"
		if g := stringAt(t, doc, "/@odata.context"); g != wantContext {
			t.Errorf("the context became %q", g)
		}
		report := reportOf(t, out)
		file := fileOf(t, out, sys)
		secrets := 0
		for _, f := range report.Findings {
			if f.File == file && f.Kind == "kept" && f.Matcher == "kept-secret" {
				secrets++
			}
		}
		if secrets != 6 {
			t.Errorf("%d kept-secret findings, want the type's and the name's user, password and query value: %+v", secrets,
				report.Findings)
		}
		if findingIn(report, fileOf(t, out, reg), func(f reportFinding) bool { return true }) {
			t.Errorf("the registry, its URL redacted, has a finding")
		}
		data, err := os.ReadFile(defaultReport(out))
		if err != nil {
			t.Fatal(err)
		}
		for _, v := range []string{"rvtu", "rvtp1", "rvtq1", "rvnu", "rvnp1", "rvnq1"} {
			if strings.Contains(string(data), v) {
				t.Errorf("the report shows the URL part %q", v)
			}
		}
	})
}

// macNeighbours holds MACs after labels ending in a digit or an index, around blanks, dotted, and glued by a
// hyphen to a word collected, in any member; a hex word and an IPv6 address's tail are not.
func macNeighbours(t *testing.T) {
	t.Run("MACs next to labels are collected; a hex word or an address group is no label", func(t *testing.T) {
		in := small(t, nil, jsonAt(sys, classify(
			"DisplayName", "eth0:0a:1b:2c:5a:4d:01 MAC : 0A1B2C5A4D02 MAC:\t0A1B2C5A4D03 MAC[0]=0A1B2C5A4D04 MAC:0a1b.2c5a.4d08 "+
				"vmnic1-0a:1b:2c:5a:4d:0d Mac (0A1B2C5A4D0E) NIC1:0a:1b:2c:5a:4d:0f Port 2:0a:1b:2c:5a:4d:10 ab:0A1B2C5A4D0C "+
				"x:0:0a:1b:2c:3d:4e:0b",
			"Description", "link eth0:0a:1b:2c:3d:4e:11 up")))
		out, r := sanitized(t, in, testKey)
		if left := remaining(t, out, r, "0a:1b:2c:5a:4d:01", "0A1B2C5A4D02", "0A1B2C5A4D03", "0A1B2C5A4D04", "0a1b.2c5a.4d08",
			"0a:1b:2c:5a:4d:0d", "0A1B2C5A4D0E", "0a:1b:2c:5a:4d:0f", "0a:1b:2c:5a:4d:10"); len(left) > 0 {
			t.Errorf("%q remain", left)
		}
		g := stringAt(t, decoded(t, bodyFor(t, out, sys)), "/DisplayName")
		if !strings.Contains(g, " ab:0A1B2C5A4D0C ") || !strings.HasSuffix(g, " x:0:0a:1b:2c:3d:4e:0b") {
			t.Errorf("the display name became %q; a hex word is no label and an address group's pairs no MAC", g)
		}
		// A MAC the scan would report is collected in any member, so neither tool reports it.
		if left := remaining(t, out, r, "0a:1b:2c:3d:4e:11"); len(left) > 0 || r.code != 0 {
			t.Errorf("exited %d; want the MAC after eth0: in a member no free text reads collected", r.code)
		}
		if v := runVerify(t, "--in", out); v.code != 0 {
			t.Errorf("verify exited %d, said %q; want nothing found", v.code, v.stderr)
		}
	})
}

// markedShapes holds MACs whose fourth octet is the pseudonym marker, and a UUID and a hex run in a marked
// pseudonym's form, in text no rule names, in a header and in capture.json: the input holds no pseudonyms, so each
// is collected and replaced, and the scan of the output still takes the pseudonyms drawn for granted. An entity
// tag is no identifier, and stays.
func markedShapes(t *testing.T) {
	t.Run("an original in a pseudonym's form is collected wherever it stands", func(t *testing.T) {
		const (
			inText, whole, header, note = "0E:11:22:5A:44:55", "0e-11-22-5a-44-56", "0E:11:22:5A:44:57", "0E:11:22:5A:44:58"
			bare, platform, etag        = "0E11225A445A", "0E:11:22:5A:44:5C", `"0E11225A445B"`
			system                      = "0E:11:22:5A:44:5E"
			uuid, hexRun                = "5a5a5a5a-1b2c-4d3e-8f40-0123456789ab", "5A5A5A5A0123456789ABCDEF0123456789AB"
		)
		in := small(t, func(c *capdir.Capture) {
			c.Note, c.PlatformID, c.HostState.Start = "moved "+note, platform, map[string]string{"nic " + system: "On"}
		}, served{sys,
			`{"Oem": {"Rv": ` + classify("Link", "up "+inText+" on eth", "Peer", whole, "Disk", "part "+uuid, "Blob", hexRun,
				"Part", bare) + `}}`,
			[][2]string{{"Content-Type", "application/json"}, {"X-Rv-Node", header}, {"ETag", etag}}})
		out, r := sanitized(t, in, testKey)
		if left := remaining(t, out, r, inText, whole, header, note, bare, platform, system, uuid, hexRun); len(left) > 0 ||
			r.code != 0 {
			t.Errorf("exited %d and %q remain; want each collected and replaced", r.code, left)
		}
		d := openCapture(t, out)
		if l := d.Requests[lineOf(t, d, sys)]; l.RespHeaders[headerAt(t, l, "ETag")][1] != etag {
			t.Errorf("the entity tag became %q", l.RespHeaders[headerAt(t, l, "ETag")][1])
		}
		if v := runVerify(t, "--in", out); v.code != 0 {
			t.Errorf("verify exited %d, said %q; want the pseudonyms drawn passed", v.code, v.stderr)
		}
	})
	t.Run("a shape in no pseudonym's form in capture.json stays a finding", func(t *testing.T) {
		const note = "0E:11:22:5B:44:58"
		out, r := sanitized(t, small(t, func(c *capdir.Capture) { c.Note = "moved " + note }), testKey)
		if !findingIn(reportOf(t, out), "capture.json", func(f reportFinding) bool { return f.Matcher == "mac" }) ||
			r.code != 1 {
			t.Errorf("exited %d; want the note's MAC a finding", r.code)
		}
	})
	t.Run("a verbatim document that is no JSON reports a MAC in a pseudonym's form", func(t *testing.T) {
		const doc = "/redfish/v1/Schemas/RvShapes.xml"
		out, _ := sanitized(t, small(t, nil, served{doc, "<x>0E:11:22:5A:44:5F</x>", [][2]string{{"Content-Type",
			"application/xml"}}}), testKey)
		if !findingIn(reportOf(t, out), fileOf(t, out, doc), func(f reportFinding) bool { return f.Matcher == "mac" }) {
			t.Errorf("findings %+v; want the MAC", reportOf(t, out).Findings)
		}
	})
	t.Run("a member name in a pseudonym's form, never rewritten, is reported by both tools", func(t *testing.T) {
		out, r := sanitized(t, small(t, nil, jsonAt(sys, `{"Oem": {"Rv": {"eth 0E:11:22:5A:44:59": 1}}}`)), testKey)
		if !findingIn(reportOf(t, out), fileOf(t, out, sys), func(f reportFinding) bool { return f.Kind == "kept" }) ||
			r.code != 1 {
			t.Errorf("exited %d; want the name's MAC reported as kept", r.code)
		}
		if v := runVerify(t, "--in", out); v.code != 1 {
			t.Errorf("verify exited %d, want 1 for the name's MAC", v.code)
		}
	})
	t.Run("a metrics label in a pseudonym's form is collected, with an input and without", func(t *testing.T) {
		const mac = "0E:11:22:5A:44:5D"
		prom := writeTemp(t, partMetrics, "# TYPE x gauge\nx{nic=\""+mac+"\"} 1\n")
		for _, in := range []string{"", small(t, nil, jsonAt(sys, `{"Name": "plain"}`))} {
			parent := t.TempDir()
			args := []string{"--metrics", prom, "--metrics-out", filepath.Join(parent, partMetrics), "--key",
				keyFile(t, testKey), "--report", filepath.Join(parent, "report.json")}
			if in != "" {
				args = append(args, "--in", in, "--out", filepath.Join(parent, "capture"))
			}
			r := runTraced(t, args...)
			if got := string(readFile(t, filepath.Join(parent, partMetrics))); strings.Contains(got, mac) || r.code != 0 {
				t.Errorf("with input %q: exited %d, the metrics became %q; want the MAC replaced", in, r.code, got)
			}
		}
	})
}

// twinOrdinals holds sanitize's waiver file holding in verify when a twin has a sibling of the same place shown.
func twinOrdinals(t *testing.T) {
	t.Run("a twin beside a sibling keeps its ordinal, so sanitize's waivers hold in verify", func(t *testing.T) {
		in := small(t, nil, jsonAt(sys, `{"MACAddress": "0E:11:22:33:44:a6", "Oem": {"eth 0E:11:22:33:44:a6": 1,`+
			` "eth 0E:11:22:33:44:a0": 2}}`))
		out, _ := sanitized(t, in, testKey)
		var all, scanOnly []waiverLine
		for _, f := range reportOf(t, out).Findings {
			all = append(all, waiverFor(f, "reviewed"))
			if f.Kind == "scan" {
				scanOnly = append(scanOnly, waiverFor(f, "reviewed"))
			}
		}
		if _, r := sanitized(t, in, testKey, "--waivers", writeTemp(t, "w.jsonl", waivers(all...))); r.code != 0 {
			t.Errorf("sanitize with its own waivers exited %d", r.code)
		}
		if v := runVerify(t, "--in", out, "--waivers", writeTemp(t, "w.jsonl", waivers(all...))); v.code != 0 {
			t.Errorf("verify with sanitize's waivers exited %d: %s", v.code, v.stderr)
		}
		if v := runVerify(t, "--in", out, "--waivers", writeTemp(t, "s.jsonl", waivers(scanOnly...))); v.code != 1 {
			t.Errorf("verify without the kept waiver exited %d; the twin must stay open", v.code)
		}
	})
}

// stringBodies holds a body that is one string holding JSON read as an embedded document, its names swept and no
// finding of its own; strings that start as JSON but are not read are noted.
func stringBodies(t *testing.T) {
	t.Run("a string body holding JSON is embedded; strings not read as JSON are noted", func(t *testing.T) {
		const serial = "RVSER21802"
		deep := jsonText(t, map[string]string{"b": jsonText(t, map[string]string{"c": "x"})})
		in := small(t, nil, jsonAt(sys, jsonText(t, map[string]any{"SerialNumber": serial, "Tail": `{"a": 1} x`,
			"Deep": jsonText(t, map[string]string{"a": deep}), "Bracket": "[Note] x", "Ok": `{"a": "b"}`, "Plain": "plain"})),
			jsonAt(sys+"/Str", jsonText(t, `{"`+serial+`": 1, "k": "`+serial+`"}`)))
		out, r := sanitized(t, in, testKey)
		if left := remaining(t, out, r, serial); len(left) > 0 {
			t.Errorf("%q remain", left)
		}
		report := reportOf(t, out)
		if findingIn(report, fileOf(t, out, sys+"/Str"), func(f reportFinding) bool { return true }) {
			t.Errorf("the string body has a finding: %+v", report.Findings)
		}
		var noted []string
		for _, f := range report.Findings {
			if f.File == fileOf(t, out, sys) && f.Kind == "notice" && f.Matcher == "embedded" {
				noted = append(noted, f.Pointer)
			}
		}
		slices.Sort(noted)
		// A bracketed word does not start JSON, so of the three strings that start with a bracket two are noted.
		if want := []string{"/<match>#1", "/<match>#2"}; !slices.Equal(noted, want) {
			t.Errorf("embedded notices at %v, want the two strings that start as JSON and are not read", noted)
		}
	})
}

// certificateHosts holds a Certificate body's names outside its subject and issuer no words by a Manufacturer value.
func certificateHosts(t *testing.T) {
	t.Run("a Certificate body's host name equal to a Manufacturer value is no word", func(t *testing.T) {
		in := small(t, nil, jsonAt(sys+"/Cert", `{"@odata.type": "#Certificate.v1_5_0.Certificate", "HostName": "rvacme216"}`),
			jsonAt(sys, classify("Manufacturer", "rvacme216", "Description", "see rvacme216")))
		out, r := sanitized(t, in, testKey)
		if left := remaining(t, out, r, "rvacme216"); len(left) > 0 {
			t.Errorf("the certificate's host name equal to a Manufacturer value remains")
		}
	})
}

// valueURLs holds a query or fragment value that is a path, or a URL with no path, read as part of the query it
// stands in: redacted, its host classed, the pairs after it read on with the owning URL's options.
func valueURLs(t *testing.T) {
	t.Run("a path or a pathless URL as a query value is part of the query; plain text still starts a path", func(t *testing.T) {
		values := []string{
			"https://rvq1.example/dl?file=/Zqwrtp123451", "/cgi/dl?file=/Zqwrtp123452&u=1",
			"https://rvq1.example/x?redirect=/users/rvjsmith42/home", "https://rvq1.example/x#state=/Zqwrtp123455",
			"https://rvq1.example/x?a=b,/Zqwrtp123456", "https://rvq1.example/cb?next=/b&$tok=Zqwrtp123458",
			"https://rvq1.example/cb?next=/b&only=Zqwrtp123459", "https://rvq1.example/cb?a=1;/b&$select=Zqwrtp12345a",
			"https://rvq2.example/x?u=https://rvq3.example&tok=Zqwrtp12345b",
			"https://rvq2.example/x?u=//rvq4.example&tok=Zqwrtp12345c",
			"https://rvq2.example/x?u=https://rvq5.example:8443&tok=Zqwrtp12345d",
			"https://rvq2.example/x?src=rvq6.example:/vol&tok=Zqwrtp12345e", "/redfish/v1/x?u=https://rvq7.example&$skip=2",
			"Image=/img?token=Zqwrtp12345f", "/redfish/v1/Systems?$expand",
		}
		in := small(t, nil, jsonAt(sys, jsonText(t, map[string]any{residueArray: values,
			"@odata.context": "/redfish/v1/$metadata?u=https://rvq8.example&tok=Zqwrtp12345g"})))
		out, r := sanitized(t, in, testKey)
		want := []string{
			"https://HOST/dl?file=<redacted:13>", "/cgi/dl?file=<redacted:13>&u=<redacted:1>",
			"https://HOST/x?redirect=<redacted:22>", "https://HOST/x#state=<redacted:13>", "https://HOST/x?a=<redacted:15>",
			"https://HOST/cb?next=<redacted:2>&$tok=<redacted:12>", "https://HOST/cb?next=<redacted:2>&only=<redacted:12>",
			"https://HOST/cb?a=<redacted:1>;/b&$select=<redacted:12>", "https://HOST/x?u=https://HOST&tok=<redacted:12>",
			"https://HOST/x?u=//HOST&tok=<redacted:12>", "https://HOST/x?u=https://HOST:8443&tok=<redacted:12>",
			"https://HOST/x?src=HOST:/vol&tok=<redacted:12>", "/redfish/v1/x?u=https://HOST&$skip=2",
			"Image=/img?token=<redacted:12>", "/redfish/v1/Systems?$expand",
		}
		forms := map[string]string{"/@odata.context": "/redfish/v1/$metadata?u=https://rvq8.example&tok=<redacted:12>"}
		for i, w := range want {
			forms["/"+residueArray+"/"+strconv.Itoa(i)] = w
		}
		formsAt(t, out, forms)
		var tokens []string
		for _, c := range "123456789abcdefg" {
			tokens = append(tokens, "Zqwrtp12345"+string(c))
		}
		if left := remaining(t, out, r, append(tokens, "rvjsmith42", "rvq1", "rvq2", "rvq3", "rvq4", "rvq5", "rvq6",
			"rvq7")...); len(left) > 0 {
			t.Errorf("%q remain", left)
		}
	})
	t.Run("a member name holding a path value or a pathless URL in a query gives a kept finding for it", func(t *testing.T) {
		in := small(t, nil, jsonAt(sys, `{"Oem": {"see /x?file=/rvkept1 and /y?u=https://h.example&tok=rvkept2": 1}}`))
		out, _ := sanitized(t, in, testKey)
		n := 0
		for _, f := range reportOf(t, out).Findings {
			if f.Kind == "kept" && f.Matcher == "kept-secret" {
				n++
			}
		}
		if n != 2 {
			t.Errorf("%d kept-secret findings, want the path value and the token: %+v", n, reportOf(t, out).Findings)
		}
	})
}

// labelForms2 holds MACs after a one-letter label with digits, after a label and an index, and after a hex word
// collected in any member; an IPv6 address's head and tail, and x:0:, are none.
func labelForms2(t *testing.T) {
	t.Run("MACs after p1:, Port:1:, eth0:1: and ab12: are collected; address groups are not", func(t *testing.T) {
		macs := []string{"p1:0a:1b:2c:3d:4e:21", "x1:0a:1b:2c:3d:4e:18", "Port:1:0a:1b:2c:3d:4e:10", "eth0:1:0a:1b:2c:3d:4e:15",
			"ab12:0a:1b:2c:3d:4e:17"}
		quiet := []string{"fd12::11:22:33:44:55:66", "11:22:33:44:55:68::1", "x:0:0a:1b:2c:3d:4e:0b"}
		for _, m := range macs {
			pairs := m[len(m)-17:]
			for _, member := range []string{"DisplayName", "Description"} {
				out, r := sanitized(t, small(t, nil, jsonAt(sys, classify(member, "link "+m+" up"))), testKey)
				g := stringAt(t, decoded(t, bodyFor(t, out, sys)), "/"+member)
				if strings.Contains(g, pairs) || r.code != 0 {
					t.Errorf("%s in %s became %q, exit %d; want it collected in any member", m, member, g, r.code)
				}
			}
		}
		// The address groups are no MAC: the two addresses are collected as addresses, x:0: is kept.
		for _, q := range quiet {
			out, _ := sanitized(t, small(t, nil, jsonAt(sys, classify("UefiDevicePath", "IPv6("+q+")"))), testKey)
			g := stringAt(t, decoded(t, bodyFor(t, out, sys)), "/UefiDevicePath")
			inner := strings.TrimSuffix(strings.TrimPrefix(g, "IPv6("), ")")
			if strings.HasPrefix(q, "x:") && g != "IPv6("+q+")" || !strings.HasPrefix(q, "x:") && !inReserved6(inner) {
				t.Errorf("%s became %q; it is no MAC", q, g)
			}
		}
	})
}

const proseRegistry = "/redfish/v1/Registries/RvVendor.1.0.0"

// accountAt is a manager account body with its user name and e-mail.
func accountAt(id, user, mail string) served {
	return jsonAt("/redfish/v1/AccountService/Accounts/"+id, `{"@odata.id":"/redfish/v1/AccountService/Accounts/`+id+
		`","@odata.type":"#ManagerAccount.v1_8_0.ManagerAccount","Id":"`+id+`","UserName":"`+user+
		`","EmailAddress":"`+mail+`","RoleId":"Operator"}`)
}

// registryWith is a message registry whose one message's Message and Resolution are text.
func registryWith(text string) served {
	return jsonAt(proseRegistry, `{"@odata.type":"#MessageRegistry.v1_4_0.MessageRegistry","Id":"RvVendor.1.0.0",`+
		`"Name":"Vendor Message Registry","Language":"en","RegistryPrefix":"RvVendor","RegistryVersion":"1.0.0",`+
		`"OwningEntity":"Vendor","Messages":{"LinkDown":{"Description":"Indicates a fault.","Message":"`+text+
		`","Severity":"Warning","NumberOfArgs":0,"Resolution":"`+text+`"}}}`)
}

// A registry's prose is public text: a name or account original that is a bare word of no dot or digit, an account's
// name or a name's part, is kept there, where replacing it would tie the word to its pseudonym, and the place is listed
// for review rather than reported as left. Elsewhere it is swept as ever; and an original with a dot or digit, or one
// collected under another class too, is swept in the prose as well.
func TestRegistryProseWords(t *testing.T) {
	const text = "Check the rvplugwire and the rvmailpart. Ask rvhost7 at rvbox.corp.example or rvserialword."
	in := small(t, nil, accountAt("4", "rvplugwire", "rvmailpart@corp.example"), accountAt("5", "rvhost7", "x@y.example"),
		jsonAt(sys, classify("HostName", "rvbox.corp.example", "SerialNumber", "rvserialword",
			"Description", "the rvplugwire and the rvmailpart")),
		registryWith(text))
	out, _ := sanitized(t, in, testKey)
	doc := decoded(t, bodyFor(t, out, proseRegistry))
	for _, p := range []string{"/Messages/LinkDown/Message", "/Messages/LinkDown/Resolution"} {
		got := stringAt(t, doc, p)
		for _, word := range []string{"rvplugwire", "rvmailpart"} {
			if !strings.Contains(got, "the "+word) {
				t.Errorf("%s: the bare word %s is not kept in the registry's prose: %q", p, word, got)
			}
		}
		for _, swept := range []string{"rvhost7", "rvbox.corp.example", "rvserialword"} {
			if strings.Contains(got, swept) {
				t.Errorf("%s: %s, which has a dot or digit or another class, is left in the prose", p, swept)
			}
		}
	}
	if got := stringAt(t, decoded(t, bodyFor(t, out, sys)), "/Description"); strings.Contains(got, "rvplugwire") ||
		strings.Contains(got, "rvmailpart") {
		t.Errorf("outside a registry the words are kept: %q", got)
	}
	report := reportOf(t, out)
	file := fileOf(t, out, proseRegistry)
	for _, p := range []string{"/Messages/LinkDown/Message", "/Messages/LinkDown/Resolution"} {
		if !slices.Contains(report.Review, reviewLine{file, p}) {
			t.Errorf("the prose at %s is not listed for review: %+v", p, report.Review)
		}
	}
	if findingIn(report, file, func(reportFinding) bool { return true }) {
		t.Errorf("the registry's kept words are reported as left: %+v", report.Findings)
	}
	if v := runVerify(t, "--in", out); v.code != 0 {
		t.Errorf("verify of the output: exit %d (%q)", v.code, v.stderr)
	}
}

// A registry's prose holding no original is not listed for review, and nor is prose holding a word the rules skip,
// which is never registered as an original: the word stays, and nothing is left to list.
func TestRegistryProsePlain(t *testing.T) {
	for name, tc := range map[string]struct {
		account served
		text    string
	}{
		"no original":        {accountAt("4", "rvplugwire", "rvmailpart@corp.example"), "Check the cable."},
		"a skip-listed word": {accountAt("4", "admin", "admin@corp.example"), "Ask admin."},
	} {
		t.Run(name, func(t *testing.T) {
			out, _ := sanitized(t, small(t, nil, tc.account, registryWith(tc.text)), testKey)
			file := fileOf(t, out, proseRegistry)
			if slices.ContainsFunc(reportOf(t, out).Review, func(l reviewLine) bool { return l.File == file }) {
				t.Errorf("prose %q is listed for review", tc.text)
			}
			got := stringAt(t, decoded(t, bodyFor(t, out, proseRegistry)), "/Messages/LinkDown/Message")
			if got != tc.text {
				t.Errorf("the prose became %q, want it left as %q", got, tc.text)
			}
		})
	}
}

// A trace's registry answer is prose as a capture's is: the bare word kept there and swept in another answer.
func TestTraceRegistryProse(t *testing.T) {
	acct := `{"@odata.type":"#ManagerAccount.v1_8_0.ManagerAccount","Id":"4","UserName":"rvplugwire","RoleId":"Operator"}`
	reg := registryWith("Check the rvplugwire.")
	dir := handTrace(t, handHost, []handLine{get("/redfish/v1/AccountService/Accounts/4", 200, jsonType, acct),
		get(proseRegistry, 200, jsonType, reg.body), get("/redfish/v1/Systems/1", 200, jsonType,
			`{"Description":"the rvplugwire"}`)}, "", nil)
	r, out := sanitizeHand(t, dir, testKey)
	if r.code != 0 && r.code != 1 {
		t.Fatalf("sanitize: exit %d (%q)", r.code, r.stderr)
	}
	tr := readTraced(t, out)
	_, regLine := tracedLine(t, tr, "GET", proseRegistry, 1)
	if got := string(sideOf(t, out, regLine.RespBody)); !strings.Contains(got, "the rvplugwire") {
		t.Errorf("the registry's prose lost the bare word: %s", got)
	}
	_, sysLine := tracedLine(t, tr, "GET", "/redfish/v1/Systems/1", 1)
	if got := string(sideOf(t, out, sysLine.RespBody)); strings.Contains(got, "rvplugwire") {
		t.Errorf("another answer kept the word: %s", got)
	}
}
