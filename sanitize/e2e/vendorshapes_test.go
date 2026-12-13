// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"crypto/x509/pkix"
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sineferro/tyto/internal/format/capdir"
)

func wordBound(w string) *regexp.Regexp { return regexp.MustCompile(`\b` + w + `\b`) }

// isMacPseudonym says whether p is a MAC pseudonym of o: o's notation and case, its OUI, the fourth octet 5A and
// its last two octets drawn anew.
func isMacPseudonym(o, p string) bool {
	d, e := hexDigits(o), hexDigits(p)
	return sameHex(o, p) && len(d) == 12 && strings.EqualFold(e[:6], d[:6]) && strings.EqualFold(e[6:8], "5a") &&
		!strings.EqualFold(e[8:], d[8:])
}

// placesIn are the findings of the report at file and pointer.
func placesIn(r wantReport, file, pointer string) []reportFinding {
	var out []reportFinding
	for _, f := range r.Findings {
		if f.File == file && f.Pointer == pointer {
			out = append(out, f)
		}
	}
	return out
}

// fileOf is the output body file of the line for url.
func fileOf(t *testing.T, out, url string) string {
	t.Helper()
	d := openCapture(t, out)
	return d.Requests[lineOf(t, d, url)].Body.File
}

// summary are the lines tyto capture sanitize printed beyond its report and review lines.
func summaryLines(r ran) []string {
	var out []string
	for _, l := range strings.Split(strings.TrimSpace(r.stdout), "\n") {
		if !strings.HasPrefix(l, "tyto capture sanitize: report ") &&
			l != "tyto capture sanitize: review the report before sharing the output" {
			out = append(out, l)
		}
	}
	return out
}

// TestVendorShapes runs the sanitizer over synthetic bodies in vendor-style shapes: dotted attribute names, OEM
// members, probes and the forms their values take.
func TestVendorShapes(t *testing.T) {
	t.Run("T-SAN-211", func(t *testing.T) {
		const attrs = "/redfish/v1/Managers/1/Attributes"
		hex64 := strings.Repeat("4f3e2d1c", 8)
		secrets := map[string]string{"Users.2.SHA256Password": hex64,
			"Users.2.SHA256PasswordSalt": "9a8b7c6d5e4f30211203f4e5d6c7b8a9",
			"Users.2.MD5v3Key":           "1f2e3d4c5b6a79880897a6b5c4d3e2f1", "Users.2.SHA1v3Key": "rv-sha1-v3-key-planted-0001",
			"Users.2.IPMIKey": "0102030405060708090a0b0c0d0e0f1011121314"}
		macs := map[string]string{"CurrentNIC.1.MACAddress2": "02:00:00:C1:D2:E3", "NIC.1.SwitchConnection": "02:00:00:C1:D2:E4"}
		unruled := map[string]string{"Users.2.Privilege": "0x1FF0", "Users.2.Enable": "Enabled",
			"Users.2.PasswordPolicy": "RvStrict7", "CurrentNIC.1.MACAddressSource": "RvFactory9",
			"SysLog.1.SysLogEnable": "Enabled"}
		members := map[string]string{"SysLog.1.Server1": "203.0.113.81"}
		for _, m := range []map[string]string{secrets, macs, unruled} {
			for k, v := range m {
				members[k] = v
			}
		}
		const context = "/redfish/v1/$metadata#VendorAttributes.VendorAttributes"
		dotted, err := json.Marshal(map[string]any{"@odata.id": attrs, "@odata.type": "#VendorAttributes.v1_0_0.VendorAttributes",
			"@odata.context": context, "Attributes": members})
		if err != nil {
			t.Fatal(err)
		}
		const named = `{"@odata.type": "#ComputerSystem.v1_29_0.ComputerSystem", "Oem": {"Contoso": {` +
			`"SwitchConnectionID": "02:00:00:C1:D2:E5", "ExpressServiceCode": "40819273651", "EntitlementID": "RVENT0042ABCD",` +
			` "LicenseList": ["RVLIC9001XYZ"], "SyslogServer": "203.0.113.82"}}}`
		const vmType = `"@odata.type": "#VirtualMedia.v1_6_0.VirtualMedia", `
		in := small(t, nil, jsonAt(attrs, string(dotted)), jsonAt(sys, named),
			jsonAt("/redfish/v1/Managers/1/VirtualMedia/CD",
				`{`+vmType+`"Image": "https://rvimagehost.example/iso/install.iso"}`),
			jsonAt("/redfish/v1/Managers/1/VirtualMedia/Floppy", `{`+vmType+`"Image": "http://203.0.113.83/fw/rvfirmware.bin"}`),
			jsonAt("/redfish/v1/Managers/1/VirtualMedia/USB", `{`+vmType+`"Image": "rvlocal-media-7.img"}`))
		out, r := sanitized(t, in, testKey)
		doc := decoded(t, bodyFor(t, out, attrs))
		got := func(member string) string { return stringAt(t, doc, "/Attributes/"+member) }
		for k, v := range secrets {
			if g := got(k); g != fmt.Sprintf("<redacted:%d>", len(v)) {
				t.Errorf("%s: %q, want it redacted", k, g)
			}
		}
		for k, v := range macs {
			if g := got(k); !isMacPseudonym(v, g) {
				t.Errorf("%s: %q, want a MAC pseudonym of %q", k, g, v)
			}
		}
		if g := got("SysLog.1.Server1"); !inReserved(g) {
			t.Errorf("SysLog.1.Server1: %q, want an IP pseudonym", g)
		}
		for k, v := range unruled {
			if g := got(k); g != v {
				t.Errorf("%s, which no rule names, became %q", k, g)
			}
		}
		// An annotation's last dot-separated part is no member name a rule reads.
		if g := stringAt(t, doc, "/@odata.context"); g != context {
			t.Errorf("@odata.context became %q", g)
		}
		sysDoc := decoded(t, bodyFor(t, out, sys))
		oemOf := func(p string) string { return stringAt(t, sysDoc, "/Oem/Contoso/"+p) }
		if g := oemOf("SwitchConnectionID"); !isMacPseudonym("02:00:00:C1:D2:E5", g) {
			t.Errorf("SwitchConnectionID: %q, want a MAC pseudonym", g)
		}
		for p, v := range map[string]string{"ExpressServiceCode": "40819273651", "EntitlementID": "RVENT0042ABCD",
			"LicenseList/0": "RVLIC9001XYZ"} {
			if g := oemOf(p); g == v || !sameShape(v, g) {
				t.Errorf("%s: %q, want a serial pseudonym of %q", p, g, v)
			}
		}
		if g := oemOf("SyslogServer"); !inReserved(g) {
			t.Errorf("SyslogServer: %q, want an IP pseudonym", g)
		}
		// An image's host is classed as a URL's; its path, or the whole of a relative image, is a name original
		// drawn in the image's own shape.
		cd := stringAt(t, decoded(t, bodyFor(t, out, "/redfish/v1/Managers/1/VirtualMedia/CD")), "/Image")
		host, path, _ := strings.Cut(strings.TrimPrefix(cd, "https://"), "/")
		if !fqdnForm.MatchString(host) || !imageForm("/iso/install.iso", "/"+path) {
			t.Errorf("a URL Image became %q; want its host a name pseudonym and its path an image pseudonym", cd)
		}
		floppy := stringAt(t, decoded(t, bodyFor(t, out, "/redfish/v1/Managers/1/VirtualMedia/Floppy")), "/Image")
		ip, path, _ := strings.Cut(strings.TrimPrefix(floppy, "http://"), "/")
		if !inReserved(ip) || !imageForm("/fw/rvfirmware.bin", "/"+path) {
			t.Errorf("a URL Image became %q; want its host an IP pseudonym and its path an image pseudonym", floppy)
		}
		usb := stringAt(t, decoded(t, bodyFor(t, out, "/redfish/v1/Managers/1/VirtualMedia/USB")), "/Image")
		if !imageForm("rvlocal-media-7.img", usb) {
			t.Errorf("a relative Image became %q; want an image pseudonym", usb)
		}
		var left []string
		for _, v := range secrets {
			left = append(left, v)
		}
		for _, v := range macs {
			left = append(left, v)
		}
		everyClassGone(t, out, r, in, append(slices.Clone(left), "203.0.113.81", "203.0.113.82", "203.0.113.83",
			"rvimagehost.example", "install.iso", "rvfirmware", "rvlocal-media-7", "02:00:00:C1:D2:E5", "40819273651",
			"RVENT0042ABCD", "RVLIC9001XYZ"))
		if l := remaining(t, out, r, left...); len(l) > 0 {
			t.Errorf("secrets remain: %q", l)
		}
		ruleMatching(t)
		urlHosts(t)
		urlForms(t)
		annotationURLs(t)
		hostForms(t)
		urlValues(t)
		opaqueSecret(t)
		nestedURLs(t)
		passwordStops(t)
		queryForms(t)
		escapedText(t)
		fieldURLs(t)
		valueURLs(t)
	})

	t.Run("T-SAN-212", func(t *testing.T) {
		const (
			schemaURL = "/redfish/v1/Schemas/RvThing.v1_0_0.json"
			oemURL    = "/redfish/v1/Managers/1/Oem/RvSchema"
			schema    = `{"$id": "http://redfish.dmtf.org/schemas/v1/RvThing.v1_0_0.json", "$schema":` +
				` "http://redfish.dmtf.org/schemas/v1/redfish-schema-v1.json", "definitions": {"RvThing": {"type": "object",` +
				` "properties": {"Password": {"type": ["string", "null"], "description": "The password of the account."},` +
				` "SerialNumber": {"type": ["string", "null"], "enum": ["RvModeAlpha", "RvModeBeta"],` +
				` "description": "The serial number of the unit."}, "HostName": {"type": "string",` +
				` "description": "The host name of the unit."}, "MACAddress": {"$ref": "#/definitions/MAC", "readonly": true}}}}}`
			oemSchema = `{"$schema": "http://json-schema.org/draft-07/schema#", "title": "RvOemSchema", "properties":` +
				` {"UserName": {"type": "string", "description": "The account name."}, "Address": {"type": "string",` +
				` "pattern": "^[0-9.]+$"}}}`
			note = "The serial number of the unit. The password of the account. The host name of the unit. string null"
		)
		live := `{"@odata.type": "#ComputerSystem.v1_29_0.ComputerSystem", "Password": "rvlivesecret77",` +
			` "SerialNumber": "RVSER21201", "HostName": "rvlivehost21", "UserName": "rvliveuser21", "Description": "` + note +
			`", "Oem": {"Rv": {"Mode": "RvModeAlpha"}}}`
		in := small(t, nil, jsonAt(schemaURL, schema), jsonAt(oemURL, oemSchema), jsonAt(sys, live))
		out, _ := sanitized(t, in, testKey)
		if got := string(bodyFor(t, out, schemaURL)); got != schema {
			t.Errorf("%s, a JSON Schema, became %q", schemaURL, got)
		}
		// One that names its schema outside the schemas is sanitized as a resource, with a notice.
		rep := reportOf(t, out)
		if !noticeIn(rep, fileOf(t, out, oemURL), "schema") || noticeIn(rep, fileOf(t, out, schemaURL), "schema") {
			t.Errorf("schema notices %+v; want the one outside the schemas alone", rep.Findings)
		}
		doc := decoded(t, bodyFor(t, out, sys))
		if g := stringAt(t, doc, "/Password"); g != "<redacted:14>" {
			t.Errorf("the live Password became %q", g)
		}
		if g := stringAt(t, doc, "/SerialNumber"); g == "RVSER21201" || !sameShape("RVSER21201", g) {
			t.Errorf("the live SerialNumber became %q", g)
		}
		if g := stringAt(t, doc, "/HostName"); !hostForm.MatchString(g) {
			t.Errorf("the live HostName became %q", g)
		}
		if g := stringAt(t, doc, "/UserName"); !userForm.MatchString(g) {
			t.Errorf("the live UserName became %q", g)
		}
		// The schema's words were not collected, and those the misplaced one's rules collected are replaced only where
		// classed: they stand in the live body.
		if g := stringAt(t, doc, "/Description"); g != note {
			t.Errorf("free text holding the schemas' words became %q", g)
		}
		if g := stringAt(t, doc, "/Oem/Rv/Mode"); g != "RvModeAlpha" {
			t.Errorf("a value equal to a schema's enum became %q", g)
		}
		schemaBodies(t)
		liveSchemas(t)
		lateAnnotations(t)
	})

	t.Run("T-SAN-213", func(t *testing.T) {
		const (
			serial, mac, ip = "RVSER21301", "02:00:00:C3:D4:E5", "203.0.113.91"
			registryURL     = "/redfish/v1/Registries/RvEvents.1.0.0.json"
			plainURL        = "/redfish/v1/Registries/RvPlain.1.0.0.json"
			schemaURL       = "/redfish/v1/Schemas/RvUnit.v1_0_0.json"
			metadataURL     = "/redfish/v1/$metadata"
			registry        = `{"@odata.type": "#MessageRegistry.v1_4_0.MessageRegistry", "Id": "RvEvents.1.0.0",` +
				` "SupportedSystems": [{"SystemId": "` + serial + `", "ProductName": "RvServer"}], "Messages": {"RvLinkUp":` +
				` {"Description": "Link up on ` + mac + ` at ` + ip + `", "NumberOfArgs": 0, "Severity": "OK"}}}`
			plain  = `{"@odata.type": "#MessageRegistry.v1_4_0.MessageRegistry", "Messages": {"RvOk": {"Message": "All good"}}}`
			schema = `{"$schema": "http://json-schema.org/draft-07/schema#", "description": "Built for ` + serial +
				` with ` + mac + `", "properties": {"MACAddress": {"type": "string", "default": "` + ip + `"}}}`
			metadata = `<?xml version="1.0"?><edmx:Edmx Version="4.0"><!-- unit ` + serial + ` mac ` + mac + ` ip ` + ip +
				` --></edmx:Edmx>`
		)
		live := classify("SerialNumber", serial, "MACAddress", mac, "Address", ip)
		in := small(t, nil, jsonAt(sys, live), jsonAt(registryURL, registry), jsonAt(plainURL, plain),
			jsonAt(schemaURL, schema), served{metadataURL, metadata, [][2]string{{"Content-Type", "application/xml"}}})
		out, _ := sanitized(t, in, testKey)
		doc := decoded(t, bodyFor(t, out, sys))
		ps, pm, pi := stringAt(t, doc, "/SerialNumber"), stringAt(t, doc, "/MACAddress"), stringAt(t, doc, "/Address")
		if ps == serial || pm == mac || pi == ip {
			t.Fatalf("the live body kept an original: %q %q %q", ps, pm, pi)
		}
		swept := strings.NewReplacer(serial, ps, mac, pm, ip, pi)
		for url, body := range map[string]string{registryURL: registry, schemaURL: schema, metadataURL: metadata} {
			if got, want := string(bodyFor(t, out, url)), swept.Replace(body); got != want {
				t.Errorf("%s became %q, want %q: its originals replaced, every other byte kept", url, got, want)
			}
		}
		if got := string(bodyFor(t, out, plainURL)); got != plain {
			t.Errorf("a registry holding no original became %q", got)
		}
		verbatimLinks(t)
		verbatimURLs(t)
		encodedVerbatim(t)
	})

	t.Run("T-SAN-214", func(t *testing.T) {
		const (
			accounts = "/redfish/v1/AccountService/Accounts"
			wordAcct = accounts + "/Power"
			otherAcc = accounts + "/rvoperator7"
			cert     = "/redfish/v1/Managers/1/NetworkProtocol/HTTPS/Certificates/1"
			gpu      = "/redfish/v1/Systems/1/Processors/GPU1"
			task     = "/redfish/v1/TaskService/Tasks/1"
			message  = "storage rebuild finished on rvsite.example"
			drive    = "/redfish/v1/Chassis/1/Drives/1"
			eth      = "/redfish/v1/Managers/1/EthernetInterfaces/1"
			gpu2     = "/redfish/v1/Systems/1/Processors/GPU2"
			serial   = "RVSER21401"
			vendor   = "RVSER21402"
			mac      = "02:00:00:C4:D5:E6"
			// Each segment equals a member name of the schema, which a name or account word would keep.
			serialURL = "/redfish/v1/Chassis/1/" + serial
			macURL    = "/redfish/v1/Chassis/1/Ports/" + mac
		)
		account := func(url, name string) string {
			return `{"@odata.id": "` + url + `", "@odata.type": "#ManagerAccount.v1_0_0.ManagerAccount", "Id": "` + name +
				`", "Name": "` + name + `", "UserName": "` + name + `"}`
		}
		pem := fixedCert(t, pkix.Name{CommonName: "rvcert.small.example", Organization: []string{"RvAcme"}})
		certBody, err := json.Marshal(map[string]any{"@odata.type": "#Certificate.v1_0_0.Certificate", "CertificateString": pem,
			"Subject": map[string]string{"CommonName": "rvcert.small.example", "Organization": "RvAcme"}})
		if err != nil {
			t.Fatal(err)
		}
		in := small(t, nil,
			jsonAt("/redfish/v1/Chassis/1", `{"@odata.type": "#Chassis.v1_0_0.Chassis", "Power": {"@odata.id":`+
				` "/redfish/v1/Chassis/1/Power"}, "`+serial+`": {"@odata.id": "`+serialURL+`",`+
				` "Description": "ops@rv-residue.example", "UserName": "Power"}, "`+
				mac+`": {"@odata.id": "`+macURL+`"}}`),
			jsonAt(serialURL, `{"@odata.id": "`+serialURL+`", "Status": "OK"}`),
			jsonAt(macURL, `{"@odata.id": "`+macURL+`", "Status": "OK"}`),
			jsonAt(drive, classify("Id", serial, "Name", serial, "SerialNumber", serial, "Description",
				"drive "+serial+" on "+mac)),
			jsonAt(eth, classify("Id", mac, "MACAddress", mac)),
			jsonAt(gpu2, classify("Manufacturer", vendor, "SerialNumber", vendor)),
			jsonAt(sys, `{"@odata.type": "#ComputerSystem.v1_29_0.ComputerSystem", "HostName": "storage.rvsite.example",`+
				` "Storage": {"@odata.id": "/redfish/v1/Systems/1/Storage"}}`),
			jsonAt(accounts, `{"Members": [{"@odata.id": "`+wordAcct+`"}, {"@odata.id": "`+otherAcc+`"}]}`),
			jsonAt(wordAcct, account(wordAcct, "Power")), jsonAt(otherAcc, account(otherAcc, "rvoperator7")),
			jsonAt(cert, string(certBody)),
			jsonAt(gpu, `{"@odata.type": "#Processor.v1_0_0.Processor", "Manufacturer": "RvAcme", "Model": "RvG100"}`),
			jsonAt(task, `{"@odata.type": "#Task.v1_0_0.Task", "Messages": [{"Message": "`+message+`"}]}`))
		out, r := sanitized(t, in, testKey)
		d, report := openCapture(t, out), reportOf(t, out)
		word := decoded(t, bodyFor(t, out, wordAcct))
		if g := stringAt(t, word, "/UserName"); !userForm.MatchString(g) {
			t.Errorf("the word account's UserName, its classed place, became %q", g)
		}
		for _, p := range []string{"/Id", "/Name"} {
			if g := stringAt(t, word, p); g != "Power" {
				t.Errorf("the word account's %s became %q", p, g)
			}
		}
		if g := stringAt(t, word, "/@odata.id"); g != wordAcct {
			t.Errorf("the word account's @odata.id became %q", g)
		}
		members := decoded(t, bodyFor(t, out, accounts))
		if g := stringAt(t, members, "/Members/0/@odata.id"); g != wordAcct {
			t.Errorf("the collection's link to the word account became %q", g)
		}
		if g := stringAt(t, decoded(t, bodyFor(t, out, gpu)), "/Manufacturer"); g != "RvAcme" {
			t.Errorf("the Manufacturer equal to a certificate's O became %q", g)
		}
		cd := decoded(t, bodyFor(t, out, cert))
		if g := stringAt(t, cd, "/Subject/Organization"); g == "RvAcme" || !hostForm.MatchString(g) {
			t.Errorf("the certificate's O in its classed place became %q", g)
		}
		if c := regenerated(t, stringAt(t, cd, "/CertificateString")); slices.Contains(c.Subject.Organization, "RvAcme") {
			t.Errorf("the regenerated certificate keeps the O %v", c.Subject.Organization)
		}
		if g := stringAt(t, decoded(t, bodyFor(t, out, sys)), "/HostName"); !fqdnForm.MatchString(g) {
			t.Errorf("the host name became %q", g)
		}
		msg := stringAt(t, decoded(t, bodyFor(t, out, task)), "/Messages/0/Message")
		if rest, ok := strings.CutPrefix(msg, "storage rebuild finished on "); !ok || strings.Contains(rest, "rvsite") {
			t.Errorf("the message became %q; want the word part kept and the domain replaced", msg)
		}
		for _, want := range []struct{ url, pointer string }{{wordAcct, "/UserName"}, {sys, "/HostName"},
			{cert, "/Subject/Organization"}} {
			if !slices.Contains(report.Review, reviewLine{fileOf(t, out, want.url), want.pointer}) {
				t.Errorf("the word original at %s %s is not listed for review: %+v", want.url, want.pointer, report.Review)
			}
		}
		// A non-word original is swept everywhere, its URLs included, and is not listed.
		// The output keeps every line in the input's order, so the non-word account's body is at its input line.
		other := d.Requests[lineOf(t, openCapture(t, in), otherAcc)].Body.File
		if slices.Contains(report.Review, reviewLine{other, "/UserName"}) {
			t.Errorf("the non-word account is listed for review: %+v", report.Review)
		}
		if left := remaining(t, out, r, "rvoperator7", "rvsite.example"); len(left) > 0 {
			t.Errorf("non-word originals remain: %q", left)
		}
		// A serial no vocabulary name, or a MAC, is never a word, whatever member name, path segment or Manufacturer it
		// also equals.
		dd := decoded(t, bodyFor(t, out, drive))
		for _, p := range []string{"/Id", "/Name"} {
			if g := stringAt(t, dd, p); g == serial || !sameShape(serial, g) {
				t.Errorf("the drive's %s, a serial that is also a member name, became %q", p, g)
			}
		}
		if g := stringAt(t, dd, "/Description"); strings.Contains(g, serial) || strings.Contains(g, mac) {
			t.Errorf("free text kept a serial or MAC that is also a member name: %q", g)
		}
		if g := stringAt(t, decoded(t, bodyFor(t, out, eth)), "/Id"); !isMacPseudonym(mac, g) {
			t.Errorf("the interface's Id, a MAC that is also a member name, became %q", g)
		}
		if g := stringAt(t, decoded(t, bodyFor(t, out, gpu2)), "/Manufacturer"); g == vendor || !sameShape(vendor, g) {
			t.Errorf("a Manufacturer equal to a serial became %q", g)
		}
		// A serial or MAC as a member name outside Oem is no DMTF name: every pointer shown hides it.
		chassisFile := fileOf(t, out, "/redfish/v1/Chassis/1")
		if !findingIn(report, chassisFile, func(f reportFinding) bool { return f.Pointer == "/<match>/Description" }) {
			t.Errorf("findings %+v; want the residue under the serial at /<match>/Description", report.Findings)
		}
		if !slices.Contains(report.Review, reviewLine{chassisFile, "/<match>/UserName"}) {
			t.Errorf("review %+v; want the word under the serial at /<match>/UserName", report.Review)
		}
		for _, class := range []string{"serial", "mac"} {
			line := fmt.Sprintf("tyto capture sanitize: kept %s in %q at %q", class, chassisFile, "/<match>")
			if !slices.Contains(summaryLines(r), line) {
				t.Errorf("the summary %q lacks %q", summaryLines(r), line)
			}
		}
		var lines []waiverLine
		for _, f := range report.Findings {
			lines = append(lines, waiverFor(f, "reviewed"))
		}
		raw, err := os.ReadFile(defaultReport(out))
		if err != nil {
			t.Fatal(err)
		}
		for name, data := range map[string]string{"the report": string(raw), "what the run printed": r.stdout + r.stderr,
			"the waiver file": waivers(lines...)} {
			for _, v := range []string{serial, mac} {
				if strings.Contains(strings.ToLower(data), strings.ToLower(v)) {
					t.Errorf("%s shows %q", name, v)
				}
			}
		}
		// A serial or MAC is replaced in a URL path segment too, though the segment equals a member name.
		dout := openCapture(t, out)
		for i, req := range dout.Requests {
			if strings.Contains(req.URL, serial) || strings.Contains(req.URL, mac) {
				t.Errorf("line %d keeps a serial or MAC in its URL %q", i, req.URL)
			}
		}
		cdoc := decoded(t, bodyOf(t, dout, lineOf(t, openCapture(t, in), "/redfish/v1/Chassis/1")))
		for _, name := range []string{serial, mac} {
			if id := stringAt(t, cdoc, "/"+name+"/@odata.id"); strings.Contains(id, name) {
				t.Errorf("an @odata.id keeps the segment %q: %q", name, id)
			}
		}
		for _, url := range []string{serialURL, macURL} {
			i := lineOf(t, openCapture(t, in), url)
			if id := stringAt(t, bodyAt(t, dout, i), "/@odata.id"); id != dout.Requests[i].URL || id == url {
				t.Errorf("%s became %q at line %q; want its segment replaced alike in both", url, id, dout.Requests[i].URL)
			}
		}
		for _, url := range []string{drive, eth, gpu2} {
			file := fileOf(t, out, url)
			if slices.ContainsFunc(report.Review, func(e reviewLine) bool { return e.File == file }) {
				t.Errorf("%s, holding a serial or MAC, is listed for review: %+v", url, report.Review)
			}
		}
		wordPlaces(t)
		neverWords(t)
		nonDMTFNames(t)
		manufacturerNames(t)
		urlWords(t)
		certificateHosts(t)
	})

	t.Run("T-SAN-215", func(t *testing.T) {
		// The vendored vocabulary is data, checked first so nothing the tool does stops it.
		vocabularyPinned(t)
		const (
			note, other, twice = "0E:11:22:33:44:80 and 198.18.9.1", "0E:11:22:33:44:80", "0E:11:22:33:44:82 0E:11:22:33:44:82"
			noteB              = "0E:11:22:33:44:81 and 198.18.9.2"
		)
		// Each value an element of a DMTF-named array: A holds them at 0, 1 and 2; B its other value at A's 0 and
		// A's value from 1 at 3, where A has nothing. Both in a verbatim document, where the shapes are reported
		// rather than collected.
		a := small(t, nil, jsonAt(shapeSchema, jsonText(t, map[string][]string{residueArray: {note, other, twice}})))
		b := small(t, nil, jsonAt(shapeSchema, jsonText(t, map[string][]string{residueArray: {noteB, "plain", "plain", other}})))
		outA, _ := sanitized(t, a, testKey)
		outB, _ := sanitized(t, b, testKey)
		file := fileOf(t, outA, shapeSchema)
		if fileOf(t, outB, shapeSchema) != file {
			t.Fatal("the two captures hold their body in different files")
		}
		reportA := reportOf(t, outA)
		for _, f := range reportA.Findings {
			if f.SHA256 != wantPlaceSum(f.File, f.Pointer, f.Offset, f.Matcher, f.Kind) || f.Matcher == "" {
				t.Errorf("finding %+v; want the hash of its file, pointer, offset and matcher", f)
			}
		}
		n := placesIn(reportA, file, "/MessageArgs/0")
		ipOffset := len("0E:11:22:33:44:80 and ")
		if len(n) != 2 || n[0].Matcher == n[1].Matcher ||
			!slices.Equal([]int{min(n[0].Offset, n[1].Offset), max(n[0].Offset, n[1].Offset)}, []int{0, ipOffset}) {
			t.Errorf("/Note: %+v; want a MAC at 0 and an address at %d, told apart by matcher", n, ipOffset)
		}
		tw := placesIn(reportA, file, "/MessageArgs/2")
		if len(tw) != 2 || tw[0].Matcher != tw[1].Matcher || tw[0].Offset == tw[1].Offset {
			t.Errorf("/Twice: %+v; want one text twice as two findings, told apart by offset", tw)
		}
		var lines []waiverLine
		for _, f := range reportA.Findings {
			lines = append(lines, waiverFor(f, "reviewed"))
		}
		w := writeTemp(t, "a.jsonl", waivers(lines...))
		data, err := os.ReadFile(defaultReport(outA))
		if err != nil {
			t.Fatal(err)
		}
		wdata, err := os.ReadFile(w)
		if err != nil {
			t.Fatal(err)
		}
		strictReport(t, data, []string{note, other, twice, noteB, "198.18.9.1", "0E:11:22:33:44:82"})
		for _, text := range []string{note, other, twice, "198.18.9.1", "0E:11:22:33:44:82", strings.ToLower(other)} {
			if strings.Contains(string(data), sum(text)) || strings.Contains(string(wdata), sum(text)) {
				t.Errorf("a hash of %q is in the report or the waiver file", text)
			}
		}
		if again, r := sanitized(t, a, testKey, "--waivers", w); r.code != 0 || len(reportOf(t, again).UnusedWaivers) != 0 {
			t.Errorf("capture A with its own waivers: exited %d, unused %+v", r.code, reportOf(t, again).UnusedWaivers)
		}
		waivedB, r := sanitized(t, b, testKey, "--waivers", w)
		if r.code != 1 {
			t.Errorf("capture B with A's waivers exited %d, want 1 for the value at another place", r.code)
		}
		rb := reportOf(t, waivedB)
		for _, f := range placesIn(rb, file, "/MessageArgs/0") {
			if !f.Waived {
				t.Errorf("a finding at a waived place, another value there, is not waived: %+v", f)
			}
		}
		if e := placesIn(rb, file, "/MessageArgs/3"); len(e) != 1 || e[0].Waived {
			t.Errorf("/Elsewhere: %+v; want the same value at another place unwaived", e)
		}
		for _, u := range rb.UnusedWaivers {
			if u.Pointer != "/MessageArgs/1" && u.Pointer != "/MessageArgs/2" {
				t.Errorf("waiver %+v is unused in B, though its place is there", u)
			}
		}
		if len(rb.UnusedWaivers) != 3 {
			t.Errorf("unused %+v; want A's /Other and two /Twice waivers", rb.UnusedWaivers)
		}
		if v := runVerify(t, "--in", outA, "--waivers", w); v.code != 0 {
			t.Errorf("verify of A with its waivers, given no key, exited %d: %q", v.code, v.stderr)
		}
		if v := runVerify(t, "--in", outB, "--waivers", w); v.code != 1 || !strings.Contains(v.stderr, argAt(3)) ||
			strings.Contains(v.stderr, argAt(0)) {
			t.Errorf("verify of B with A's waivers exited %d, said %q; want /Elsewhere alone", v.code, v.stderr)
		}
		first := writeTemp(t, "v1.jsonl", strings.Replace(waivers(lines...), `{"waivers": 2}`, `{"waivers": 1}`, 1))
		if v := runVerify(t, "--in", outA, "--waivers", first); v.code != 2 {
			t.Errorf("verify with a waiver file of version 1 exited %d, want 2", v.code)
		}
		findingPlaces(t)
		contextShapes(t)
		maskedPointers(t)
		keyedMembers(t)
		siblingPlaces(t)
		keptMatchers(t)
		twinOrdinals(t)
	})

	t.Run("T-SAN-216", func(t *testing.T) {
		const (
			bare, colon, near, own = "0A1B2C3D4E5F", "0A:1B:2C:3D:4E:5F", "0E:11:22:33:44:A1", "02:00:00:5A:11:22"
			seven                  = "id 00:11:22:33:44:55:66 end"
		)
		nic := "port (MAC:" + bare + ") " + colon + " next to " + near + " and " + own
		args := jsonText(t, map[string][]string{residueArray: {nic, seven, "SN0A1B2C3D4E60"}})
		// In a verbatim document not on the pinned list the MACs are reported, one in a pseudonym's form too, for
		// none is written there; in a resource they are collected.
		out, _ := sanitized(t, small(t, nil, jsonAt(shapeSchema, args)), testKey)
		report, file := reportOf(t, out), fileOf(t, out, shapeSchema)
		got := placesIn(report, file, "/MessageArgs/0")
		var offsets []int
		for _, f := range got {
			if f.Matcher == "mac" {
				offsets = append(offsets, f.Offset)
			}
			for _, v := range []string{bare, colon, near, own} {
				if strings.Contains(strings.ToLower(f.Context), strings.ToLower(v)) {
					t.Errorf("finding %+v shows the MAC-shaped run %q in its context", f, v)
				}
			}
			// A run cut by the window's edge is hidden too: no four hex digits are left in sight.
			if regexp.MustCompile(`[0-9A-Fa-f]{2}[:-]?[0-9A-Fa-f]{2}`).MatchString(strings.ReplaceAll(f.Context, "<match>", "")) {
				t.Errorf("finding %+v shows part of a MAC-shaped run in its context", f)
			}
		}
		slices.Sort(offsets)
		want := []int{strings.Index(nic, bare), strings.Index(nic, colon), strings.Index(nic, near), strings.Index(nic, own)}
		if !slices.Equal(offsets, want) {
			t.Errorf("MACs reported at %v, want %v: the bare form after its label and the pseudonym-shaped one too (%+v)",
				offsets, want, got)
		}
		isMac := func(f reportFinding) bool { return f.Matcher == "mac" }
		if f := placesIn(report, file, "/MessageArgs/1"); slices.ContainsFunc(f, isMac) {
			t.Errorf("a run of seven pairs is reported as a MAC: %+v", f)
		}
		if f := placesIn(report, file, "/MessageArgs/2"); len(f) > 0 {
			t.Errorf("twelve hex digits glued to letters are reported: %+v", f)
		}
		res, _ := sanitized(t, small(t, nil, jsonAt(sys, args)), testKey)
		g := stringAt(t, decoded(t, bodyFor(t, res, sys)), "/MessageArgs/0")
		m := regexp.MustCompile(`^port \(MAC:([0-9A-F]{12})\) (\S+) next to (\S+) and (\S+)$`).FindStringSubmatch(g)
		if m == nil || !isMacPseudonym(bare, m[1]) || !isMacPseudonym(colon, m[2]) || !isMacPseudonym(near, m[3]) ||
			!isMacPseudonym(own, m[4]) || !strings.EqualFold(hexDigits(m[1]), hexDigits(m[2])) {
			t.Errorf("in a resource the MACs became %q; want each collected and replaced, one MAC one pseudonym, the "+
				"pseudonym-shaped one too", g)
		}
		if f := slices.DeleteFunc(slices.Clone(reportOf(t, res).Findings), func(f reportFinding) bool {
			return f.File != fileOf(t, res, sys) || f.Matcher != "mac"
		}); len(f) > 0 {
			t.Errorf("in a resource the MACs are reported, not collected: %+v", f)
		}
		scanLabels(t)
	})

	t.Run("T-SAN-217", func(t *testing.T) {
		const (
			opt1  = "/redfish/v1/Systems/1/BootOptions/0001"
			opt2  = "/redfish/v1/Systems/1/BootOptions/0002"
			bios  = "/redfish/v1/Systems/1/Bios"
			guid  = "6B3A0C5E-1D2F-4A8B-9C7D-0E1F2A3B4C5D"
			venHw = "/VenHw(9C1E5A37-2B4D-4F68-8A0B-3C5D7E9F1A2B)"
			disk  = "PciRoot(0x0)/Pci(0x17,0x0)/Sata(0x0,0xFFFF,0x0)/HD(1,GPT," + guid + ",0x800,0x100000)" + venHw
			spare = "spare MAC 02:00:00:D1:E2:F9 at 203.0.113.109"
			seen  = "02-00-00-d1-e2-f1 0200.00d1.e2f2 02:00:00:d1:e2:f3 020000D1E2F4 203.000.113.101 at 203.0.113.102"
		)
		in := small(t, nil,
			jsonAt(opt1, classify("@odata.type", "#BootOption.v1_0_0.BootOption", "DisplayName",
				"PXE (MAC 02:00:00:D1:E2:F1) IPv4 203.0.113.101",
				"UefiDevicePath", "PciRoot(0x0)/Pci(0x1C,0x0)/MAC(020000D1E2F3,0x1)/IPv4(203.0.113.103)")),
			jsonAt(opt2, classify("@odata.type", "#BootOption.v1_0_0.BootOption", "DisplayName", "Disk", "UefiDevicePath", disk)),
			jsonAt(bios, `{"@odata.type": "#Bios.v1_0_0.Bios", "Attributes": {"BootOption1":`+
				` "UEFI PXE IPv4 (MAC:020000D1E2F2) 203.0.113.102"}}`),
			jsonAt(sys, `{"@odata.type": "#ComputerSystem.v1_29_0.ComputerSystem", "Oem": {"Rv": {"BootUri":`+
				` "http://203.0.113.104/boot/02-00-00-D1-E2-F4.ipxe", "Seen": "`+seen+`", "Spare": "`+spare+`"}}}`))
		out, r := sanitized(t, in, testKey)
		o1 := decoded(t, bodyFor(t, out, opt1))
		const pseudoIP = `(192\.0\.2|198\.51\.100)\.[0-9]+`
		display := regexp.MustCompile(`^PXE \(MAC 02:00:00:5A:[0-9A-F]{2}:[0-9A-F]{2}\) IPv4 ` + pseudoIP + `$`)
		if g := stringAt(t, o1, "/DisplayName"); !display.MatchString(g) {
			t.Errorf("DisplayName became %q; want its MAC and address replaced, the rest kept", g)
		}
		path := regexp.MustCompile(`^PciRoot\(0x0\)/Pci\(0x1C,0x0\)/MAC\(0200005A[0-9A-F]{4},0x1\)/IPv4\(` + pseudoIP + `\)$`)
		if g := stringAt(t, o1, "/UefiDevicePath"); !path.MatchString(g) {
			t.Errorf("UefiDevicePath became %q; want its MAC and address replaced, the rest kept", g)
		}
		g := stringAt(t, decoded(t, bodyFor(t, out, opt2)), "/UefiDevicePath")
		head, tail, ok := strings.Cut(disk, guid)
		mid, found := strings.CutSuffix(strings.TrimPrefix(g, head), tail)
		if !ok || !strings.HasPrefix(g, head) || !found || mid == guid || !sameHex(guid, mid) ||
			!strings.HasPrefix(mid, "5A5A5A5A") {
			t.Errorf("the disk path became %q; want the partition GUID a pseudonym, VenHw and the rest kept", g)
		}
		boot := stringAt(t, decoded(t, bodyFor(t, out, bios)), "/Attributes/BootOption1")
		if !regexp.MustCompile(`^UEFI PXE IPv4 \(MAC:0200005A[0-9A-F]{4}\) ` + pseudoIP + `$`).MatchString(boot) {
			t.Errorf("BootOption1 became %q", boot)
		}
		rv := decoded(t, bodyFor(t, out, sys))
		uri := stringAt(t, rv, "/Oem/Rv/BootUri")
		if !regexp.MustCompile(`^http://` + pseudoIP + `/boot/02-00-00-5A-[0-9A-F]{2}-[0-9A-F]{2}\.ipxe$`).MatchString(uri) {
			t.Errorf("the URL became %q", uri)
		}
		// A MAC and an address the scan would report are collected wherever they sit.
		spareForm := regexp.MustCompile(`^spare MAC 02:00:00:5A:[0-9A-F]{2}:[0-9A-F]{2} at ` + pseudoIP + `$`)
		if g := stringAt(t, rv, "/Oem/Rv/Spare"); !spareForm.MatchString(g) {
			t.Errorf("a MAC and address in text no rule names became %q; want both collected and replaced", g)
		}
		var originals []string
		for _, d := range []string{"f1", "f2", "f3", "f4"} {
			m := "020000d1e2" + d
			c := colonPairs(m)
			originals = append(originals, m, c, strings.ReplaceAll(c, ":", "-"), m[:4]+"."+m[4:8]+"."+m[8:])
		}
		originals = append(originals, "02:00:00:D1:E2:F9")
		for _, n := range []string{"101", "102", "103", "104", "109"} {
			originals = append(originals, "203.0.113."+n, "203.000.113."+n)
		}
		if left := remaining(t, out, r, originals...); len(left) > 0 {
			t.Errorf("originals remain: %q", left)
		}
		if g := stringAt(t, rv, "/Oem/Rv/Seen"); strings.Count(g, " ") != strings.Count(seen, " ") {
			t.Errorf("the notations became %q", g)
		}
		spareCollected(t, out)
		freeTextForms(t)
		macForms(t)
		paddedForms(t)
		labelForms(t)
		prefixedAddresses(t)
		macReaders(t)
		macNeighbours(t)
		markedShapes(t)
		labelForms2(t)
		runHooks(t, "bounds")
	})

	t.Run("T-SAN-218", func(t *testing.T) {
		const (
			sig    = "UExBTlRFRC1MSUNFTlNFLVNJR05BVFVSRS1FTUJFRERFRC0wMDAx"
			serial = "RVSER21801"
			broken = `{"Signature": "UExBTlRFRC1TSUctQlJPS0VOLTAwMDAwMDAwMDAwMA==", "Serial`
		)
		embedded := `{"LicenseId": "RVLIC0077",  "Signature": "` + sig + `", "SerialNumber": "` + serial +
			`", "Product": "RvEnterprise", "Seats": 4}`
		in := small(t, nil, jsonAt(sys, `{"@odata.type": "#ComputerSystem.v1_29_0.ComputerSystem", "Oem": {"Rv": `+
			classify("LicenseData", embedded, "Broken", broken)+`}}`))
		out, _ := sanitized(t, in, testKey)
		doc := decoded(t, bodyFor(t, out, sys))
		got := stringAt(t, doc, "/Oem/Rv/LicenseData")
		inner := decoded(t, []byte(got))
		ps, pn := stringAt(t, inner, "/Signature"), stringAt(t, inner, "/SerialNumber")
		// A signature's pseudonym may be drawn in the form the scan cannot report, so only its length is pinned.
		if ps == sig || len(ps) != len(sig) || pn == serial || !sameShape(serial, pn) {
			t.Errorf("the embedded signature and serial became %q and %q", ps, pn)
		}
		if back := strings.NewReplacer(ps, sig, pn, serial).Replace(got); back != embedded {
			t.Errorf("the embedded document became %q; want only its two values changed", got)
		}
		if g := stringAt(t, doc, "/Oem/Rv/Broken"); g != broken {
			t.Errorf("a string that is not JSON became %q", g)
		}
		embeddedDepth(t)
		embeddedForms(t)
		embeddedNames(t)
		stringBodies(t)
	})

	t.Run("T-SAN-219", func(t *testing.T) {
		const (
			hex64 = "9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08"
			uuid  = "3c7e2a91-5b4d-4e6f-8a1b-2c3d4e5f6a7b"
			b64   = "n4bQgYhMfWWaL+qgxVrQFaO/TxsrC4Is0V1sFbDwCgg="
			hex40 = "a94a8fe5ccb19ba61c4c0873d391e987982fbbd3"
			path  = "./AbcdEfgh0123456789/IjklMnop0123456789/QrstUvwx01"
			sig   = "MEUCIQDrv0planted0signature0string0AbCdEfGh0123456789xyzXYZ"
		)
		kept := [][2]string{{"Hash", hex64}, {"HashValue", uuid}, {"Digest", b64}, {"Thumbprint", hex40},
			{"MenuPath", path}, {"AdditionalVersions", "build " + uuid + " " + hex64}, {"SignatureString", sig},
			{"Path", path}}
		unruled := [][2]string{{"RvHash", hex64}, {"RvHashValue", uuid}, {"RvDigest", b64}, {"RvThumb", hex40},
			{"RvVersions", "build " + uuid + " " + hex64}, {"RvSig", sig}, {"RvPath", "at " + path}}
		// The keep members in a body of their own, which must give no finding at all; the same shapes as elements
		// of an unruled DMTF-named array, each reported at its index.
		var pairs []string
		for _, p := range kept {
			if p[0] != "Path" {
				pairs = append(pairs, p[0], p[1])
			}
		}
		keptBody := `{"MessageArgs": [` + quoted(path) + `], ` + strings.TrimPrefix(classify(pairs...), "{")
		var values []string
		for _, p := range unruled {
			values = append(values, p[1])
		}
		in := small(t, nil, jsonAt(sys, keptBody), jsonAt(sys+"/2", jsonText(t, map[string][]string{residueArray: values})))
		out, _ := sanitized(t, in, testKey)
		report := reportOf(t, out)
		if f := slices.DeleteFunc(slices.Clone(report.Findings), func(f reportFinding) bool {
			return f.File != fileOf(t, out, sys)
		}); len(f) > 0 {
			t.Errorf("shapes under keep members, or a ./ path, are reported: %+v", f)
		}
		// In a resource the hex and UUID shapes under an unruled member are collected and replaced; the base64
		// shapes, which are never collected, are reported.
		args := decoded(t, bodyFor(t, out, sys+"/2"))
		for i, p := range unruled {
			at := "/MessageArgs/" + strconv.Itoa(i)
			f := placesIn(report, fileOf(t, out, sys+"/2"), at)
			g := stringAt(t, args, at)
			switch p[0] {
			case "RvHash", "RvHashValue", "RvThumb":
				if len(f) > 0 || !markedHex(p[1], g) {
					t.Errorf("%s became %q with findings %+v; want it collected, a marked pseudonym, no finding", p[0], g, f)
				}
			case "RvVersions":
				const uuidForm = `5a5a5a5a-[0-9a-f]{4}-4[0-9a-f]{3}-[0-9a-f]{4}-[0-9a-f]{12}`
				want := regexp.MustCompile(`^build ` + uuidForm + ` 5a5a5a5a[0-9a-f]{56}$`)
				if len(f) > 0 || !want.MatchString(g) {
					t.Errorf("%s became %q with findings %+v; want its UUID and hex run replaced, no finding", p[0], g, f)
				}
			default:
				if len(f) == 0 || g != p[1] {
					t.Errorf("%s, which no rule names, became %q and is not reported: %+v", p[0], g, f)
				}
			}
		}
		// In a verbatim document not on the pinned list all three shapes are reported, the document unchanged. A
		// value holding / is read there as a path, so the base64 shape is the signature's.
		doc := jsonText(t, map[string][]string{residueArray: values})
		vout, _ := sanitized(t, small(t, nil, jsonAt(shapeSchema, doc)), testKey)
		if string(bodyFor(t, vout, shapeSchema)) != doc {
			t.Errorf("the verbatim document changed")
		}
		for i, p := range unruled {
			if strings.Contains(p[1], "/") {
				continue
			}
			if f := placesIn(reportOf(t, vout), fileOf(t, vout, shapeSchema), "/MessageArgs/"+strconv.Itoa(i)); len(f) == 0 {
				t.Errorf("%s in a verbatim document is not reported", p[0])
			}
		}
		keepAnyValue(t)
	})

	t.Run("T-SAN-220", func(t *testing.T) {
		const (
			eth   = "/redfish/v1/Managers/1/EthernetInterfaces/1"
			acct  = "/redfish/v1/AccountService/Accounts/Power"
			uuid  = "3c2b1a0f-4e5d-4c6b-8a79-0f1e2d3c4b5a"
			mac   = "02:00:00:E1:F2:A3"
			ip    = "203.0.113.120"
			plain = sys + "/plain"
		)
		in := small(t, nil,
			jsonAt(sys, `{"@odata.type": "#ComputerSystem.v1_29_0.ComputerSystem", "SerialNumber": "RVSER22001", "UUID": "`+
				uuid+`", "HostName": "rvkepthost22", "Oem": {"RVSER22001": {"a": 1}, "`+uuid+`": {"b": 1}, "rvkepthost22":`+
				` {"c": 1}}}`),
			jsonAt(eth, `{"MACAddress": "`+mac+`", "IPv4Addresses": [{"Address": "`+ip+`"}], "Oem": {"`+mac+`": {"d": 1}, "`+
				ip+`": {"e": 1}}}`),
			jsonAt("/redfish/v1/Chassis/1", `{"Power": {"@odata.id": "/redfish/v1/Chassis/1/Power"}}`),
			jsonAt(acct, `{"@odata.id": "`+acct+`", "Id": "Power", "Name": "Power", "UserName": "Power"}`),
			served{plain, "plain words", [][2]string{{"Content-Type", "text/plain"}}},
			// A scan finding needs a verbatim document: in a resource the MAC would be collected.
			jsonAt(shapeSchema, `{"MessageArgs": ["0E:11:22:33:44:90"]}`))
		out, r := sanitized(t, in, testKey)
		report := reportOf(t, out)
		sysFile, ethFile, acctFile := fileOf(t, out, sys), fileOf(t, out, eth), fileOf(t, out, acct)
		for _, f := range report.Findings {
			if !slices.Contains([]string{"scan", "kept", "notice"}, f.Kind) {
				t.Errorf("finding %+v has no kind of scan, kept or notice", f)
			}
		}
		if f := placesIn(report, fileOf(t, out, shapeSchema), "/MessageArgs/0"); len(f) != 1 || f[0].Kind != "scan" {
			t.Errorf("/MessageArgs/0: %+v; want one scan finding", f)
		}
		keptOfClass := func(file, class string) bool {
			return findingIn(report, file, func(f reportFinding) bool {
				return f.Pointer == "/Oem/<match>" && f.Kind == "kept" && f.Matcher == "kept-"+class
			})
		}
		for _, k := range [][2]string{{sysFile, "serial"}, {sysFile, "uuid"}, {sysFile, "name"}, {ethFile, "mac"},
			{ethFile, "ip"}} {
			if !keptOfClass(k[0], k[1]) {
				t.Errorf("no kept %s finding in %s: %+v", k[1], k[0], report.Findings)
			}
		}
		if f := placesIn(report, fileOf(t, out, plain), ""); len(f) != 1 || f[0].Kind != "notice" || f[0].Matcher != "not-json" {
			t.Errorf("the body that is not JSON: %+v; want one notice, matcher not-json", f)
		}
		lines := summaryLines(r)
		for _, k := range [][2]string{{sysFile, "serial"}, {sysFile, "uuid"}, {ethFile, "mac"}, {ethFile, "ip"}} {
			names := func(l string) bool {
				return strings.Contains(l, k[0]) && strings.Contains(l, "/Oem/<match>") && wordBound(k[1]).MatchString(l)
			}
			if !slices.ContainsFunc(lines, names) {
				t.Errorf("the summary %q names no kept %s in %s at /Oem/<match>", lines, k[1], k[0])
			}
		}
		for _, file := range []string{sysFile, ethFile} {
			other := func(l string) bool { return !strings.Contains(l, file) }
			if n := len(slices.DeleteFunc(slices.Clone(lines), other)); n != 2 {
				t.Errorf("the summary %q has %d lines for %s, want its two kept serial, uuid, mac or ip", lines, n, file)
			}
		}
		if slices.ContainsFunc(lines, func(l string) bool { return strings.Contains(l, acctFile) }) {
			t.Errorf("the summary %q names the kept word", lines)
		}
		printed := strings.ToLower(r.stdout + r.stderr)
		for _, v := range []string{"RVSER22001", uuid, mac, ip, "rvkepthost22", "Power"} {
			if strings.Contains(printed, strings.ToLower(v)) {
				t.Errorf("the run printed the original %q", v)
			}
		}
		reasonKept(t)
	})

	t.Run("T-SAN-221", func(t *testing.T) {
		const (
			model    = "RVM-K7Q-LB-QX123"
			plain    = "RVM-K7Q-LB"
			bios     = "/redfish/v1/UpdateService/FirmwareInventory/BIOS"
			bmc      = "/redfish/v1/UpdateService/FirmwareInventory/BMC"
			image    = "bios-rvx99-QA12345B67-v2.4a.pkg"
			bmcImage = "bmc-rvq77-v1.2.3.pkg"
			chassis  = "RVCHASSIS-CD456"
		)
		inventory := func(name string) string {
			return `{"@odata.type": "#SoftwareInventory.v1_0_0.SoftwareInventory", "Oem": {"Vendor": {"ImageName": "` +
				name + `"}}}`
		}
		in := small(t, nil,
			jsonAt(sys, `{"@odata.type": "#ComputerSystem.v1_29_0.ComputerSystem", "Model": "`+model+`", "PartNumber": "`+
				model+`", "Description": "built QX123 with QA12345B67",`+
				` "Config": {"@odata.id": "/redfish/v1/Systems/1/Configs/QX123"}}`),
			jsonAt("/redfish/v1/Systems/1/Configs/QX123", `{"Id": "QX123"}`),
			jsonAt("/redfish/v1/Systems/2", `{"@odata.type": "#ComputerSystem.v1_29_0.ComputerSystem", "Model": "`+plain+`"}`),
			jsonAt("/redfish/v1/Chassis/1", `{"@odata.type": "#Chassis.v1_0_0.Chassis", "Model": "`+chassis+`"}`),
			jsonAt(bios, inventory(image)), jsonAt(bmc, inventory(bmcImage)))
		out, r := sanitized(t, in, testKey)
		doc := decoded(t, bodyFor(t, out, sys))
		suffix, ok := strings.CutPrefix(stringAt(t, doc, "/Model"), "RVM-K7Q-LB-")
		if !ok || suffix == "QX123" || !regexp.MustCompile(`^[A-Z]{2}[0-9]{3}$`).MatchString(suffix) {
			t.Errorf("the model became %q; want its configuration suffix a pseudonym of two letters and three digits",
				stringAt(t, doc, "/Model"))
		}
		file := stringAt(t, decoded(t, bodyFor(t, out, bios)), "/Oem/Vendor/ImageName")
		token, ok := strings.CutSuffix(strings.TrimPrefix(file, "bios-rvx99-"), "-v2.4a.pkg")
		if !ok || token == "QA12345B67" || !regexp.MustCompile(`^[A-Z]{2}[0-9]{5}[A-Z][0-9]{2}$`).MatchString(token) {
			t.Errorf("the BIOS image name became %q; want its build token a pseudonym of its shape", file)
		}
		// Each is a name original, so free text holding it takes the same pseudonym.
		if g := stringAt(t, doc, "/Description"); g != "built "+suffix+" with "+token {
			t.Errorf("free text became %q, want the suffix and token as in their own places", g)
		}
		for url, want := range map[string]string{"/redfish/v1/Systems/2": plain, "/redfish/v1/Chassis/1": chassis} {
			if g := stringAt(t, decoded(t, bodyFor(t, out, url)), "/Model"); g != want {
				t.Errorf("%s: a model with no system configuration suffix became %q", url, g)
			}
		}
		if g := stringAt(t, decoded(t, bodyFor(t, out, bmc)), "/Oem/Vendor/ImageName"); g != bmcImage {
			t.Errorf("a BMC image name with no build token became %q", g)
		}
		// The suffix takes its one pseudonym everywhere: the part number, a path segment, an Id.
		d := openCapture(t, out)
		if g := stringAt(t, doc, "/PartNumber"); g != stringAt(t, doc, "/Model") {
			t.Errorf("the part number holding the suffix became %q", g)
		}
		u := d.Requests[1].URL
		if u != "/redfish/v1/Systems/1/Configs/"+suffix || stringAt(t, bodyAt(t, d, 1), "/Id") != suffix ||
			stringAt(t, doc, "/Config/@odata.id") != u {
			t.Errorf("the suffix's URL became %q; want its one pseudonym in the URL, the link and the Id", u)
		}
		if left := remaining(t, out, r, "QX123", "QA12345B67"); len(left) > 0 {
			t.Errorf("%q remain in the output, its report or what the run printed", left)
		}
		buildNames(t)
	})

	t.Run("T-SAN-222", func(t *testing.T) {
		const (
			tag    = "RV7TAG1"
			board  = "CNRVX0012345678"
			sku    = "RVSKU-X9Q4K"
			second = "/redfish/v1/Systems/2"
			each   = "/redfish/v1/Systems/3"
		)
		n, err := strconv.ParseInt(tag, 36, 64)
		if err != nil {
			t.Fatal(err)
		}
		code := strconv.FormatInt(n, 10)
		vendorSys := `{"@odata.type": "#ComputerSystem.v1_29_0.ComputerSystem", "SKU": "` + tag + `", "SerialNumber": "` + board +
			`", "Oem": {"Contoso": {"ContosoSystem": {"ChassisServiceTag": "` + tag + `", "NodeID": "` + tag +
			`", "ExpressServiceCode": "` + code + `"}}}}`
		in := small(t, nil, jsonAt(sys, vendorSys),
			jsonAt(second, `{"@odata.type": "#ComputerSystem.v1_29_0.ComputerSystem", "SKU": "`+
				sku+`", "Model": "RVSYS-X9Q4K", "PartNumber": "RVPN-X9Q4K-01"}`),
			// Each member alone, its value held nowhere else, so its own rule must class it.
			jsonAt("/redfish/v1/Registries/RvVendor.json", `{"@odata.type": "#MessageRegistry.v1_4_0.MessageRegistry",`+
				` "SupportedSystems": [{"SystemId": "`+tag+`"}]}`),
			jsonAt("/redfish/v1/Chassis/"+tag, classify("Id", tag)),
			jsonAt(each, `{"SKU": "RV7TAG2", "Oem": {"Contoso": {"ContosoSystem": {"NodeID": "RV7TAG3",`+
				` "ChassisServiceTag": "RV7TAG4"}}}}`))
		out, r := sanitized(t, in, testKey)
		body := bodyFor(t, out, sys)
		if left := remaining(t, out, r, tag, code, "RV7TAG2", "RV7TAG3", "RV7TAG4", sku); len(left) > 0 {
			t.Errorf("forms of the tags remain in the output, its report or what the run printed: %q", left)
		}
		other2, _ := sanitized(t, in, otherKey)
		g, h := stringAt(t, decoded(t, body), "/SKU"), stringAt(t, decoded(t, bodyFor(t, other2, sys)), "/SKU")
		if !keyed(tag, g, h) {
			t.Errorf("the SKU became %q, and %q under another key; want pseudonyms the key draws", g, h)
		}
		for _, s := range texts(body) {
			if l := strings.ToLower(s); strings.Contains(l, strings.ToLower(tag)) || strings.Contains(l, code) {
				t.Errorf("the vendor system body keeps a form of the service tag: %q", s)
			}
		}
		doc := decoded(t, body)
		first := stringAt(t, doc, "/SKU")
		for _, p := range []string{"/SKU", "/Oem/Contoso/ContosoSystem/ChassisServiceTag", "/Oem/Contoso/ContosoSystem/NodeID"} {
			if g := stringAt(t, doc, p); g == tag || !sameShape(tag, g) || g != first {
				t.Errorf("%s became %q; want the tag's one serial pseudonym", p, g)
			}
		}
		if g := stringAt(t, doc, "/Oem/Contoso/ContosoSystem/ExpressServiceCode"); g == code || !sameShape(code, g) {
			t.Errorf("the express service code became %q", g)
		}
		alone := decoded(t, bodyFor(t, out, each))
		for p, v := range map[string]string{"/SKU": "RV7TAG2", "/Oem/Contoso/ContosoSystem/NodeID": "RV7TAG3",
			"/Oem/Contoso/ContosoSystem/ChassisServiceTag": "RV7TAG4"} {
			if g := stringAt(t, alone, p); g == v || !sameShape(v, g) {
				t.Errorf("%s alone became %q, want a serial pseudonym", p, g)
			}
		}
		other := decoded(t, bodyFor(t, out, second))
		if g := stringAt(t, other, "/SKU"); g == sku || !sameShape(sku, g) {
			t.Errorf("a product SKU became %q, want a serial pseudonym", g)
		}
		for p, want := range map[string]string{"/Model": "RVSYS-X9Q4K", "/PartNumber": "RVPN-X9Q4K-01"} {
			if g := stringAt(t, other, p); g != want {
				t.Errorf("%s became %q; the product stays", p, g)
			}
		}
	})

	t.Run("T-SAN-223", func(t *testing.T) {
		const (
			serial = "RVSER22301"
			attrs  = "/registries/BiosAttributeRegistry.1.0.0.json"
			msgs   = "/redfish/v1/Managers/1/Oem/RvMessages"
			bios   = "/redfish/v1/Systems/1/Bios"
		)
		attrBody := `{"@odata.type": "#AttributeRegistry.v1_3_0.AttributeRegistry", "Id": "BiosAttributeRegistry.1.0.0",` +
			` "SupportedSystems": [{"SystemId": "` + serial + `"}], "RegistryEntries": {"Attributes": [{"AttributeName":` +
			` "HostName", "HostName": "rvregword", "DisplayName": "Boot via 02:00:00:F1:E2:D3", "DefaultValue": "Enabled"}]}}`
		msgBody := `{"@odata.type": "#MessageRegistry.v1_4_0.MessageRegistry", "Messages": {"RvUp": {"Message":` +
			` "Unit ` + serial + ` up", "HostName": "rvmsgword"}}}`
		in := small(t, nil, jsonAt(sys, classify("SerialNumber", serial)), jsonAt(attrs, attrBody), jsonAt(msgs, msgBody),
			jsonAt(bios, `{"@odata.type": "#Bios.v1_0_0.Bios", "HostName": "rvbioshost"}`))
		out, _ := sanitized(t, in, testKey)
		pseudo := stringAt(t, decoded(t, bodyFor(t, out, sys)), "/SerialNumber")
		if pseudo == serial {
			t.Fatal("the serial was not replaced in its own property")
		}
		if got, want := string(bodyFor(t, out, attrs)), strings.ReplaceAll(attrBody, serial, pseudo); got != want {
			t.Errorf("%s became %q, want %q: verbatim by its type, its originals alone replaced", attrs, got, want)
		}
		msgDoc := decoded(t, bodyFor(t, out, msgs))
		if g := stringAt(t, msgDoc, "/Messages/RvUp/HostName"); !hostForm.MatchString(g) ||
			stringAt(t, msgDoc, "/Messages/RvUp/Message") != "Unit "+pseudo+" up" {
			t.Errorf("%s became %s; outside the registries its rules apply", msgs, bodyFor(t, out, msgs))
		}
		if g := stringAt(t, decoded(t, bodyFor(t, out, bios)), "/HostName"); !hostForm.MatchString(g) {
			t.Errorf("a body of another type outside the registries became %q; its rules apply", g)
		}
		registriesByType(t)
		misplacedRegistry(t)
	})

	t.Run("T-SAN-224", func(t *testing.T) {
		const (
			serial = "RVSER22401"
			uuid   = "4d3c2b1a-0f9e-4d8c-8b7a-695847362514"
			ip     = "203.0.113.141"
			from   = "/redfish/v1/Chassis/" + serial
		)
		net := "/redfish/v1/Systems/" + uuid + "/Net/" + ip
		body := `{"@odata.id": "` + from + `", "SerialNumber": "` + serial + `", "UUID": "` + uuid + `", "Address": "` + ip +
			`", "HostName": "Thermal", "` + serial + `": {"@odata.id": "` + from + `/Sub"}, "Net": {"@odata.id": "` + net +
			`"}, "Thermal": {"@odata.id": "` + from + `/Thermal"}}`
		req := capdir.Request{Seq: 1, Phase: "crawl", Method: "GET", URL: from, Status: 200, Reason: "OK",
			ReqHeaders: [][2]string{}, RespHeaders: [][2]string{{"Content-Type", "application/json"}}}
		in := captureOf(t, nil, req, body, func(w *capdir.Writer) {
			sub, thermal := from+"/Sub", from+"/Thermal"
			for _, l := range []capdir.Link{
				{From: from, Pointer: "/" + serial + "/@odata.id", Raw: sub, Key: sub, Action: "unfetched"},
				{From: from, Pointer: "/Net/@odata.id", Raw: net, Key: net, Action: "unfetched"},
				{From: from, Pointer: "/Thermal/@odata.id", Raw: thermal, Key: thermal, Action: "unfetched"},
			} {
				if err := w.AddLink(l); err != nil {
					t.Fatal(err)
				}
			}
		})
		out, r := sanitized(t, in, testKey)
		d := openCapture(t, out)
		if !findingIn(reportOf(t, out), d.Requests[0].Body.File, func(f reportFinding) bool {
			return f.Pointer == "/<match>" && f.Kind == "kept" && f.Matcher == "kept-serial"
		}) || r.code != 1 {
			t.Errorf("exited %d, findings %+v; want 1 and the serial member name kept at /<match>", r.code,
				reportOf(t, out).Findings)
		}
		lower := strings.ToLower
		urls := []string{d.Requests[0].URL}
		for _, l := range d.Links {
			urls = append(urls, l.From, l.Raw, l.Key)
		}
		for _, u := range urls {
			for _, v := range []string{serial, uuid, ip} {
				if strings.Contains(lower(u), lower(v)) {
					t.Errorf("the URL %q keeps the %s in a path segment", u, v)
				}
			}
		}
		// A name that is a word keeps its path segment, as a member name of the schema.
		if len(d.Links) != 3 || !strings.HasSuffix(d.Links[2].Raw, "/Thermal") || !strings.HasSuffix(d.Links[2].Key, "/Thermal") {
			t.Errorf("links %+v; want the word's segment kept", d.Links)
		}
		doc := bodyAt(t, d, 0)
		if g := stringAt(t, doc, "/Net/@odata.id"); g != d.Links[1].Raw {
			t.Errorf("the body's link %q and links.jsonl's %q disagree", g, d.Links[1].Raw)
		}
		everySegment(t)
	})

	t.Run("T-SAN-245", func(t *testing.T) {
		moreProbes245(t)
		biosRegistryPaths(t)
		in := small(t, nil, append([]served{jsonAt(sys, `{"@odata.id": "/redfish/v1/Systems/1"}`)},
			staticRegistries("see the manual")...)...)
		_, report, r, v := checked(t, in)
		if len(report.Findings) > 0 || r.code != 0 || v.code != 0 {
			t.Errorf("example shapes in static registry text: sanitize %d with %+v, verify %d; want none reported", r.code,
				report.Findings, v.code)
		}
		// A non-static member, or a static one whose value the output also holds outside the registries, is reported.
		nin := small(t, nil, append([]served{jsonAt(sys, `{"@odata.id": "/redfish/v1/Systems/1", "Model": "RvBox 172.31.40.1"}`)},
			staticRegistries("peer 172.31.45.8")...)...)
		nout, nreport, nr, nv := checked(t, nin)
		file := fileOf(t, nout, rvMessages)
		got := scanned(nreport, file, "ipv4")
		if len(got) != 2 || nr.code != 1 || nv.code != 1 {
			t.Errorf("sanitize %d with %+v, verify %d; want the note and the address held outside reported", nr.code, got,
				nv.code)
		}
		var pointers []string
		for _, f := range got {
			pointers = append(pointers, f.Pointer)
		}
		slices.Sort(pointers)
		if !slices.Equal(pointers, []string{"/Messages/<match>/Message", "/Messages/<match>/Oem/<match>"}) &&
			!slices.Equal(pointers, []string{"/Messages/<match>/Message", "/Messages/<match>/Oem/Note"}) {
			t.Errorf("reported at %q", pointers)
		}
	})

	t.Run("T-SAN-247", func(t *testing.T) {
		moreProbes247(t)
		namespaces := shippedPinned(t, "email-namespaces.txt", emailNamespacesSHA256)
		hosts := shippedPinned(t, "public-hosts.txt", publicHostsSHA256)
		for _, d := range []string{"dell.com", "redhat.com"} {
			if !slices.Contains(namespaces, d) {
				t.Errorf("the shipped e-mail namespaces lack %s", d)
			}
		}
		for _, h := range []string{"dell.com", "downloads.dell.com", "ftp.dell.com", "support.dell.com", "www.dell.com"} {
			if !slices.Contains(hosts, h) {
				t.Errorf("the shipped public hosts lack %s", h)
			}
		}
		// An address in a public namespace gives no part of its own: its local part, the vendor's host and domain stay.
		const text = "Ask the support team, or see https://downloads.dell.com/rvpath and www.dell.com/support."
		in := small(t, nil, jsonAt(manager+"/AccountService", classify("EmailAddress", "rvdesk@rvcorp.example")),
			jsonAt(manager, `{"@odata.id": "/redfish/v1/Managers/1", "Description": `+quoted(text)+`}`),
			jsonAt(sys, classify("EmailAddress", "support@dell.com")))
		out, _, lines := withMap(t, in)
		if g := stringAt(t, decoded(t, bodyFor(t, out, manager)), "/Description"); g != text {
			t.Errorf("the text became %q; want a namespace address's parts, a vendor host and domain left as written", g)
		}
		account := decoded(t, bodyFor(t, out, manager+"/AccountService"))
		if g := stringAt(t, account, "/EmailAddress"); strings.Contains(g, "rvdesk") {
			t.Errorf("the address became %q; want it replaced whole", g)
		}
		if holdsOriginal(lines, "downloads.dell.com") {
			t.Error("a vendor download host was collected")
		}
		// The domain of an address off the lists is still a part the sweep takes, and so is a host's first label.
		const other = "Mail rvcorp.example or the rvnode7 box."
		nin := small(t, nil, jsonAt(manager+"/AccountService", classify("EmailAddress", "rvdesk@rvcorp.example")),
			jsonAt(sys, classify("HostName", "rvnode7.rvcorp.example")),
			jsonAt(manager, `{"@odata.id": "/redfish/v1/Managers/1", "Description": `+quoted(other)+`}`))
		nout, nr := sanitized(t, nin, testKey)
		if left := remaining(t, nout, nr, "rvcorp.example", "rvnode7"); len(left) > 0 {
			t.Errorf("%q remain", left)
		}
	})

	t.Run("T-SAN-248", func(t *testing.T) {
		moreProbes248(t)
		projectOrganization(t)
		in := small(t, nil, jsonAt(sys, classify("SerialNumber", "A7", "AssetTag", "N/A")),
			jsonAt(manager, classify("SerialNumber", "A7B9C")))
		out, r := sanitized(t, in, testKey)
		report := reportOf(t, out)
		if g := stringAt(t, decoded(t, bodyFor(t, out, sys)), "/SerialNumber"); g != "A7" || r.code != 0 {
			t.Errorf("a short original became %q (exit %d); want it kept", g, r.code)
		}
		if !listed(report, fileOf(t, out, sys), "/SerialNumber") {
			t.Errorf("review %+v; want the short original listed", report.Review)
		}
		if listed(report, fileOf(t, out, sys), "/AssetTag") || listed(report, fileOf(t, out, manager), "/SerialNumber") {
			t.Errorf("review %+v; want neither a placeholder nor a replaced original listed", report.Review)
		}
		if g := stringAt(t, decoded(t, bodyFor(t, out, manager)), "/SerialNumber"); g == "A7B9C" {
			t.Error("a four-character original was kept")
		}
	})

	t.Run("T-SAN-249", func(t *testing.T) {
		moreProbes249(t)
		store := sys + "/SecureBoot/SecureBootDatabases/db/Certificates/1"
		oem := sys + "/SecureBoot/Oem/RvVendor/Certificates/DB/1"
		pem := fixedCert(t, pkix.Name{CommonName: "Rv Signing CA", Province: []string{"Rvstateland"}})
		oemPEM := fixedCert(t, pkix.Name{CommonName: "Rv OEM CA", Province: []string{"Rvoemland"}})
		cert := func(p, state string) string {
			return `{"@odata.type": "#Certificate.v1_5_0.Certificate", "CertificateString": ` + quoted(p) +
				`, "Subject": {"CommonName": "Rv Signing CA", "State": ` + quoted(state) + `}, "Issuer": {"State": ` +
				quoted(state) + `}}`
		}
		const text = "Signed in Rvstateland and Rvoemland."
		in := small(t, nil, jsonAt(sys, `{"@odata.id": "/redfish/v1/Systems/1", "Oem": {"RvVendor": {}}}`),
			jsonAt(store, cert(pem, "Rvstateland")),
			jsonAt(oem, `{"@odata.type": "#VendorCertificates.v1_0_0.VendorCertificates", "CertificateString": `+
				quoted(oemPEM)+`}`),
			jsonAt(manager, `{"@odata.id": "/redfish/v1/Managers/1", "Description": `+quoted(text)+`}`))
		out, _, lines := withMap(t, in)
		sameBodies(t, in, out, store, oem, manager)
		for _, w := range []string{"Rvstateland", "Rvoemland"} {
			if holdsOriginal(lines, w) {
				t.Errorf("%s from a key store was collected", w)
			}
		}
		// The same fields outside a key store, and an OEM path that holds no certificates, are collected.
		outsidePEM := fixedCert(t, pkix.Name{CommonName: "Rv Keys CA", Province: []string{"Rvkeysland"}})
		nin := small(t, nil, jsonAt(manager+"/NetworkProtocol/HTTPS/Certificates/1", cert(pem, "Rvoutsider")),
			jsonAt(sys+"/SecureBoot/Oem/RvVendor/Keys/1", `{"CertificateString": `+quoted(outsidePEM)+`}`))
		_, _, nlines := withMap(t, nin)
		for _, w := range []string{"Rvoutsider", "Rvkeysland"} {
			if !holdsOriginal(nlines, w) {
				t.Errorf("%s outside a key store was not collected", w)
			}
		}
	})

	t.Run("T-SAN-250", func(t *testing.T) {
		moreProbes250(t)
		msg := logBody("rvunit@ttyS4.service: Deactivated successfully.", "probe of /ahb/apb/rvbus@1e7a3000.ahbc failed",
			"contact dm-devel@redhat.com", "Listening on rvsock@rv1.socket.", "gpio node rvmux@1e78a000.gpio")
		in := small(t, nil, jsonAt(logEntry, msg))
		out, report, r, v := checked(t, in, "--keep-logs")
		if got := scanned(report, fileOf(t, out, logEntry), "email"); len(got) > 0 || r.code != 0 || v.code != 0 {
			t.Errorf("unit, node and kernel list names: sanitize %d with %+v, verify %d; want none", r.code, got, v.code)
		}
		nmsg := logBody("rvuser@rvcorp.example wrote", "rvunit@ttyS4.rvcorp.example", "rv@1e100.example")
		nin := small(t, nil, jsonAt(logEntry, nmsg))
		nout, nreport, _, nv := checked(t, nin, "--keep-logs")
		if got := scanned(nreport, fileOf(t, nout, logEntry), "email"); len(got) != 3 || nv.code != 1 {
			t.Errorf("addresses: %+v, verify %d; want three email findings", got, nv.code)
		}
	})

	t.Run("T-SAN-251", func(t *testing.T) {
		moreProbes251(t)
		const vendorOS = "RvStackOS"
		mgr := `{"@odata.id": "/redfish/v1/Managers/1", "Model": "` + vendorOS + `", "Oem": {"` + vendorOS +
			`": {"@odata.type": "#` + vendorOS +
			`Manager.v1_0_0.` + vendorOS + `Manager", "Fan": {"@odata.id": "/redfish/v1/Managers/1/Oem/` + vendorOS + `/Fan"}}}}`
		certAt := manager + "/NetworkProtocol/HTTPS/Certificates/1"
		cert := func(org string) string {
			return `{"@odata.type": "#Certificate.v1_5_0.Certificate", "Subject": {"Organization": ` + quoted(org) +
				`, "CommonName": "rvcn24701"}}`
		}
		proc := sys + "/Processors/1"
		procBody := `{"@odata.id": "/redfish/v1/Systems/1/Processors/1", "SystemInterface": {"PCIe": {"LanesInUse": 1}},` +
			` "Description": "PCIe link"}`
		in := small(t, nil, jsonAt(manager, mgr), jsonAt(logEntry, rvCPER("PCIe")), jsonAt(proc, procBody))
		out, report, r, v := checked(t, in, "--keep-logs")
		if kept := ofKind(report, "kept"); len(kept) > 0 || r.code != 0 || v.code != 0 {
			t.Errorf("a vocabulary serial: sanitize %d with %+v, verify %d; want no kept finding", r.code, kept, v.code)
		}
		sameBodies(t, in, out, manager, proc)
		// An organization no member name or model holds, and a signature no word, are swept wherever they stand.
		nmgr := `{"@odata.id": "/redfish/v1/Managers/1", "Description": "built by RvOrgPlanted7, sig RVSIG24702"}`
		nin := small(t, nil, jsonAt(manager, nmgr), jsonAt(certAt, cert("RvOrgPlanted7")), jsonAt(logEntry, rvCPER("RVSIG24702")))
		nout, nr := sanitized(t, nin, testKey, "--keep-logs")
		if left := remaining(t, nout, nr, "RvOrgPlanted7", "RVSIG24702"); len(left) > 0 {
			t.Errorf("%q remain", left)
		}
	})

	t.Run("T-SAN-252", func(t *testing.T) {
		schema := `{"$schema": "http://redfish.dmtf.org/schemas/v1/redfish-schema-v1.json", "definitions": {"RvThing":` +
			` {"description": "Supported in firmware version 4.40.00.00 or later.", "Notes": "Requires firmware version` +
			` 4.20.20.20 or later, and 6.10.00.00 too."}}}`
		in := small(t, nil, jsonAt(sys, `{"@odata.id": "/redfish/v1/Systems/1"}`), jsonAt(shapeSchema, schema))
		_, report, r, v := checked(t, in)
		if len(report.Findings) > 0 || r.code != 0 || v.code != 0 {
			t.Errorf("versions in a schema: sanitize %d with %+v, verify %d; want none", r.code, report.Findings, v.code)
		}
		// "version" in another sentence makes no version; a padded quad in a live body is still an address.
		nschema := `{"definitions": {"RvThing": {"Notes": "Peer 10.20.30.40 here. Version 2 adds more."}}}`
		live := `{"@odata.id": "/redfish/v1/Systems/1", "Oem": {"Rv": {"Peer": "010.020.030.041"}}}`
		nin := small(t, nil, jsonAt(sys, live), jsonAt(shapeSchema, `{"$schema": "x", `+nschema[1:]))
		nout, nreport, nr, _ := checked(t, nin)
		if got := scanned(nreport, fileOf(t, nout, shapeSchema), "ipv4"); len(got) != 1 || nr.code != 1 {
			t.Errorf("an address after another sentence's version: %+v; want it reported", got)
		}
		if g := stringAt(t, decoded(t, bodyFor(t, nout, sys)), "/Oem/Rv/Peer"); g == "010.020.030.041" {
			t.Error("a padded address in a live body was kept")
		}
	})

	t.Run("T-SAN-253", func(t *testing.T) {
		moreProbes253(t)
		const path = "'/redfish/v1/Systems/RvRELAY_Baseboard_0/Processors/ACC_1/Ports/Link0/Metrics/Oem/RvVendor/Histograms'"
		in := small(t, nil, jsonAt(logEntry, logBody("Port "+path+" failed")))
		out, report, r, _ := checked(t, in, "--keep-logs")
		if got := scanned(report, fileOf(t, out, logEntry), "base64"); len(got) > 0 || r.code != 0 {
			t.Errorf("a Redfish path cut at an underscore: %+v; want no base64 finding", got)
		}
		nin := small(t, nil, jsonAt(logEntry, logBody("blob Zm9vYmFyQmF6UXV4MTIzNDU2Nzg5MGFiY2RlZmdoaWprbG1ub3BxcnN0 "+path)))
		nout, nreport, _, _ := checked(t, nin, "--keep-logs")
		if got := scanned(nreport, fileOf(t, nout, logEntry), "base64"); len(got) != 1 {
			t.Errorf("a base64 token: %+v; want one finding", got)
		}
	})

	t.Run("T-SAN-254", func(t *testing.T) {
		in := small(t, nil, jsonAt(logEntry, logBody("clocksource: max_idle_ns: 440795210634 ns")))
		out, report, r, _ := checked(t, in, "--keep-logs")
		if got := scanned(report, fileOf(t, out, logEntry), "mac"); len(got) > 0 || r.code != 0 {
			t.Errorf("twelve decimal digits after a label: %+v; want no mac finding", got)
		}
		nin := small(t, nil, jsonAt(logEntry, logBody("eth0 mac: 0a1b2c3d4e5f")))
		nout, nreport, _, _ := checked(t, nin, "--keep-logs")
		if got := scanned(nreport, fileOf(t, nout, logEntry), "mac"); len(got) != 1 {
			t.Errorf("a bare MAC with a hex letter after a label: %+v; want one finding", got)
		}
	})

	t.Run("T-SAN-255", func(t *testing.T) {
		const guid = "3F2A9C1D_8B7E_4D2A_9C1B_0A1B2C3D4E5F"
		url := inventory + "/Rv_FW_" + guid
		in := small(t, nil, jsonAt(url, inventoryBody(url, guid)))
		out, r, lines := withMap(t, in)
		report := reportOf(t, out)
		if got := scanned(report, fileOf(t, out, strings.Replace(url, guid, mappedGUID(lines, guid), 1)), "mac"); len(got) > 0 ||
			r.code != 0 {
			t.Errorf("an underscore GUID: exit %d with %+v; want no mac finding", r.code, report.Findings)
		}
		if _, ok := mapEntry(lines, "uuid", guid); !ok {
			t.Errorf("the underscore GUID is not a uuid original: %+v", lines)
		}
		if left := remaining(t, out, r, "0A1B2C3D4E5F"); len(left) > 0 {
			t.Errorf("%q remain", left)
		}
		const short = "3F2A9C1D_8B7E_4D2A_9C1B_0A1B2C3D4E"
		nurl := inventory + "/Rv_FW_" + short
		_, _, nlines := withMap(t, small(t, nil, jsonAt(nurl, inventoryBody(nurl, short))))
		if _, ok := mapEntry(nlines, "uuid", short); ok {
			t.Error("groups of the wrong widths were read as a GUID")
		}
	})

	t.Run("T-SAN-256", func(t *testing.T) {
		in := handmade(t, []reply{okJSON(sys, `{"@odata.id": "/redfish/v1/Systems/1"}`), {sys + "/Nope", 404, nil, "Not Found"}})
		_, report, r, v := checked(t, in)
		if len(report.Findings) > 0 || report.Counts.ErrorPages != 1 || r.code != 0 || v.code != 0 {
			t.Errorf("a small 404 with no Content-Type: sanitize %d with %+v, %d pages, verify %d; want a counted page",
				r.code, report.Findings, report.Counts.ErrorPages, v.code)
		}
		nin := handmade(t, []reply{okJSON(sys, `{"@odata.id": "/redfish/v1/Systems/1"}`), {sys + "/Plain", 200, nil, "plain"},
			{sys + "/Big", 404, nil, strings.Repeat("x", 4097)}})
		nout, nreport, _, _ := checked(t, nin)
		for _, u := range []string{sys + "/Plain", sys + "/Big"} {
			if !noticed(nreport, fileOf(t, nout, u), "not-json") {
				t.Errorf("%s: %+v; want a not-json notice", u, nreport.Findings)
			}
		}
	})
}

// checked is a capture sanitized and its output verified: the output, its report, and both runs.
func checked(t *testing.T, in string, extra ...string) (string, wantReport, ran, ran) {
	t.Helper()
	out, r := sanitized(t, in, testKey, extra...)
	return out, reportOf(t, out), r, runVerify(t, "--in", out)
}

// scanned are a report's scan findings of matcher in file.
func scanned(r wantReport, file, matcher string) []reportFinding {
	var out []reportFinding
	for _, f := range r.Findings {
		if f.File == file && f.Matcher == matcher && f.Kind == "scan" {
			out = append(out, f)
		}
	}
	return out
}

// ofKind are a report's findings of a kind.
func ofKind(r wantReport, kind string) []reportFinding {
	return slices.DeleteFunc(slices.Clone(r.Findings), func(f reportFinding) bool { return f.Kind != kind })
}

func listed(r wantReport, file, pointer string) bool {
	return slices.Contains(r.Review, reviewLine{File: file, Pointer: pointer})
}

const (
	rvMessages = "/redfish/v1/Registries/RvMsgs.1.0.0.json"
	rvAttrs    = "/redfish/v1/Registries/RvAttrs/RvAttrs.v1_0_0.json"
)

// staticRegistries are a message registry, an attribute registry and a schema whose static text holds example
// shapes; note is a non-static member's text in the message registry.
func staticRegistries(note string) []served {
	messages := `{"@odata.type": "#MessageRegistry.v1_6_0.MessageRegistry", "Id": "RvMsgs.1.0.0", "RegistryPrefix": "RvMsgs",` +
		` "RegistryVersion": "1.0.0", "Messages": {"Rv1": {"Message": "Enter an address from 172.31.40.1 to 172.31.40.254.",` +
		` "Resolution": "Use 172.31.41.9 or a host name.", "Description": "Write it as jane.roe@mail.example.",` +
		` "Oem": {"Note": ` + quoted(note) + `}}}}`
	attrs := `{"@odata.type": "#AttributeRegistry.v1_3_0.AttributeRegistry", "Id": "RvAttrs.1.0.0", "RegistryVersion": "1.0.0",` +
		` "RegistryEntries": {"Attributes": [{"AttributeName": "RvNet", "HelpText": "Reserved: fd5e:21a0:7c3b:1::/64,` +
		` such as 3ABBCCDDEEFF.", "DefaultValue": "172.31.42.7"}]}}`
	schema := `{"$schema": "http://redfish.dmtf.org/schemas/v1/redfish-schema-v1.json", "definitions": {"RvThing":` +
		` {"description": "For example, 172.31.43.5.", "longDescription": "Such as 172.31.43.6.",` +
		` "enumDescriptions": {"A": "Like 172.31.44.6."}}}}`
	return []served{jsonAt(rvMessages, messages), jsonAt(rvAttrs, attrs), jsonAt(shapeSchema, schema)}
}

// rvCPER is a CPER log entry whose one part carries the signature sig.
func rvCPER(sig string) string {
	return `{"@odata.type": "#LogEntry.v1_22_0.LogEntry", "Message": "cper", "CPER": {"Sections": [{"Signature": ` +
		quoted(sig) + `}]}}`
}

// mappedGUID is the pseudonym the map gives an original, or the original.
func mappedGUID(lines []mapLine, v string) string {
	if l, ok := mapEntry(lines, "uuid", v); ok {
		return l.Pseudonym
	}
	return v
}

// silent are the needles an output holds while neither sanitize nor verify reports anything: each is a leak.
func silent(t *testing.T, out string, r, v ran, needles ...string) []string {
	t.Helper()
	if r.code != 0 && v.code != 0 {
		return nil
	}
	return remaining(t, out, r, needles...)
}

// moreProbes245 are the probes beyond the table of its case.
func moreProbes245(t *testing.T) {
	const prose = "Owner ops.lead@corp.example at 10.55.6.7 runs this."
	oemReg := "/redfish/v1/Managers/1/Oem/RvMessages"
	file := `{"@odata.type": "#MessageRegistryFile.v1_1_0.MessageRegistryFile", "Id": "RvMessages",` +
		` "Location": [{"Uri": "` + oemReg + `"}]}`
	reg := `{"@odata.type": "#MessageRegistry.v1_6_0.MessageRegistry", "Id": "RvMessages.1.0.0",` +
		` "RegistryVersion": "1.0.0", "Messages": {"Rv1": {"Description": ` + quoted(prose) + `,` +
		` "Note": "agent version 2, peer 10.66.1.8", "Peer": "010.066.001.009"}}}`
	root := `{"$schema": "http://redfish.dmtf.org/schemas/v1/redfish-schema-v1.json", "description": ` + quoted(prose) + `}`
	for name, rs := range map[string][]served{
		"a registry typed body linked outside the registries": {jsonAt("/redfish/v1/Registries/RvMessages", file),
			jsonAt(oemReg, reg)},
		"a schema root outside the schemas": {jsonAt("/redfish/v1/Managers/1/Oem/RvThing", root)},
	} {
		out, _, r, v := checked(t, small(t, nil, rs...))
		if left := silent(t, out, r, v, "ops.lead@corp.example", "10.55.6.7", "10.66.1.8", "010.066.001.009"); len(left) > 0 {
			t.Errorf("%s: %q left with sanitize %d, verify %d", name, left, r.code, v.code)
		}
	}
	// A genuine registry: an address the live tree holds, written in another form, is still reported.
	msgs := `{"@odata.type": "#MessageRegistry.v1_6_0.MessageRegistry", "Id": "RvMsgs.1.0.0", "RegistryVersion": "1.0.0",` +
		` "Messages": {"Rv1": {"Message": "Use FD00:0001:0002:0003::5 or ::ffff:a14:1e28."}}}`
	nic := `{"@odata.type": "#EthernetInterface.v1_10_0.EthernetInterface",` +
		` "IPv6Addresses": [{"Address": "fd00:1:2:3::5"}],` +
		` "IPv4Addresses": [{"Address": "10.20.30.40"}]}`
	// Sanitize reads the live set from its input, so it reports what verify, which sees only pseudonyms, cannot.
	out, report, r, _ := checked(t, small(t, nil, jsonAt(manager+"/EthernetInterfaces/1", nic), jsonAt(rvMessages, msgs)))
	if got := scanned(report, fileOf(t, out, rvMessages), "ipv6"); len(got) != 2 || r.code != 1 {
		t.Errorf("sanitize %d with %+v; want both forms in the registry reported", r.code, report.Findings)
	}

}

// moreProbes247 are the probes beyond the table of its case.
func moreProbes247(t *testing.T) {
	in := small(t, nil, jsonAt(manager+"/AccountService", classify("EmailAddress", "jane.roe@corp.example")),
		jsonAt(manager, `{"@odata.id": "/redfish/v1/Managers/1", "Description": "write to jane.roe at corp.example"}`))
	out, r := sanitized(t, in, testKey)
	if left := remaining(t, out, r, "jane.roe", "corp.example"); len(left) > 0 {
		t.Errorf("%q remain: a local part that is no word is still swept", left)
	}
	// A local part of fewer than four characters is no original of its own.
	sin := small(t, nil, jsonAt(manager+"/AccountService", classify("EmailAddress", "ops@corp.example")),
		jsonAt(manager, `{"@odata.id": "/redfish/v1/Managers/1", "Description": "the ops team"}`))
	sout, _ := sanitized(t, sin, testKey)
	if g := stringAt(t, decoded(t, bodyFor(t, sout, manager)), "/Description"); g != "the ops team" {
		t.Errorf("the text became %q; want a short local part left", g)
	}

}

// moreProbes248 are the probes beyond the table of its case.
func moreProbes248(t *testing.T) {
	const text = "No Link is detected on this interface."
	in := small(t, nil, jsonAt(sys, classify("SwitchConnectionID", "No Link")),
		jsonAt(manager, `{"@odata.id": "/redfish/v1/Managers/1", "Description": `+quoted(text)+`}`))
	out, r := sanitized(t, in, testKey)
	if g := stringAt(t, decoded(t, bodyFor(t, out, manager)), "/Description"); g != text || r.code != 0 {
		t.Errorf("the text became %q (exit %d); want the placeholder left", g, r.code)
	}
	if g := stringAt(t, decoded(t, bodyFor(t, out, sys)), "/SwitchConnectionID"); g != "No Link" {
		t.Errorf("the placeholder became %q", g)
	}
	nin := small(t, nil, jsonAt(sys, classify("SwitchConnectionID", "No Linkage7")),
		jsonAt(manager, `{"@odata.id": "/redfish/v1/Managers/1", "Description": "No Linkage7 here"}`))
	nout, nr := sanitized(t, nin, testKey)
	if left := remaining(t, nout, nr, "No Linkage7"); len(left) > 0 {
		t.Errorf("%q remain", left)
	}

}

// moreProbes249 are the probes beyond the table of its case.
func moreProbes249(t *testing.T) {
	in := small(t, nil, jsonAt(sys, `{"@odata.id": "/redfish/v1/Systems/1", "TraySlot": {"SerialNumber": "RVSN31337Q",`+
		` "Password": "hunter2xyzQ", "HostName": "secrethost.corp.example"}}`))
	out, r := sanitized(t, in, testKey)
	if left := remaining(t, out, r, "RVSN31337Q", "hunter2xyzQ", "secrethost"); len(left) > 0 {
		t.Errorf("%q remain under a reviewed property", left)
	}
	// A vendor segment that no Oem namespace of the capture names makes no key store.
	pem := fixedCert(t, pkix.Name{CommonName: "Rv Fake CA", Province: []string{"Rvfakeland"}})
	cert := `{"@odata.type": "#Certificate.v1_5_0.Certificate", "CertificateString": ` + quoted(pem) +
		`, "Subject": {"State": "Rvfakeland"}}`
	_, _, lines := withMap(t, small(t, nil, jsonAt(sys, `{"@odata.id": "/redfish/v1/Systems/1", "Oem": {"RvVendor": {}}}`),
		jsonAt(sys+"/SecureBoot/Oem/RvFake/Certificates/1", cert)))
	if !holdsOriginal(lines, "Rvfakeland") {
		t.Error("a certificate under an unknown vendor segment was taken as a key store's")
	}

}

// moreProbes250 are the probes beyond the table of its case.
func moreProbes250(t *testing.T) {
	in := small(t, nil, jsonAt(logEntry, logBody("mail ops@1a2b3c.com now", "ops@corp.target")))
	out, report, _, v := checked(t, in, "--keep-logs")
	if got := scanned(report, fileOf(t, out, logEntry), "email"); len(got) != 2 || v.code != 1 {
		t.Errorf("addresses with a hex host and a unit-type domain: %+v, verify %d; want both reported", got, v.code)
	}

}

// moreProbes251 are the probes beyond the table of its case.
func moreProbes251(t *testing.T) {
	const chassis = "/redfish/v1/Chassis/1"
	cert := `{"@odata.type": "#Certificate.v1_5_0.Certificate", "Subject": {"CommonName": "rvhost42",` +
		` "Organization": "rvhost43"}}`
	in := small(t, nil, jsonAt(manager+"/NetworkProtocol/HTTPS/Certificates/1", cert),
		jsonAt(chassis, `{"@odata.id": "/redfish/v1/Chassis/1", "Model": "rvhost42", "Oem": {"rvhost43": {"Count": 1}}}`),
		jsonAt(manager, `{"@odata.id": "/redfish/v1/Managers/1", "Description": "renewed cert for rvhost42 and rvhost43"}`))
	out, report, _, _ := checked(t, in)
	if g := stringAt(t, decoded(t, bodyFor(t, out, manager)), "/Description"); strings.Contains(g, "rvhost4") {
		t.Errorf("the text became %q; want a certificate's names replaced outside the members they equal", g)
	}
	doc := decoded(t, bodyFor(t, out, chassis))
	if g := stringAt(t, doc, "/Model"); g != "rvhost42" {
		t.Errorf("the Model became %q; want it kept", g)
	}
	if !slices.ContainsFunc(report.Findings, func(f reportFinding) bool {
		return f.File == fileOf(t, out, chassis) && f.Matcher == "kept-name" && f.Pointer == "/Oem/<match>"
	}) {
		t.Errorf("findings %+v; want a kept-name finding at the Oem key", report.Findings)
	}

}

// moreProbes253 are the probes beyond the table of its case.
func moreProbes253(t *testing.T) {
	const blob = "Q2xhdWRlU2VjcmV0S2V5MTIzNDU2/Nzg5MGFiY2RlZmdoaWprbG1u/b3BxcnN0dXZ3eHl6QUJDREVG"
	in := small(t, nil, jsonAt(logEntry, logBody("see /redfish/v1/Systems/1:"+blob)))
	out, report, _, _ := checked(t, in, "--keep-logs")
	if got := scanned(report, fileOf(t, out, logEntry), "base64"); len(got) != 1 {
		t.Errorf("a token joined to a Redfish path by a colon: %+v; want one base64 finding", got)
	}

}

// biosRegistryPaths holds that a system's BIOS attribute registry served at Bios/BiosRegistry is a registry, its prose
// examples unreported; the same body at another path under Bios is a resource.
func biosRegistryPaths(t *testing.T) {
	body := `{"@odata.type": "#AttributeRegistry.v1_3_0.AttributeRegistry", "Id": "RvBios.1.0.0", "RegistryVersion": "1.0.0",` +
		` "RegistryEntries": {"Attributes": [{"AttributeName": "RvMac", "HelpText": "6 hex numbers, such as 3ABBCCDDEEFF."}]}}`
	_, report, r, v := checked(t, small(t, nil, jsonAt(sys+"/Bios/BiosRegistry", body)))
	if len(report.Findings) > 0 || r.code != 0 || v.code != 0 {
		t.Errorf("sanitize %d with %+v, verify %d; want a registry's example unreported", r.code, report.Findings, v.code)
	}
	out, nreport, nr, _ := checked(t, small(t, nil, jsonAt(sys+"/Bios/RvAttributes", body)))
	if got := scanned(nreport, fileOf(t, out, sys+"/Bios/RvAttributes"), "mac"); len(got) != 1 || nr.code != 1 {
		t.Errorf("another path under Bios: sanitize %d with %+v; want the MAC reported", nr.code, nreport.Findings)
	}
}

// projectOrganization holds that the BMC software project's default certificate organization is a placeholder,
// so its Oem namespace gives no kept name; any other certificate name an Oem key equals still does.
func projectOrganization(t *testing.T) {
	cert := func(org string) string {
		return `{"@odata.type": "#Certificate.v1_5_0.Certificate", "Subject": {"Organization": ` + quoted(org) + `}}`
	}
	mgr := func(key string) string {
		return `{"@odata.id": "/redfish/v1/Managers/1", "Oem": {"` + key + `": {"@odata.id": "/redfish/v1/Managers/1/Oem/` +
			key + `"}}}`
	}
	certAt := manager + "/NetworkProtocol/HTTPS/Certificates/1"
	in := small(t, nil, jsonAt(certAt, cert("OpenBMC")), jsonAt(manager, mgr("OpenBmc")))
	out, report, r, v := checked(t, in)
	if len(report.Findings) > 0 || r.code != 0 || v.code != 0 {
		t.Errorf("the project's default organization: sanitize %d with %+v, verify %d; want none", r.code, report.Findings,
			v.code)
	}
	sameBodies(t, in, out, manager)
	_, nreport, nr, _ := checked(t, small(t, nil, jsonAt(certAt, cert("RvStack9")), jsonAt(manager, mgr("RvStack9"))))
	if !slices.ContainsFunc(nreport.Findings, func(f reportFinding) bool { return f.Matcher == "kept-name" }) || nr.code != 1 {
		t.Errorf("another organization an Oem key equals: sanitize %d with %+v; want a kept-name finding", nr.code,
			nreport.Findings)
	}
}
