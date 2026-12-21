// SPDX-License-Identifier: BSD-3-Clause

package fixtures_test

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/json/jsontext"
	"encoding/pem"
	"io"
	"maps"
	"math/big"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/internal/identity"
	"github.com/sineferro/tyto/platform/answerer"
	"github.com/sineferro/tyto/testing/fixtures"
)

const (
	sys      = "/redfish/v1/Systems/S-PLANTED-0001"
	nic      = sys + "/EthernetInterfaces/020000A1B2C3"
	bmc      = "/redfish/v1/Managers/BMC"
	protocol = bmc + "/NetworkProtocol"
	chassis  = "/redfish/v1/Chassis/1U"
	login    = bmc + "/LogServices/Log/Entries/1"
	https    = protocol + "/HTTPS/Certificates/1"
	sessions = "/redfish/v1/SessionService/Sessions"
	gone     = sessions + "/1234567890ABCDEF"
	metadata = "/redfish/v1/$metadata"

	mockupSystem = "/redfish/v1/Systems/437XR1138R2"
	systemUUID   = "38947555-7742-3448-3784-823347823834"
	loginLine    = "Login session PLANTEDSESSION01 opened by planted-operator from 203.0.113.17"
	bootOption   = "PXE IPv4 Netcard NX2 PCI 0000:18:00.0 MAC 02:00:00:A1:B2:C3 Disk S-PLANTED-0002"
	fidelity     = `{ "Reading":1152921504606846977 ,"MetricValueStale" :  true, "Serial":"S-PLANTED-0003"}`
)

// The default set's values, in its order, with the originals each substitutes; the certificate is
// checked by what it holds.
var defaultValues = []struct {
	class    identity.Class
	value    string
	replaces []string
}{
	{identity.Serial, "S-PLANTED-0001", []string{"437XR1138R2"}},
	{identity.Serial, "S-PLANTED-0002", nil},
	{identity.Serial, "S-PLANTED-0003", nil},
	{identity.Timestamp, "2026-03-14T15:09:26Z", nil},
	{identity.UUID, "5f1a6c3e-9b2d-4e7f-8a01-c2d3e4f5a6b7", []string{systemUUID}},
	{identity.UUID, "0d4c2b1a-7e6f-4a5b-9c8d-1e2f3a4b5c6d", nil},
	{identity.UUID, "9a8b7c6d-5e4f-4a3b-8c2d-1e0f9a8b7c6d", nil},
	{identity.MAC, "02:00:00:A1:B2:C3", []string{"12:44:6A:3B:04:11"}},
	{identity.IP, "203.0.113.17", []string{"192.168.0.10"}},
	{identity.IP, "203.0.113.254", []string{"192.168.0.1"}},
	{identity.IP, "2001:db8:8000::17", []string{"fe80::1ec1:deff:fe6f:1e24"}},
	{identity.Name, "plantedbmc", []string{"web483-bmc"}},
	{identity.Name, "bmc-planted.example", []string{"web483-bmc.dmtf.org"}},
	{identity.Name, "plantedhost", []string{"web483"}},
	{identity.Name, "host-planted.example", []string{"web483.contoso.com"}},
	{identity.Account, "planted-operator", []string{"contoso_employee457"}},
	{identity.Account, "planted-community", nil},
	{identity.Session, "PLANTEDSESSION01", []string{"1234567890ABCDEF"}},
	{identity.Freetext, loginLine, nil},
	{identity.Freetext, bootOption, nil},
	{identity.Serial, "80000A2B03C4D5E6F7", nil},
	{identity.Serial, "00:01:00:01:2C:3D:4E:5F:02:00:00:A1:B2:C4", nil},
	{identity.Serial, "UExBTlRFRC1MSUNFTlNFLVNJR05BVFVSRQ==", nil},
	{identity.Cert, "", nil},
}

// The mockup resources whose bodies the default set's sets and adds change.
// accountsListed lists the mockup's second account, which holds the account the table plants, so that capture's
// crawl reads it; the default set does the same.
var accountsListed = []fixtures.Edit{
	fixtures.Set{Path: "/redfish/v1/AccountService/Accounts", Pointer: "/Members", JSON: `[{"@odata.id": ` +
		`"/redfish/v1/AccountService/Accounts/1"}, {"@odata.id": "/redfish/v1/AccountService/Accounts/2"}]`},
	fixtures.Set{Path: "/redfish/v1/AccountService/Accounts", Pointer: "/Members@odata.count", JSON: "2"},
}

var defaultEdited = []string{
	"/redfish/v1/AccountService/Accounts",
	"/redfish/v1/Chassis/1U",
	"/redfish/v1/Managers/BMC",
	"/redfish/v1/Managers/BMC/EthernetInterfaces/eth0",
	"/redfish/v1/Managers/BMC/LogServices/Log/Entries/1",
	"/redfish/v1/Managers/BMC/NetworkProtocol",
	"/redfish/v1/Managers/BMC/NetworkProtocol/HTTPS/Certificates/1",
	mockupSystem,
	mockupSystem + "/LogServices/Log1/Entries/2",
	mockupSystem + "/SimpleStorage/1",
}

// The planted resources whose headers the default set gives.
var defaultHeadered = []string{"/redfish/v1", sys, sys + "/Certificates/contoso-root"}

// twin is one value that substitutes two originals.
var twin = fixtures.Value{Class: identity.Name, Value: "PlantedTwin", Replaces: []string{"AliasOne", "AliasTwo"}}

var macs = []string{
	"02:00:00:A1:B2:C3", "02:00:00:a1:b2:c3", "02-00-00-A1-B2-C3", "02-00-00-a1-b2-c3",
	"0200.00A1.B2C3", "0200.00a1.b2c3", "020000A1B2C3", "020000a1b2c3",
}

// tableSubstitutions are the default set's values that substitute an original, and only that.
func tableSubstitutions() []fixtures.Value {
	var out []fixtures.Value
	for _, v := range defaultValues {
		if len(v.replaces) > 0 {
			out = append(out, fixtures.Value{Class: v.class, Value: v.value, Replaces: v.replaces})
		}
	}
	return out
}

// A held string is one string the build wrote: a JSON string or member name, a raw-dump line, or a
// line of a file that is not JSON.
type held struct {
	file    string
	line    int
	pointer string
	key     bool
	text    string
	json    bool
}

func heldInJSON(t *testing.T, data []byte, file string, line int, prefix string) []held {
	t.Helper()
	var out []held
	dec := lenientDecoder(data)
	for {
		tok, err := dec.ReadToken()
		if err == io.EOF {
			return out
		}
		if err != nil {
			t.Fatalf("%s line %d: %v", file, line, err)
		}
		if tok.Kind() != '"' {
			continue
		}
		kind, n := dec.StackIndex(dec.StackDepth())
		out = append(out, held{file, line, prefix + string(dec.StackPointer()), kind == '{' && n%2 == 1, tok.String(), true})
	}
}

// lenientDecoder reads a body as the unplanted build does, repeated names and bad UTF-8 and all.
func lenientDecoder(data []byte) *jsontext.Decoder {
	return jsontext.NewDecoder(bytes.NewReader(data), jsontext.AllowDuplicateNames(true), jsontext.AllowInvalidUTF8(true))
}

func heldInText(data []byte, file string) []held {
	var out []held
	n := 0
	for l := range strings.Lines(string(data)) {
		n++
		out = append(out, held{file: file, line: n, text: l})
	}
	return out
}

func heldInJSONLines(t *testing.T, root, name string) []held {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(root, name))
	if err != nil {
		t.Fatal(err)
	}
	var out []held
	n := 0
	for l := range bytes.Lines(data) {
		n++
		out = append(out, heldInJSON(t, l, name, n, "")...)
	}
	return out
}

// heldIn lists every string of a build in output order, read by this test's own means.
func heldIn(t *testing.T, form fixtures.Form, out string) []held {
	t.Helper()
	switch form {
	case fixtures.IPMIDumps:
		return heldInIPMI(t, out)
	case fixtures.LocalTrace:
		return heldInPaired(t, out)
	}
	capture, err := os.ReadFile(filepath.Join(out, "capture.json"))
	if err != nil {
		t.Fatal(err)
	}
	all := heldInJSON(t, capture, "capture.json", 0, "")
	all = append(all, heldInJSONLines(t, out, "requests.jsonl")...)
	requests, err := os.ReadFile(filepath.Join(out, "requests.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	for l := range bytes.Lines(requests) {
		var r struct{ Body *struct{ File string } }
		if err := json.Unmarshal(l, &r); err != nil {
			t.Fatal(err)
		}
		if r.Body == nil {
			continue
		}
		data, err := os.ReadFile(filepath.Join(out, r.Body.File))
		if err != nil {
			t.Fatal(err)
		}
		if json.Valid(data) {
			all = append(all, heldInJSON(t, data, r.Body.File, 0, "")...)
		} else {
			all = append(all, heldInText(data, r.Body.File)...)
		}
	}
	all = append(all, heldInJSONLines(t, out, "links.jsonl")...)
	all = append(all, heldInJSONLines(t, out, "probes.jsonl")...)
	volatile, err := os.ReadFile(filepath.Join(out, "volatile.json"))
	if err != nil {
		t.Fatal(err)
	}
	return append(all, heldInJSON(t, volatile, "volatile.json", 0, "")...)
}

func positionsOf(notations []string, all []held) []fixtures.Position {
	var once []string
	for _, n := range notations {
		if !slices.Contains(once, n) {
			once = append(once, n)
		}
	}
	var out []fixtures.Position
	for _, s := range all {
		for _, n := range once {
			if strings.Contains(s.text, n) {
				out = append(out, fixtures.Position{File: s.file, Line: s.line, Pointer: s.pointer, Key: s.key, Notation: n})
			}
		}
	}
	return out
}

// checkEntries requires the manifest to list the default set's values in its order, each with its
// class's notations.
func checkEntries(t *testing.T, form fixtures.Form, m fixtures.Manifest) {
	t.Helper()
	if len(m) != len(defaultValues) {
		t.Fatalf("form %d: %d entries, want %d", form, len(m), len(defaultValues))
	}
	for i, e := range m {
		if want := defaultValues[i]; e.Class != want.class || (want.class != identity.Cert && e.Value != want.value) {
			t.Errorf("form %d: entry %d is %s %q, want %s %q", form, i, e.Class, e.Value, want.class, want.value)
		}
		notations, err := identity.Notations(e.Class, e.Value)
		if err != nil || !slices.Equal(e.Notations, notations) {
			t.Errorf("form %d: %q has notations %q, want %q (%v)", form, e.Value, e.Notations, notations, err)
		}
	}
}

// checkManifest requires each entry's positions to be every string of the build holding one of
// its notations, and no notation anywhere else.
func checkManifest(t *testing.T, form fixtures.Form, out string, m fixtures.Manifest) {
	t.Helper()
	all := heldIn(t, form, out)
	for _, e := range m {
		want := positionsOf(e.Notations, all)
		// The IPMI dumps carry only some of the set's values; the others have no positions there.
		if form == fixtures.IPMIDumps && len(want) == 0 && len(e.Positions) == 0 {
			continue
		}
		if len(want) == 0 || !reflect.DeepEqual(e.Positions, want) {
			t.Errorf("form %d: %s %.40q at\n%v\nwant\n%v", form, e.Class, e.Value, e.Positions, want)
		}
	}
	checkNowhereElse(t, form, out, m, all)
}

// jsonAndRest splits an output file into its JSON documents and the bytes outside them, each
// piece ended by a NUL so no match spans two.
func jsonAndRest(t *testing.T, form fixtures.Form, name string, data []byte) (docs [][]byte, outside []byte) {
	t.Helper()
	switch {
	case strings.HasSuffix(name, ".jsonl"):
		return slices.Collect(bytes.Lines(data)), nil
	case json.Valid(data):
		return [][]byte{data}, nil
	}
	return nil, data
}

// blankStrings is doc with each string and member name, quotes and all, turned to NULs.
func blankStrings(t *testing.T, doc []byte) []byte {
	t.Helper()
	out := slices.Clone(doc)
	dec := lenientDecoder(doc)
	for {
		if dec.PeekKind() == '"' {
			v, err := dec.ReadValue()
			if err != nil {
				t.Fatal(err)
			}
			end := int(dec.InputOffset())
			clear(out[end-len(v) : end])
			continue
		}
		if _, err := dec.ReadToken(); err == io.EOF {
			return out
		} else if err != nil {
			t.Fatal(err)
		}
	}
}

// checkNowhereElse requires each notation outside JSON documents as often as the strings there hold
// it, and nowhere in a JSON document outside its strings, so a notation in a file nothing lists,
// or in no string, is caught. A notation made only of what JSON writes between strings may stand
// in a number, a literal or the punctuation, none of which is a position.
func checkNowhereElse(t *testing.T, form fixtures.Form, out string, m fixtures.Manifest, all []held) {
	t.Helper()
	files := outputFiles(t, out)
	plain := map[string][]string{}
	for _, s := range all {
		if !s.json {
			plain[s.file] = append(plain[s.file], s.text)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(files)) {
		file := name
		if file == "." {
			file = ""
		}
		docs, outside := jsonAndRest(t, form, name, files[name])
		var between []byte
		for _, d := range docs {
			between = append(append(between, blankStrings(t, d)...), 0)
		}
		for _, e := range m {
			for _, n := range e.Notations {
				other := 0
				for _, text := range plain[file] {
					other += strings.Count(text, n)
				}
				if got := bytes.Count(outside, []byte(n)); got != other {
					t.Errorf("%s: %q %d times outside JSON, its other strings hold it %d times", name, n, got, other)
				}
				if strings.Trim(n, "0123456789+-.eEtrufalsn{}[]:, \t\r\n") != "" && bytes.Contains(between, []byte(n)) {
					t.Errorf("%s: %q stands in JSON outside any string", name, n)
				}
			}
		}
	}
}

// checkSameHeaders requires the crawl directory's records, its repeats aside, to be the capture directory's
// requests with their headers as they arrived.
func checkSameHeaders(t *testing.T, raw, dir string) {
	t.Helper()
	records := map[string]answerer.Record{}
	for _, r := range readDump(t, raw).Records {
		if parentOf(r.Path) == r.Path {
			records[r.Path] = r
		}
	}
	lines, _, d := requestIndex(t, dir)
	if len(lines) == 0 {
		t.Fatal("no request line of a resource")
	}
	for url, n := range lines {
		req, r := d.Requests[n-1], records[url]
		if _, ok := records[url]; !ok && req.Status == 404 {
			continue // capture asks for what the mockup lacks, and is answered 404
		}
		got, want := asArrived(req.RespHeaders), r.Headers
		if r.Status == 404 {
			drop := func(h answerer.Header) bool { return h.Name == "Date" } // an absent path is dated by the form's own draw
			got, want = slices.DeleteFunc(got, drop), slices.DeleteFunc(slices.Clone(want), drop)
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s: headers %v; the record has %v", url, got, want)
		}
	}
}

func checkCertificate(t *testing.T, e fixtures.Entry) {
	t.Helper()
	block, rest := pem.Decode([]byte(e.Value))
	if block == nil || block.Type != "CERTIFICATE" || len(rest) != 0 {
		t.Fatalf("certificate value %q is not one PEM certificate", e.Value)
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	seed := sha256.Sum256([]byte("tyto planted certificate"))
	key := ed25519.NewKeyFromSeed(seed[:])
	if pub, ok := cert.PublicKey.(ed25519.PublicKey); !ok || !pub.Equal(key.Public()) {
		t.Error("the certificate's key is not the one from the fixed seed")
	}
	if err := cert.CheckSignature(cert.SignatureAlgorithm, cert.RawTBSCertificate, cert.Signature); err != nil {
		t.Errorf("not signed by its own key: %v", err)
	}
	if len(cert.Extensions) != 0 {
		t.Errorf("certificate has %d extensions, want none", len(cert.Extensions))
	}
	from, until := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(2036, 1, 1, 0, 0, 0, 0, time.UTC)
	if cert.Subject.String() != "CN=bmc-planted.example" || cert.Issuer.String() != "CN=bmc-planted.example" ||
		cert.SerialNumber.Int64() != 1 || !cert.NotBefore.Equal(from) || !cert.NotAfter.Equal(until) {
		t.Errorf("certificate %s by %s, serial %v, %v to %v",
			cert.Subject, cert.Issuer, cert.SerialNumber, cert.NotBefore, cert.NotAfter)
	}
}

// namedPositions are the directory positions the default set's table names, value by value.
func namedPositions(t *testing.T, out string) map[string][]fixtures.Position {
	t.Helper()
	lines, files, d := requestIndex(t, out)
	body := func(url, pointer, notation string) fixtures.Position {
		f, ok := files[url]
		if !ok {
			t.Fatalf("no body for %s", url)
		}
		return fixtures.Position{File: f, Pointer: pointer, Notation: notation}
	}
	req := func(url, pointer, notation string) fixtures.Position {
		n, ok := lines[url]
		if !ok {
			t.Fatalf("no request for %s", url)
		}
		return fixtures.Position{File: "requests.jsonl", Line: n, Pointer: pointer, Notation: notation}
	}
	resp := func(url, name string, nth int, notation string) fixtures.Position {
		p := req(url, "", notation)
		p.Pointer = "/respHeaders/" + strconv.Itoa(headerIndex(t, d.Requests[p.Line-1].RespHeaders, name, nth)) + "/1"
		return p
	}
	capture := func(pointer, notation string) fixtures.Position {
		return fixtures.Position{File: "capture.json", Pointer: pointer, Notation: notation}
	}
	link := func(from, pointer, field, notation string) fixtures.Position {
		data, err := os.ReadFile(filepath.Join(out, "links.jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		for l := range bytes.Lines(data) {
			n++
			var ln capdir.Link
			if err := json.Unmarshal(l, &ln); err != nil {
				t.Fatal(err)
			}
			if ln.From == from && ln.Pointer == pointer {
				return fixtures.Position{File: "links.jsonl", Line: n, Pointer: field, Notation: notation}
			}
		}
		t.Fatalf("no link from %s at %s", from, pointer)
		return fixtures.Position{}
	}
	const s1, s2 = "S-PLANTED-0001", "S-PLANTED-0002"
	oemLink := "/Oem/Planted/" + s1 + "/@odata.id"
	key := body(sys, "/Oem/Planted/"+s1, s1)
	key.Key = true
	want := map[string][]fixtures.Position{
		s1: {
			body(sys, "/Id", s1), body(sys, "/SerialNumber", s1), body(sys, "/Name", s1), body(sys, "/@odata.id", s1),
			key, body(sys, oemLink, s1),
			req(sys, "/url", s1), req(sys+"/Bios", "/from", s1),
			resp(sys, "Location", 0, s1), resp(sys, "Link", 1, s1), resp(sys, "ETag", 0, s1),
			resp(sys+"/Certificates/contoso-root", "Location", 0, s1), resp("/redfish/v1", "Server", 0, s1),
			link(sys, oemLink, "/from", s1), link(sys, oemLink, "/pointer", s1),
			link(sys, oemLink, "/raw", s1), link(sys, oemLink, "/key", s1),
		},
		s2: {
			body(sys+"/SimpleStorage/1", "/Devices/0/SerialNumber", s2), body(sys, "/Oem/Planted/BootOptionName", s2),
		},
		"S-PLANTED-0003":                       {body(chassis, "/Oem/Planted/Fidelity/Serial", "S-PLANTED-0003")},
		"2026-03-14T15:09:26Z":                 {body(chassis, "/Oem/Planted/ManufacturingDate", "2026-03-14T15:09:26Z")},
		"5f1a6c3e-9b2d-4e7f-8a01-c2d3e4f5a6b7": {body(sys, "/UUID", "5F1A6C3E-9B2D-4E7F-8A01-C2D3E4F5A6B7")},
		"0d4c2b1a-7e6f-4a5b-9c8d-1e2f3a4b5c6d": {
			body(chassis, "/Oem/Planted/ChassisGUID", "0D4C2B1A-7E6F-4A5B-9C8D-1E2F3A4B5C6D"),
		},
		"9a8b7c6d-5e4f-4a3b-8c2d-1e0f9a8b7c6d": {body(chassis, "/Oem/Planted/LinkGUID", "9a8b7c6d5e4f4a3b8c2d1e0f9a8b7c6d")},
		macs[0]: {
			body(nic, "/MACAddress", macs[0]), body(nic, "/PermanentMACAddress", macs[0]), body(nic, "/Id", macs[6]),
			body(nic, "/@odata.id", macs[6]), req(nic, "/url", macs[6]),
			body(sys, "/Boot/UefiTargetBootSourceOverride", macs[6]), body(sys, "/Oem/Planted/UefiDevicePath", macs[1]),
			body(sys, "/Oem/Planted/BootOrder/1", macs[2]), body(sys, "/Oem/Planted/BootOptionName", macs[0]),
		},
		"203.0.113.17":      {body(nic, "/IPv4Addresses/0/Address", "203.0.113.17"), body(login, "/Message", "203.0.113.17")},
		"203.0.113.254":     {body(nic, "/IPv4Addresses/0/Gateway", "203.0.113.254")},
		"2001:db8:8000::17": {body(nic, "/IPv6Addresses/0/Address", "2001:db8:8000::17")},
		"plantedbmc":        {body(protocol, "/HostName", "plantedbmc")},
		"bmc-planted.example": {
			body(protocol, "/FQDN", "bmc-planted.example"), body(https, "/Subject/CommonName", "bmc-planted.example"),
			body(https, "/Issuer/CommonName", "bmc-planted.example"), resp("/redfish/v1", "Server", 0, "bmc-planted.example"),
			capture("/target", "bmc-planted.example"), capture("/tls/subject", "bmc-planted.example"),
			capture("/tls/issuer", "bmc-planted.example"),
		},
		"plantedhost":          {body(sys, "/HostName", "plantedhost"), capture("/note", "plantedhost")},
		"host-planted.example": {body(nic, "/FQDN", "host-planted.example")},
		"planted-operator": {
			body("/redfish/v1/AccountService/Accounts/2", "/UserName", "planted-operator"),
			body(login, "/Message", "planted-operator"),
		},
		"planted-community": {body(protocol, "/SNMP/CommunityStrings/0/CommunityString", "planted-community")},
		"PLANTEDSESSION01": {
			body(sessions, "/Members/0/@odata.id", "PLANTEDSESSION01"),
			body(login, "/Message", "PLANTEDSESSION01"), body(sys+"/LogServices/Log1/Entries/2", "/Message", "PLANTEDSESSION01"),
		},
		loginLine:            {body(login, "/Message", loginLine)},
		bootOption:           {body(sys, "/Oem/Planted/BootOptionName", bootOption)},
		"80000A2B03C4D5E6F7": {body(protocol, "/SNMP/EngineId/EnterpriseSpecificMethod", "80000A2B03C4D5E6F7")},
		"00:01:00:01:2C:3D:4E:5F:02:00:00:A1:B2:C4": {
			body(bmc+"/EthernetInterfaces/eth0", "/Oem/Planted/DHCPv6DUID", "00:01:00:01:2C:3D:4E:5F:02:00:00:A1:B2:C4"),
		},
		"UExBTlRFRC1MSUNFTlNFLVNJR05BVFVSRQ==": {
			body(bmc, "/Oem/Planted/LicenseSignature", "UExBTlRFRC1MSUNFTlNFLVNJR05BVFVSRQ=="),
		},
	}
	for i, n := range macs {
		want[macs[0]] = append(want[macs[0]], body(bmc, "/Oem/Planted/MACs/"+strconv.Itoa(i), n))
	}
	return want
}

// substitutedMockup is a copy of the mockup, under the same name, with subs applied to its paths
// and files by this test's own means.
func substitutedMockup(t *testing.T, subs []fixtures.Value) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), filepath.Base(mockup))
	for rel, data := range filesUnder(t, mockup) {
		p := filepath.Join(dir, filepath.FromSlash(swapped(t, subs, filepath.ToSlash(rel))))
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(swappedDoc(t, subs, data)), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// withoutMember is doc less its top-level member name, that member's value and the comma after it.
func withoutMember(t *testing.T, doc []byte, name string) string {
	t.Helper()
	dec := jsontext.NewDecoder(bytes.NewReader(doc))
	if _, err := dec.ReadToken(); err != nil {
		t.Fatal(err)
	}
	for dec.PeekKind() == '"' {
		from := dec.InputOffset()
		tok, err := dec.ReadToken()
		if err != nil {
			t.Fatal(err)
		}
		member := tok.String()
		if err := dec.SkipValue(); err != nil {
			t.Fatal(err)
		}
		if member == name {
			rest := bytes.TrimLeft(doc[dec.InputOffset():], " \t\r\n")
			return string(doc[:from]) + string(bytes.TrimPrefix(rest, []byte(",")))
		}
	}
	t.Fatalf("no top-level member %q", name)
	return ""
}

// valueAt is the value at pointer in doc as written, reached through member names alone.
func valueAt(t *testing.T, doc []byte, pointer string) string {
	t.Helper()
	dec := jsontext.NewDecoder(bytes.NewReader(doc))
	for {
		if _, err := dec.ReadToken(); err != nil {
			t.Fatalf("no value at %s: %v", pointer, err)
		}
		if kind, n := dec.StackIndex(dec.StackDepth()); kind == '{' && n%2 == 1 && string(dec.StackPointer()) == pointer {
			v, err := dec.ReadValue()
			if err != nil {
				t.Fatal(err)
			}
			return string(v)
		}
	}
}

func TestPlanting(t *testing.T) {
	t.Run("T-STUB-212", func(t *testing.T) {
		plant := fixtures.Default()
		outs := map[fixtures.Form]string{}
		for _, form := range forms {
			out, m := plantedBuild(t, form, plant)
			outs[form] = out
			checkEntries(t, form, m)
			checkManifest(t, form, out, m)
			if form == fixtures.CaptureDir {
				cert := m[len(m)-1]
				checkCertificate(t, cert)
				named := namedPositions(t, out)
				for _, e := range m {
					for _, p := range named[e.Value] {
						if !slices.Contains(e.Positions, p) {
							t.Errorf("%.40q: no position %+v", e.Value, p)
						}
					}
				}
				_, files, _ := requestIndex(t, out)
				for i, want := range []fixtures.Position{
					{File: files[https], Pointer: "/CertificateString", Notation: cert.Notations[0]},
					{File: files[https], Pointer: "/Fingerprint", Notation: cert.Notations[1]},
					{File: "capture.json", Pointer: "/tls/leafSha256", Notation: cert.Notations[2]},
				} {
					if !slices.Contains(cert.Positions, want) {
						t.Errorf("certificate notation %d: no position %+v", i, want)
					}
				}
			}
		}
		checkSameHeaders(t, outs[fixtures.CrawlDir], outs[fixtures.CaptureDir])
		if !reflect.DeepEqual(plant, fixtures.Default()) {
			t.Error("Build changed the plant set it was given")
		}
	})
	t.Run("unplanted, no planted notation occurs", func(t *testing.T) {
		var all []string
		for _, v := range defaultValues[:len(defaultValues)-1] {
			n, err := identity.Notations(v.class, v.value)
			if err != nil {
				t.Fatal(err)
			}
			all = append(all, n...)
		}
		for _, form := range forms {
			out := filepath.Join(t.TempDir(), "out")
			m, err := fixtures.Build(mockup, out, form, 1, now, nil)
			if err != nil || len(m) != 0 {
				t.Fatalf("form %d: manifest %v, %v; want none", form, m, err)
			}
			files := outputFiles(t, out)
			for _, name := range slices.Sorted(maps.Keys(files)) {
				lower := bytes.ToLower(files[name])
				for _, n := range all {
					if bytes.Contains(lower, []byte(strings.ToLower(n))) {
						t.Errorf("form %d: %s holds %q unplanted", form, name, n)
					}
				}
			}
		}
	})
	t.Run("no original substituted remains as a token", func(t *testing.T) {
		data, err := os.ReadFile(filepath.Join(mockup, "Systems/437XR1138R2/index.json"))
		if err != nil {
			t.Fatal(err)
		}
		var system struct{ UUID string }
		if err := json.Unmarshal(data, &system); err != nil || system.UUID != systemUUID {
			t.Fatalf("the mockup's system UUID is %q (%v), want %s", system.UUID, err, systemUUID)
		}
		for _, form := range forms {
			out, _ := plantedBuild(t, form, fixtures.Default())
			all := heldIn(t, form, out)
			for _, v := range defaultValues {
				for _, o := range v.replaces {
					ns, err := identity.Notations(v.class, o)
					if err != nil {
						t.Fatal(err)
					}
					for _, s := range all {
						for _, n := range ns {
							if tokenAt(s.text, n) >= 0 {
								t.Errorf("form %d: %s line %d %s still holds %q", form, s.file, s.line, s.pointer, n)
							}
						}
					}
				}
			}
		}
	})
	t.Run("a planted build is the unplanted build of the planted tree", func(t *testing.T) {
		subs := tableSubstitutions()
		renamed := substitutedMockup(t, subs)
		var oracle string
		for _, form := range forms {
			want := filepath.Join(t.TempDir(), "want")
			if _, err := fixtures.Build(renamed, want, form, 1, now, &fixtures.Plant{Edits: accountsListed}); err != nil {
				t.Fatal(err)
			}
			if form == fixtures.CaptureDir {
				oracle = want
			}
			got, _ := plantedBuild(t, form, &fixtures.Plant{Values: subs, Edits: accountsListed})
			gotFiles, wantFiles := outputFiles(t, got), outputFiles(t, want)
			if !slices.Equal(slices.Sorted(maps.Keys(gotFiles)), slices.Sorted(maps.Keys(wantFiles))) {
				t.Fatalf("form %d: files %q, want %q",
					form, slices.Sorted(maps.Keys(gotFiles)), slices.Sorted(maps.Keys(wantFiles)))
			}
			for _, name := range slices.Sorted(maps.Keys(wantFiles)) {
				if !bytes.Equal(gotFiles[name], wantFiles[name]) {
					t.Errorf("form %d: %s differs from the unplanted build of the substituted mockup", form, name)
				}
			}
		}
		out, _ := plantedBuild(t, fixtures.CaptureDir, fixtures.Default())
		_, _, planted := requestIndex(t, out)
		_, _, unplanted := requestIndex(t, oracle)
		if len(planted.Requests) != len(unplanted.Requests) {
			t.Fatalf("%d requests, the substituted mockup's build %d", len(planted.Requests), len(unplanted.Requests))
		}
		unsized := func(hs [][2]string) [][2]string {
			return slices.DeleteFunc(slices.Clone(hs), func(h [2]string) bool { return h[0] == "Content-Length" })
		}
		for i, r := range planted.Requests {
			u := unplanted.Requests[i]
			same := r.URL == u.URL && slices.Equal(unsized(r.RespHeaders), unsized(u.RespHeaders))
			if same == slices.Contains(defaultHeadered, strings.TrimSuffix(r.URL, "/")) {
				t.Errorf("%s: headers %q against %s %q; the set gives headers only on %q",
					r.URL, r.RespHeaders, u.URL, u.RespHeaders, defaultHeadered)
			}
		}
	})
	t.Run("bytes outside planted values are the mockup's", func(t *testing.T) {
		subs := tableSubstitutions()
		out, _ := plantedBuild(t, fixtures.CaptureDir, fixtures.Default())
		_, files, d := requestIndex(t, out)
		for _, r := range d.Requests {
			if r.Body != nil {
				if _, err := d.Body(r); err != nil {
					t.Errorf("%s: %v", r.URL, err)
				}
			}
		}
		source := mockupFiles(t, mockup)
		dead := sessionMembers(t, source)
		read := func(url string) string {
			data, err := os.ReadFile(filepath.Join(out, files[url]))
			if err != nil {
				t.Fatalf("%s: %v", url, err)
			}
			return string(data)
		}
		for _, p := range slices.Sorted(maps.Keys(source)) {
			// A session's member and a resource nothing links to are never read by capture's crawl.
			if _, read := files[swapped(t, subs, p)]; dead[p] || !read {
				continue
			}
			kept := read(swapped(t, subs, p)) == swappedDoc(t, subs, source[p])
			if edited := slices.Contains(defaultEdited, p); kept == edited {
				t.Errorf("%s: body kept %v; the set edits only %q", p, kept, defaultEdited)
			}
		}
		const melting = `"System May be Melting"`
		logBody := string(source["/redfish/v1/Managers/BMC/LogServices/Log/Entries/1"])
		if !strings.Contains(logBody, melting) {
			t.Fatal("the mockup's log entry moved")
		}
		want := strings.Replace(swappedDoc(t, subs, []byte(logBody)), melting, `"`+loginLine+`"`, 1)
		if got := read(login); got != want {
			t.Errorf("log entry: set changed more than the Message")
		}
		planted := []byte(read(chassis))
		if got, want := withoutMember(t, planted, "Oem"), swappedDoc(t, subs, source[chassis]); got != want {
			t.Errorf("chassis: the adds changed more than the Oem member they make")
		}
		if got := valueAt(t, planted, "/Oem/Planted/Fidelity"); got != fidelity {
			t.Errorf("chassis Fidelity %s, want %s byte for byte", got, fidelity)
		}
		var tray struct {
			Oem struct {
				Planted struct {
					TraySlot       int
					RackTopologyId string
				}
			}
		}
		if err := json.Unmarshal(planted, &tray); err != nil {
			t.Fatal(err)
		}
		if p := tray.Oem.Planted; p.TraySlot != 7 || p.RackTopologyId != "R12-U07" {
			t.Errorf("chassis Oem.Planted TraySlot %d, RackTopologyId %q", p.TraySlot, p.RackTopologyId)
		}
		var cert struct{ FingerprintHashAlgorithm string }
		if err := json.Unmarshal([]byte(read(https)), &cert); err != nil {
			t.Fatal(err)
		}
		if cert.FingerprintHashAlgorithm != "TPM_ALG_SHA256" {
			t.Errorf("certificate FingerprintHashAlgorithm %q", cert.FingerprintHashAlgorithm)
		}
	})
	t.Run("the planted headers", func(t *testing.T) {
		out, _ := plantedBuild(t, fixtures.CaptureDir, fixtures.Default())
		lines, _, d := requestIndex(t, out)
		hs := d.Requests[lines[sys]-1].RespHeaders
		var names []string
		for _, h := range hs {
			names = append(names, h[0])
		}
		want := []string{
			"Date", "Content-Type", "Content-Length", "ETag", "Link", "Link", "Allow", "OData-Version", "Cache-Control",
			"Vary", "Location",
		}
		if !slices.Equal(names, want) {
			t.Fatalf("system headers %q, want %q", names, want)
		}
		for _, h := range []struct {
			name  string
			nth   int
			value string
		}{
			{"ETag", 0, `"S-PLANTED-0001-1"`},
			{"Link", 0, "</redfish/v1/$metadata>; rel=describedby"},
			{"Link", 1, "</redfish/v1/Systems/S-PLANTED-0001/Bios>; rel=related"},
			{"Location", 0, sys},
		} {
			if got := hs[headerIndex(t, hs, h.name, h.nth)][1]; got != h.value {
				t.Errorf("system %s number %d = %q, want %q", h.name, h.nth, got, h.value)
			}
		}
		root := d.Requests[lines["/redfish/v1"]-1].RespHeaders
		if last := root[len(root)-1]; last != [2]string{"Server", "bmcweb/2.14 (build S-PLANTED-0001 on bmc-planted.example)"} {
			t.Errorf("service root ends with %q, want the planted Server", last)
		}
		// Capture never reads a member of the session collection, so the planted session is a link alone.
		if _, ok := lines[sessions+"/PLANTEDSESSION01"]; ok {
			t.Error("the planted session has a request line")
		}
		if c := d.Capture; c.Target != "https://bmc-planted.example" || c.Note != "crawl of plantedhost" ||
			c.TLS.Subject != "CN=bmc-planted.example" || c.TLS.Issuer != "CN=bmc-planted.example" {
			t.Errorf("capture target %q, note %q, tls %+v", c.Target, c.Note, c.TLS)
		}
	})
	t.Run("a set of the caller's own", func(t *testing.T) {
		const sensors = "/redfish/v1/Chassis/1U/Sensors/AmbientTemp"
		const pair = "02-00-00-a1-b2-c9 02:00:00:A1:B2:C9 02-00-00-a1-b2-c9"
		key := ed25519.NewKeyFromSeed(make([]byte, ed25519.SeedSize))
		from, until := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(2036, 1, 1, 0, 0, 0, 0, time.UTC)
		ca := &x509.Certificate{
			SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "Probe CA"}, NotBefore: from, NotAfter: until,
		}
		leaf := &x509.Certificate{
			SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: "2M220100SL"}, NotBefore: from, NotAfter: until,
		}
		der, err := x509.CreateCertificate(nil, leaf, ca, key.Public(), key)
		if err != nil {
			t.Fatal(err)
		}
		own := func() *fixtures.Plant {
			return &fixtures.Plant{
				Values: []fixtures.Value{
					{Class: identity.Serial, Value: "S-CUSTOM-0001", Replaces: []string{"2M220100SL"}},
					{Class: identity.MAC, Value: "02:00:00:A1:B2:C9"},
					{Class: identity.Name, Value: "PlantedServices", Replaces: []string{"DataServices"}},
				},
				Edits: []fixtures.Edit{
					fixtures.Add{Path: chassis, Member: "First", JSON: "1"},
					fixtures.Add{Path: chassis, Member: "Second", JSON: "2"},
					fixtures.Add{Path: chassis, Member: "Empty", JSON: "{}"},
					fixtures.Add{Path: chassis, Pointer: "/Empty", Member: "x", JSON: "1"},
					fixtures.Add{Path: chassis, Pointer: "/Empty", Member: "y", JSON: "2"},
					fixtures.Add{Path: chassis, Member: `Q"d`, JSON: "1"},
					fixtures.Add{Path: chassis, Member: "a/b~c", JSON: "{}"},
					fixtures.Set{Path: chassis, Pointer: "/a~1b~0c", JSON: "1"},
					fixtures.Add{Path: chassis, Member: "Pair", JSON: strconv.Quote(pair)},
					fixtures.Add{Path: chassis, Member: "2M220100SL", JSON: "0"},
					fixtures.Set{Path: chassis, Pointer: "/2M220100SL", JSON: `"2M220100SL"`},
					fixtures.Header{Path: chassis, Name: "allow", Values: []string{"GET"}},
					fixtures.Header{Path: chassis, Name: "Vary", Values: []string{"Origin"}},
					fixtures.Header{Path: chassis, Name: "X-Planted", Values: []string{"a", "b 2M220100SL"}},
					fixtures.Header{Path: chassis, Name: "X-A", Values: []string{"1"}},
					fixtures.Header{Path: chassis, Name: "X-S-CUSTOM-0001", Values: []string{"2"}},
					fixtures.Header{Path: chassis, Name: "X-A", Values: []string{"3"}},
					fixtures.Header{Path: sensors, Name: "Allow", Values: []string{"HEAD"}},
					fixtures.Header{Path: metadata, Name: "X-M", Values: []string{"m"}},
					fixtures.Header{Path: gone, Name: "X-D", Values: []string{"d"}},
				},
				Leaf: string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})),
			}
		}
		plant := own()
		source := mockupFiles(t, mockup)
		services := swapped(t, plant.Values, string(source[metadata]))
		outs := map[fixtures.Form]string{}
		for _, form := range forms {
			built, m := plantedBuild(t, form, plant)
			outs[form] = built
			if len(m) != len(plant.Values) {
				t.Fatalf("form %d: %d entries, want %d", form, len(m), len(plant.Values))
			}
			checkManifest(t, form, built, m)
			var want []fixtures.Position
			_, files, _ := requestIndex(t, built)
			for _, s := range heldInText([]byte(services), files[metadata]) {
				if strings.Contains(s.text, "PlantedServices") {
					want = append(want, fixtures.Position{File: s.file, Line: s.line, Notation: "PlantedServices"})
				}
			}
			got := m[slices.IndexFunc(m, func(e fixtures.Entry) bool { return e.Value == "PlantedServices" })].Positions
			if len(want) == 0 || !reflect.DeepEqual(got, want) {
				t.Errorf("form %d: $metadata positions %+v, want %+v", form, got, want)
			}
		}
		if !reflect.DeepEqual(plant, own()) {
			t.Error("Build changed the plant set it was given")
		}
		checkSameHeaders(t, outs[fixtures.CrawlDir], outs[fixtures.CaptureDir])
		out := outs[fixtures.CaptureDir]
		lines, files, d := requestIndex(t, out)
		data, err := os.ReadFile(filepath.Join(out, files[chassis]))
		if err != nil {
			t.Fatal(err)
		}
		adds := `{"S-CUSTOM-0001": "S-CUSTOM-0001","Pair": "` + pair +
			`","a/b~c": 1,"Q\"d": 1,"Empty": {"y": 2,"x": 1},"Second": 2,"First": 1,`
		if want := adds + swappedDoc(t, plant.Values, source[chassis])[1:]; string(data) != want {
			t.Errorf("chassis body starts %.160q, want %q", data, adds)
		}
		got := d.Requests[lines[chassis]-1].RespHeaders
		var want [][2]string
		unplanted, _ := dirFrom(t, mockup, 1)
		_, _, base := requestIndex(t, unplanted)
		for _, r := range base.Requests {
			if r.URL != chassis {
				continue
			}
			for _, h := range r.RespHeaders {
				switch {
				case strings.EqualFold(h[0], "Allow"):
					h = [2]string{"allow", "GET"}
				case h[0] == "Vary":
					h[1] = "Origin"
				case h[0] == "Content-Length":
					h[1] = strconv.Itoa(len(data))
				}
				want = append(want, h)
			}
		}
		want = append(want,
			[2]string{"X-Planted", "a"}, [2]string{"X-Planted", "b S-CUSTOM-0001"},
			[2]string{"X-A", "3"}, [2]string{"X-S-CUSTOM-0001", "2"})
		if !reflect.DeepEqual(got, want) {
			t.Errorf("chassis headers %q, want %q", got, want)
		}
		var allows [][2]string
		for _, h := range d.Requests[lines[sensors]-1].RespHeaders {
			if h[0] == "Allow" {
				allows = append(allows, h)
			}
		}
		if !reflect.DeepEqual(allows, [][2]string{{"Allow", "HEAD"}}) {
			t.Errorf("relayed Allow headers %q, want one in place of both", allows)
		}
		for _, c := range []struct {
			url    string
			header [2]string
		}{{metadata, [2]string{"X-M", "m"}}} {
			if hs := d.Requests[lines[c.url]-1].RespHeaders; hs[len(hs)-1] != c.header {
				t.Errorf("%s headers %q, want %q last", c.url, hs, c.header)
			}
		}
		// Capture never reads a session's member, so the header planted on one is in no line.
		if _, ok := lines[gone]; ok {
			t.Errorf("%s has a request line", gone)
		}
		if c := d.Capture; c.Target != "https://bmc.example" || c.TLS.Subject != "CN=2M220100SL" ||
			c.TLS.Issuer != "CN=Probe CA" {
			t.Errorf("capture target %q, tls %+v; want https://bmc.example and the leaf's names as given", c.Target, c.TLS)
		}
	})
	t.Run("a secret with a quote and a backslash, in JSON and in a header", func(t *testing.T) {
		const secret = `"pl@nted\`
		plant := &fixtures.Plant{
			Values: []fixtures.Value{{Class: identity.Secret, Value: secret}},
			Edits: []fixtures.Edit{
				fixtures.Set{Path: chassis, Pointer: "/Name", JSON: `"` + quoted(t, secret) + `"`},
				fixtures.Header{Path: chassis, Name: "X-Planted", Values: []string{secret}},
			},
		}
		for _, form := range forms {
			out, m := plantedBuild(t, form, plant)
			checkManifest(t, form, out, m)
		}
	})
	t.Run("an original is a token, in any of its notations, in paths too", func(t *testing.T) {
		dir := copyMockup(t, filepath.Join(t.TempDir(), "tokens"))
		addResource(t, dir, "Tokens", `{"A": "2M220100SL_old", "B": "x:2M220100SL", "C": "Z2M220100SL", "D": "2M220100SL.x", `+
			`"L": "2m220100sl", "V": "A1:A1:A", "M": "aa-bb-cc-dd-ee-f1", "W": "Aa:bb:cc:dd:ee:f1"}`)
		reachable(t, dir, "Tokens")
		addResource(t, dir, "OnlyHere", `{"Name": "named by its path alone"}`)
		reachable(t, dir, "OnlyHere")
		plant := &fixtures.Plant{Values: []fixtures.Value{
			{Class: identity.Serial, Value: "S-CUSTOM-0001", Replaces: []string{"2M220100SL"}},
			{Class: identity.Serial, Value: "S-OVER-1", Replaces: []string{"A1:A"}},
			{Class: identity.MAC, Value: "02:00:00:00:00:09", Replaces: []string{"AA:BB:CC:DD:EE:F1"}},
			{Class: identity.Name, Value: "RenamedHere", Replaces: []string{"OnlyHere"}},
		}}
		out, _ := plantedBuildOf(t, dir, fixtures.CaptureDir, plant)
		lines, files, _ := requestIndex(t, out)
		data, err := os.ReadFile(filepath.Join(out, files["/redfish/v1/Tokens"]))
		if err != nil {
			t.Fatal(err)
		}
		want := `{"A": "2M220100SL_old", "B": "x:S-CUSTOM-0001", "C": "Z2M220100SL", "D": "2M220100SL.x", ` +
			`"L": "2m220100sl", "V": "A1:S-OVER-1", "M": "02-00-00-00-00-09", "W": "Aa:bb:cc:dd:ee:f1"}`
		if string(data) != want {
			t.Errorf("body %s, want %s", data, want)
		}
		if _, ok := lines["/redfish/v1/OnlyHere"]; ok || lines["/redfish/v1/RenamedHere"] == 0 {
			t.Errorf("requests %v, want OnlyHere renamed RenamedHere", slices.Sorted(maps.Keys(lines)))
		}
	})
	t.Run("substitution is one pass, longer originals first, then the first, whatever the values' order", func(t *testing.T) {
		dir := copyMockup(t, filepath.Join(t.TempDir(), "onepass"))
		addResource(t, dir, "OnePass",
			`{"Note": "free-original", "Chain": "A1:A1:A", "Pair": "QQ7:ZZ88", "Short": "QQ7", "Part": "A1:A", `+
				`"Tie": "R1:B:C2", "Tie2": "B:C2"}`)
		reachable(t, dir, "OnePass")
		values := []fixtures.Value{
			{Class: identity.Freetext, Value: "moved from 2M220100SL", Replaces: []string{"free-original"}},
			{Class: identity.Serial, Value: "S-CUSTOM-0001", Replaces: []string{"2M220100SL"}},
			{Class: identity.Serial, Value: "S-SHORT-1", Replaces: []string{"QQ7"}},
			{Class: identity.Serial, Value: "S-LONGER-2", Replaces: []string{"QQ7:ZZ88"}},
			{Class: identity.Serial, Value: "S-PART-3", Replaces: []string{"A1:A"}},
			{Class: identity.Serial, Value: "S-WHOLE-4", Replaces: []string{"A1:A1"}},
			{Class: identity.Serial, Value: "S-TIE-5", Replaces: []string{"R1:B"}},
			{Class: identity.Serial, Value: "S-TIE-6", Replaces: []string{"B:C2"}},
		}
		backward := slices.Clone(values)
		slices.Reverse(backward)
		for _, form := range forms {
			given, _ := plantedBuildOf(t, dir, form, &fixtures.Plant{Values: values})
			reversed, _ := plantedBuildOf(t, dir, form, &fixtures.Plant{Values: backward})
			if !maps.EqualFunc(outputFiles(t, given), outputFiles(t, reversed), bytes.Equal) {
				t.Errorf("form %d: the values in reverse order build other bytes", form)
			}
			_, files, _ := requestIndex(t, given)
			data, err := os.ReadFile(filepath.Join(given, files["/redfish/v1/OnePass"]))
			if err != nil {
				t.Fatal(err)
			}
			want := `{"Note": "moved from 2M220100SL", "Chain": "S-WHOLE-4:A", "Pair": "S-LONGER-2", "Short": "S-SHORT-1", ` +
				`"Part": "S-PART-3", "Tie": "S-TIE-5:C2", "Tie2": "S-TIE-6"}`
			if string(data) != want {
				t.Errorf("body %s, want %s", data, want)
			}
		}
	})
	t.Run("one value substitutes each of its originals", func(t *testing.T) {
		dir := copyMockup(t, filepath.Join(t.TempDir(), "twins"))
		addResource(t, dir, "Twins", `{"A": "AliasOne", "B": "AliasTwo"}`)
		reachable(t, dir, "Twins")
		plant := &fixtures.Plant{Values: []fixtures.Value{twin}}
		for _, form := range forms {
			out, m := plantedBuildOf(t, dir, form, plant)
			checkManifest(t, form, out, m)
			if got := bodyOf(t, form, out, "/redfish/v1/Twins"); got != `{"A": "PlantedTwin", "B": "PlantedTwin"}` {
				t.Errorf("form %d: body %s, want both originals replaced", form, got)
			}
		}
	})
	t.Run("substitution and search read the decoded strings", func(t *testing.T) {
		dir := copyMockup(t, filepath.Join(t.TempDir(), "escapes"))
		addResource(t, dir, "Escapes", `{"Esc": "line\naaa1", "Kept": "x\/\u0041 aaa1x", "Raw": "\u0041ZQ9"}`)
		reachable(t, dir, "Escapes")
		plant := &fixtures.Plant{
			Values: []fixtures.Value{
				{Class: identity.Serial, Value: "S-ESC-1", Replaces: []string{"aaa1"}},
				{Class: identity.Serial, Value: "u0041ZQ9"},
			},
			Edits: []fixtures.Edit{fixtures.Add{Path: chassis, Member: "Escaped", JSON: `"u0041ZQ9"`}},
		}
		for _, form := range forms {
			out, m := plantedBuildOf(t, dir, form, plant)
			checkManifest(t, form, out, m)
			want := `{"Esc": "line\nS-ESC-1", "Kept": "x\/\u0041 aaa1x", "Raw": "\u0041ZQ9"}`
			if got := bodyOf(t, form, out, "/redfish/v1/Escapes"); got != want {
				t.Errorf("form %d: body %s, want %s", form, got, want)
			}
		}
	})
	t.Run("a mockup body is read leniently, and edit text may repeat a name", func(t *testing.T) {
		dir := copyMockup(t, filepath.Join(t.TempDir(), "lenient"))
		addResource(t, dir, "Lenient",
			"{\"Name\": \"first\", \"Name\": \"AliasOne\", \"Bad\": \"\xff\", \"Both\": \"\xff AliasOne\", \"Obj\": {}}")
		reachable(t, dir, "Lenient")
		plant := &fixtures.Plant{
			Values: []fixtures.Value{{Class: identity.Name, Value: "PlantedLenient", Replaces: []string{"AliasOne"}}},
			Edits: []fixtures.Edit{
				fixtures.Add{Path: "/redfish/v1/Lenient", Pointer: "/Obj", Member: "New", JSON: `{"k": 1, "k": 2}`},
			},
		}
		want := "{\"Name\": \"first\", \"Name\": \"PlantedLenient\", \"Bad\": \"\xff\", \"Both\": \"\uFFFD PlantedLenient\", " +
			`"Obj": {"New": {"k": 1, "k": 2}}}`
		for _, form := range forms {
			out, m := plantedBuildOf(t, dir, form, plant)
			checkManifest(t, form, out, m)
			if got := bodyOf(t, form, out, "/redfish/v1/Lenient"); got != want {
				t.Errorf("form %d: body %q, want %q", form, got, want)
			}
		}
	})
	t.Run("a notation equal to an earlier one is searched once", func(t *testing.T) {
		const mac = "02:00:00:00:00:19"
		plant := &fixtures.Plant{
			Values: []fixtures.Value{{Class: identity.MAC, Value: mac}},
			Edits:  []fixtures.Edit{fixtures.Add{Path: chassis, Member: "Mac", JSON: strconv.Quote(mac)}},
		}
		for _, form := range forms {
			out, m := plantedBuild(t, form, plant)
			checkManifest(t, form, out, m)
			want := fixtures.Position{Pointer: "/Mac", Notation: mac}
			_, files, _ := requestIndex(t, out)
			want.File = files[chassis]
			if got := m[0].Positions; !reflect.DeepEqual(got, []fixtures.Position{want}) {
				t.Errorf("form %d: positions %+v, want only %+v", form, got, want)
			}
		}
	})
	t.Run("a value placed only in capture.json lands only in the directory", func(t *testing.T) {
		plant := &fixtures.Plant{
			Values: []fixtures.Value{{Class: identity.Name, Value: "noted-planted-host"}},
			Note:   "crawl of noted-planted-host",
		}
		out, m := plantedBuild(t, fixtures.CaptureDir, plant)
		checkManifest(t, fixtures.CaptureDir, out, m)
		want := []fixtures.Position{{File: "capture.json", Pointer: "/note", Notation: "noted-planted-host"}}
		if !reflect.DeepEqual(m[0].Positions, want) {
			t.Errorf("positions %+v, want %+v", m[0].Positions, want)
		}
		raw := filepath.Join(t.TempDir(), "raw")
		if _, err := fixtures.Build(mockup, raw, fixtures.CrawlDir, 1, now, plant); err == nil {
			t.Error("the raw dump, which holds no capture facts, accepted a value that lands nowhere in it")
		}
		if _, err := os.Lstat(raw); !os.IsNotExist(err) {
			t.Errorf("a refused build left %s (%v)", raw, err)
		}
	})
	t.Run("a pointer steps into an array by index", func(t *testing.T) {
		dir := copyMockup(t, filepath.Join(t.TempDir(), "arrays"))
		addResource(t, dir, "Arrays", `{"L": [10, 20, 30]}`)
		reachable(t, dir, "Arrays")
		plant := &fixtures.Plant{
			Values: []fixtures.Value{{Class: identity.Serial, Value: "S-ARRAY-1"}},
			Edits:  []fixtures.Edit{fixtures.Set{Path: "/redfish/v1/Arrays", Pointer: "/L/2", JSON: `"S-ARRAY-1"`}},
		}
		for _, form := range forms {
			out, _ := plantedBuildOf(t, dir, form, plant)
			if got := bodyOf(t, form, out, "/redfish/v1/Arrays"); got != `{"L": [10, 20, "S-ARRAY-1"]}` {
				t.Errorf("form %d: body %s", form, got)
			}
		}
	})
	t.Run("a header name may use every token character", func(t *testing.T) {
		const name = "!#$%&'*+-.^_`|~09azAZ"
		plant := &fixtures.Plant{Edits: []fixtures.Edit{fixtures.Header{Path: chassis, Name: name, Values: []string{"v"}}}}
		for _, form := range forms {
			out, _ := plantedBuild(t, form, plant)
			lines, _, d := requestIndex(t, out)
			if hs := d.Requests[lines[chassis]-1].RespHeaders; hs[len(hs)-1] != [2]string{name, "v"} {
				t.Errorf("directory: headers %q, want %q last", hs, name)
			}
		}
	})
	t.Run("the builder's own text is checked for the seed and clock given", func(t *testing.T) {
		dir := sparseMockup(t)
		plantOf := func(v string) *fixtures.Plant {
			return &fixtures.Plant{
				Values: []fixtures.Value{{Class: identity.Freetext, Value: v}},
				Edits:  []fixtures.Edit{fixtures.Add{Path: "/redfish/v1", Member: "Planted", JSON: strconv.Quote(v)}},
			}
		}
		built := func(form fixtures.Form, seed uint64, v string) error {
			_, err := fixtures.Build(dir, filepath.Join(t.TempDir(), "out"), form, seed, now, plantOf(v))
			return err
		}
		// A value of the seed's own text is refused at that seed, and taken at a seed whose text does not hold it.
		for kind, name := range []string{"Date", "ETag", "time", "connection time"} {
			v, seed := "", uint64(0)
			for s := uint64(1); s <= 20 && v == ""; s++ {
				for _, c := range seededTexts(t, dir, s)[kind] {
					if built(fixtures.CaptureDir, s+1, c) == nil {
						v, seed = c, s
						break
					}
				}
			}
			if v == "" {
				t.Fatalf("no %s of seeds 1 to 20 is missing from the next seed's build", name)
			}
			for _, form := range forms {
				// The crawl alone holds no timing.
				if form == fixtures.CrawlDir && kind >= 2 {
					continue
				}
				if err := built(form, seed, v); err == nil {
					t.Errorf("form %d: seed %d accepted the %s %q, which its own text holds", form, seed, name, v)
				}
				if err := built(form, seed+1, v); err != nil {
					t.Errorf("form %d: seed %d refused the %s %q: %v", form, seed+1, name, v, err)
				}
			}
		}
	})
}

// sparseMockup is a mockup of a service root and an empty session collection, whose few strings
// leave most numbers unheld.
func sparseMockup(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "sparse")
	addResource(t, dir, ".", `{"@odata.id": "/redfish/v1", "Sessions": {"@odata.id": "/redfish/v1/SessionService/Sessions"}}`)
	addResource(t, dir, "SessionService/Sessions", `{"@odata.id": "/redfish/v1/SessionService/Sessions", "Members": []}`)
	return dir
}

// seededTexts are the Dates, the ETags' first digits, the times and the first request's connection
// times that the unplanted build of dir writes at seed.
func seededTexts(t *testing.T, dir string, seed uint64) [4][]string {
	t.Helper()
	_, d := dirFrom(t, dir, seed)
	var out [4][]string
	first := d.Requests[0].Timing
	out[3] = []string{strconv.Itoa(first.DNS), strconv.Itoa(first.Connect), strconv.Itoa(first.TLS)}
	for _, r := range d.Requests {
		for _, h := range r.RespHeaders {
			switch h[0] {
			case "Date":
				out[0] = append(out[0], h[1])
			case "ETag":
				out[1] = append(out[1], h[1][1:9])
			}
		}
		out[2] = append(out[2], strconv.Itoa(r.Timing.TTFB), strconv.Itoa(r.Timing.Total))
	}
	return out
}

// tokenAt finds s in text where neither neighbour is a letter, digit, '-', '.' or '_'.
func tokenAt(text, s string) int {
	for from := 0; ; {
		i := strings.Index(text[from:], s)
		if i < 0 {
			return -1
		}
		i += from
		if bounded(text, i, i+len(s)) {
			return i
		}
		from = i + 1
	}
}

func bounded(text string, start, end int) bool {
	inside := func(b byte) bool {
		return b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' || b == '-' || b == '.' || b == '_'
	}
	return (start == 0 || !inside(text[start-1])) && (end == len(text) || !inside(text[end]))
}

// swapped is text with every token occurrence of each original of subs, found in text as given,
// replaced by the same notation of its value: the longer of two overlapping occurrences wins, and
// nothing replaced is looked at again.
func swapped(t *testing.T, subs []fixtures.Value, text string) string {
	t.Helper()
	type match struct {
		start, end int
		with       string
	}
	var found []match
	for _, v := range subs {
		to, err := identity.Notations(v.Class, v.Value)
		if err != nil {
			t.Fatal(err)
		}
		for _, o := range v.Replaces {
			from, err := identity.Notations(v.Class, o)
			if err != nil {
				t.Fatal(err)
			}
			for i, f := range from {
				if slices.Index(from, f) != i {
					continue
				}
				for at := 0; ; at++ {
					j := strings.Index(text[at:], f)
					if j < 0 {
						break
					}
					at += j
					if bounded(text, at, at+len(f)) {
						found = append(found, match{at, at + len(f), to[i]})
					}
				}
			}
		}
	}
	covered := make([]bool, len(text))
	var kept []match
	longest := func(a, b match) int { return (b.end - b.start) - (a.end - a.start) }
	for _, m := range slices.SortedStableFunc(slices.Values(found), longest) {
		if !slices.Contains(covered[m.start:m.end], true) {
			kept = append(kept, m)
			for i := m.start; i < m.end; i++ {
				covered[i] = true
			}
		}
	}
	slices.SortFunc(kept, func(a, b match) int { return a.start - b.start })
	var b strings.Builder
	at := 0
	for _, m := range kept {
		b.WriteString(text[at:m.start])
		b.WriteString(m.with)
		at = m.end
	}
	return b.String() + text[at:]
}

// swappedDoc is swapped applied to each decoded string and member name of a JSON document,
// re-encoding only those it changes, and to the bytes of anything else.
func swappedDoc(t *testing.T, subs []fixtures.Value, data []byte) string {
	t.Helper()
	if !json.Valid(data) {
		return swapped(t, subs, string(data))
	}
	var b strings.Builder
	at := 0
	dec := lenientDecoder(data)
	for {
		if dec.PeekKind() == '"' {
			v, err := dec.ReadValue()
			if err != nil {
				t.Fatal(err)
			}
			end := int(dec.InputOffset())
			// Bad UTF-8 decodes to U+FFFD, as the unplanted build reads it.
			s, _ := jsontext.AppendUnquote(nil, v)
			if w := swapped(t, subs, string(s)); w != string(s) {
				q, err := jsontext.AppendQuote(nil, w)
				if err != nil {
					t.Fatal(err)
				}
				b.Write(data[at : end-len(v)])
				b.Write(q)
				at = end
			}
			continue
		}
		if _, err := dec.ReadToken(); err == io.EOF {
			break
		} else if err != nil {
			t.Fatal(err)
		}
	}
	b.Write(data[at:])
	return b.String()
}

func TestDefaultCertificate(t *testing.T) {
	seed := sha256.Sum256([]byte("tyto planted certificate"))
	key := ed25519.NewKeyFromSeed(seed[:])
	tpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "bmc-planted.example"},
		NotBefore:    time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
		NotAfter:     time.Date(2036, 1, 1, 0, 0, 0, 0, time.UTC),
	}
	der, err := x509.CreateCertificate(nil, tpl, tpl, key.Public(), key)
	if err != nil {
		t.Fatal(err)
	}
	want := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
	p := fixtures.Default()
	if cert := p.Values[len(p.Values)-1]; cert.Class != identity.Cert || cert.Value != want || p.Leaf != want {
		t.Errorf("the default certificate is %s %q, leaf %q; want this release's encoding of its fields:\n%s",
			cert.Class, cert.Value, p.Leaf, want)
	}
}

func TestRefusedPlants(t *testing.T) {
	if len(fixtures.Default().Values) == 0 {
		t.Fatal("the default set is empty")
	}
	refused := func(t *testing.T, dir string, plant *fixtures.Plant) {
		t.Helper()
		for _, form := range forms {
			out := filepath.Join(t.TempDir(), "out")
			if m, err := fixtures.Build(dir, out, form, 1, now, plant); err == nil {
				t.Fatalf("form %d: Build = %d entries, nil; want a refusal", form, len(m))
			}
			if _, err := os.Lstat(out); !os.IsNotExist(err) {
				t.Errorf("form %d: a refused build left %s (%v)", form, out, err)
			}
		}
	}
	placed := func(p *fixtures.Plant, v fixtures.Value) {
		p.Values = append(p.Values, v)
		p.Edits = append(p.Edits, fixtures.Add{Path: chassis, Member: "Placed", JSON: strconv.Quote(v.Value)})
	}
	for name, spoil := range map[string]func(p *fixtures.Plant){
		"an original the mockup lacks": func(p *fixtures.Plant) {
			p.Values[0].Replaces = append(p.Values[0].Replaces, "NOT-IN-THE-MOCKUP")
		},
		"an original its class refuses": func(p *fixtures.Plant) {
			p.Values = append(p.Values,
				fixtures.Value{Class: identity.MAC, Value: "02:00:00:A1:B2:CA", Replaces: []string{"12:44:6A:3B:04"}})
		},
		"a pointer that does not resolve": func(p *fixtures.Plant) {
			p.Edits = append(p.Edits, fixtures.Set{Path: chassis, Pointer: "/NoSuchMember", JSON: `"x"`})
		},
		"a pointer naming a member only substitution would make": func(p *fixtures.Plant) {
			p.Edits = append(p.Edits, fixtures.Add{Path: chassis, Member: "437XR1138R2", JSON: "0"},
				fixtures.Set{Path: chassis, Pointer: "/S-PLANTED-0001", JSON: "1"})
		},
		"a path the mockup lacks": func(p *fixtures.Plant) {
			p.Edits = append(p.Edits, fixtures.Set{Path: "/redfish/v1/NoSuch", Pointer: "/Id", JSON: `"x"`})
		},
		"a planted path in place of the mockup's": func(p *fixtures.Plant) {
			p.Edits = append(p.Edits, fixtures.Set{Path: sys, Pointer: "/Name", JSON: `"x"`})
		},
		"an add whose member exists": func(p *fixtures.Plant) {
			p.Edits = append(p.Edits, fixtures.Add{Path: chassis, Member: "Id", JSON: `"x"`})
		},
		"an add into a value that is not an object": func(p *fixtures.Plant) {
			p.Edits = append(p.Edits, fixtures.Add{Path: chassis, Pointer: "/Id", Member: "x", JSON: "1"})
		},
		"a set whose text is not JSON": func(p *fixtures.Plant) {
			p.Edits = append(p.Edits, fixtures.Set{Path: chassis, Pointer: "/Name", JSON: `{"broken`})
		},
		"a set whose text is two values": func(p *fixtures.Plant) {
			p.Edits = append(p.Edits, fixtures.Set{Path: chassis, Pointer: "/Name", JSON: "1 2"})
		},
		"a set whose text is not JSON alone, though the body it makes is": func(p *fixtures.Plant) {
			p.Edits = append(p.Edits, fixtures.Set{Path: chassis, Pointer: "/Name", JSON: `"x", "Extra": 1`})
		},
		"a pointer into a body that is not JSON": func(p *fixtures.Plant) {
			p.Edits = append(p.Edits, fixtures.Set{Path: metadata, Pointer: "/x", JSON: `"y"`})
		},
		"a pointer that does not resolve in a dead session's body": func(p *fixtures.Plant) {
			p.Edits = append(p.Edits, fixtures.Set{Path: gone, Pointer: "/NoSuchMember", JSON: `"y"`})
		},
		"an original present only inside a longer token": func(p *fixtures.Plant) {
			placed(p, fixtures.Value{Class: identity.Serial, Value: "S-OTHER-0001", Replaces: []string{"437XR1138R"}})
		},
		"an original present only after a letter or digit": func(p *fixtures.Plant) {
			placed(p, fixtures.Value{Class: identity.Serial, Value: "S-OTHER-0001", Replaces: []string{"XR1138R2"}})
		},
		"a header on a path the mockup lacks": func(p *fixtures.Plant) {
			p.Edits = append(p.Edits, fixtures.Header{Path: "/redfish/v1/NoSuch", Name: "X", Values: []string{"y"}})
		},
		"a header on a planted path": func(p *fixtures.Plant) {
			p.Edits = append(p.Edits, fixtures.Header{Path: sys, Name: "X", Values: []string{"y"}})
		},
		"a capture certificate that is not one": func(p *fixtures.Plant) { p.Leaf = "not a certificate" },
		"a capture certificate with text after": func(p *fixtures.Plant) { p.Leaf += "trailing" },
		"a value its class refuses": func(p *fixtures.Plant) {
			placed(p, fixtures.Value{Class: identity.MAC, Value: "02:00:00:A1:B2"})
		},
		"a value that is not valid UTF-8, placed in a body that is not JSON": func(p *fixtures.Plant) {
			p.Values = append(p.Values,
				fixtures.Value{Class: identity.Name, Value: "Planted\xffServices", Replaces: []string{"DataServices"}})
		},
		"a value given twice": func(p *fixtures.Plant) {
			placed(p, fixtures.Value{Class: identity.Serial, Value: "S-PLANTED-0002"})
		},
		"a notation the mockup already holds, in another case": func(p *fixtures.Plant) {
			placed(p, fixtures.Value{Class: identity.Name, Value: "WEBFRONTEND483"})
		},
		"a notation the mockup already holds, in another notation": func(p *fixtures.Plant) {
			placed(p, fixtures.Value{Class: identity.UUID, Value: "84ffcbb0-50dd-c7fa-9cdd-b59014546e59"})
		},
		"a notation the mockup holds inside a longer string": func(p *fixtures.Plant) {
			placed(p, fixtures.Value{Class: identity.Name, Value: "ebFrontEnd48"})
		},
		"a value inside another, in another case": func(p *fixtures.Plant) {
			placed(p, fixtures.Value{Class: identity.Serial, Value: "s-planted-000"})
		},
		"a value holding another, not freetext or secret": func(p *fixtures.Plant) {
			placed(p, fixtures.Value{Class: identity.Name, Value: "x-plantedbmc-x"})
		},
		"a freetext value inside another value": func(p *fixtures.Plant) {
			placed(p, fixtures.Value{Class: identity.Freetext, Value: "plantedbm"})
		},
		"two values with an original in common, in another notation": func(p *fixtures.Plant) {
			placed(p, fixtures.Value{Class: identity.MAC, Value: "02:00:00:A1:B2:CA", Replaces: []string{"12446a3b0411"}})
		},
		"two values whose originals share a notation, in two classes": func(p *fixtures.Plant) {
			placed(p, fixtures.Value{Class: identity.Serial, Value: "S-OTHER-0001", Replaces: []string{"12446A3B0411"}})
		},
		"a value holding a line feed": func(p *fixtures.Plant) {
			p.Values = append(p.Values, fixtures.Value{Class: identity.Freetext, Value: "planted\nline"})
			p.Edits = append(p.Edits, fixtures.Set{Path: chassis, Pointer: "/Name", JSON: `"planted\nline"`})
		},
		"a value holding a NUL": func(p *fixtures.Plant) {
			p.Values = append(p.Values, fixtures.Value{Class: identity.Secret, Value: "planted\x00line"})
			p.Edits = append(p.Edits, fixtures.Set{Path: chassis, Pointer: "/Name", JSON: `"planted\u0000line"`})
		},
		"a value holding a tab": func(p *fixtures.Plant) {
			p.Values = append(p.Values, fixtures.Value{Class: identity.Freetext, Value: "planted\tline"})
			p.Edits = append(p.Edits, fixtures.Set{Path: chassis, Pointer: "/Name", JSON: `"planted\tline"`})
		},
		"a value holding a DEL": func(p *fixtures.Plant) {
			p.Values = append(p.Values, fixtures.Value{Class: identity.Freetext, Value: "planted\x7fline"})
			p.Edits = append(p.Edits, fixtures.Set{Path: chassis, Pointer: "/Name", JSON: `"planted\u007fline"`})
		},
		"a certificate holding a NUL": func(p *fixtures.Plant) {
			p.Values = append(p.Values, fixtures.Value{Class: identity.Cert, Value: "-----BEGIN CERTIFICATE-----\n\x00"})
		},
		"a value that lands nowhere": func(p *fixtures.Plant) {
			p.Values = append(p.Values, fixtures.Value{Class: identity.Serial, Value: "S-NOWHERE-0001"})
		},
		"a value a fixed header name holds": func(p *fixtures.Plant) {
			placed(p, fixtures.Value{Class: identity.Name, Value: "Control"})
		},
		"a value the builder's fixed headers hold": func(p *fixtures.Plant) {
			p.Values = append(p.Values, fixtures.Value{Class: identity.Name, Value: "no-store"})
			p.Edits = append(p.Edits, fixtures.Set{Path: chassis, Pointer: "/Name", JSON: `"no-store"`})
		},
		"a value a scripted path holds": func(p *fixtures.Plant) {
			p.Values = append(p.Values, fixtures.Value{Class: identity.Name, Value: "Partial"})
			p.Edits = append(p.Edits, fixtures.Set{Path: chassis, Pointer: "/Name", JSON: `"Partial"`})
		},
		"a value a dead session's body holds": func(p *fixtures.Plant) {
			p.Values = append(p.Values, fixtures.Value{Class: identity.Freetext, Value: "requested resource was not found"})
			p.Edits = append(p.Edits, fixtures.Set{Path: chassis, Pointer: "/Name", JSON: `"requested resource was not found"`})
		},
		"an edit that is nil": func(p *fixtures.Plant) { p.Edits = append(p.Edits, nil) },
		"an edit that points to a set": func(p *fixtures.Plant) {
			p.Edits = append(p.Edits, &fixtures.Set{Path: chassis, Pointer: "/Name", JSON: `"x"`})
		},
		"an add whose pointer does not resolve": func(p *fixtures.Plant) {
			p.Edits = append(p.Edits, fixtures.Add{Path: chassis, Pointer: "/NoSuchMember", Member: "x", JSON: "1"})
		},
		"an add whose member name is not valid UTF-8": func(p *fixtures.Plant) {
			p.Edits = append(p.Edits, fixtures.Add{Path: chassis, Member: "\xff", JSON: "1"})
		},
		"a set whose text is not valid UTF-8": func(p *fixtures.Plant) {
			p.Edits = append(p.Edits, fixtures.Set{Path: chassis, Pointer: "/Name", JSON: "\"\xff\""})
		},
		"a header edit named content-length": func(p *fixtures.Plant) {
			p.Edits = append(p.Edits, fixtures.Header{Path: chassis, Name: "content-length", Values: []string{"1"}})
		},
		"a header value that is not valid UTF-8": func(p *fixtures.Plant) {
			p.Edits = append(p.Edits, fixtures.Header{Path: chassis, Name: "X-Planted", Values: []string{"\xff"}})
		},
	} {
		t.Run("refuses "+name, func(t *testing.T) {
			plant := fixtures.Default()
			spoil(plant)
			refused(t, mockup, plant)
		})
	}
	for name, h := range map[string]fixtures.Header{
		"an empty name":            {Name: "", Values: []string{"v"}},
		"a name with a space":      {Name: "X Planted", Values: []string{"v"}},
		"a name with a colon":      {Name: "X:Planted", Values: []string{"v"}},
		"a name that is not ASCII": {Name: "X-Pl\u00e4nted", Values: []string{"v"}},
		"a name with a line feed":  {Name: "X\nPlanted", Values: []string{"v"}},
		"a value with a line feed": {Name: "X-Planted", Values: []string{"ok", "a\nb"}},
		// A client reading the header drops the whitespace around its value, so no form could hold it as given.
		"a value with a leading space": {Name: "X-Planted", Values: []string{"ok", " v"}},
		"a value with a trailing tab":  {Name: "X-Planted", Values: []string{"v\t"}},
		"a value of whitespace alone":  {Name: "X-Planted", Values: []string{" "}},
	} {
		t.Run("refuses a header edit with "+name, func(t *testing.T) {
			h.Path = chassis
			refused(t, mockup, &fixtures.Plant{Edits: []fixtures.Edit{h}})
		})
	}
	t.Run("builds a header value with whitespace inside it, or empty", func(t *testing.T) {
		h := fixtures.Header{Path: chassis, Name: "X-Planted", Values: []string{"a \tb", ""}}
		for _, form := range forms {
			plantedBuildOf(t, mockup, form, &fixtures.Plant{Edits: []fixtures.Edit{h}})
		}
	})
	t.Run("refuses a header name that is no token as given or as substituted", func(t *testing.T) {
		dir := copyMockup(t, filepath.Join(t.TempDir(), "names"))
		addResource(t, dir, "Names", `{"A": "AliasOne", "B": "Alias Two"}`)
		reachable(t, dir, "Names")
		const names = "/redfish/v1/Names"
		values := []fixtures.Value{
			{Class: identity.Name, Value: "planted one", Replaces: []string{"AliasOne"}},
			{Class: identity.Name, Value: "PlantedTwo", Replaces: []string{"Alias Two"}},
		}
		named := func(name string) *fixtures.Plant {
			header := fixtures.Header{Path: names, Name: name, Values: []string{"v"}}
			return &fixtures.Plant{Values: values, Edits: []fixtures.Edit{header}}
		}
		refused(t, dir, named("X!AliasOne"))
		refused(t, dir, named("X!Alias Two"))
		plantedBuildOf(t, dir, fixtures.CrawlDir, named("X!Other"))
	})
	t.Run("refuses an array step past the end, with a sign or a leading zero, or not a number", func(t *testing.T) {
		dir := copyMockup(t, filepath.Join(t.TempDir(), "arrays"))
		addResource(t, dir, "Arrays", `{"L": [10, 20, 30]}`)
		reachable(t, dir, "Arrays")
		for _, pointer := range []string{"/L/3", "/L/01", "/L/+1", "/L/-1", "/L/x", "L/1"} {
			refused(t, dir, &fixtures.Plant{
				Values: []fixtures.Value{{Class: identity.Serial, Value: "S-ARRAY-1"}},
				Edits: []fixtures.Edit{
					fixtures.Set{Path: "/redfish/v1/Arrays", Pointer: "/L/2", JSON: `"S-ARRAY-1"`},
					fixtures.Set{Path: "/redfish/v1/Arrays", Pointer: pointer, JSON: "0"},
				},
			})
		}
	})
	t.Run("refuses two resources renamed onto one path", func(t *testing.T) {
		dir := copyMockup(t, filepath.Join(t.TempDir(), "collide"))
		addResource(t, dir, "AliasOne", `{"Name": "one"}`)
		reachable(t, dir, "AliasOne")
		addResource(t, dir, "AliasTwo", `{"Name": "two"}`)
		reachable(t, dir, "AliasTwo")
		refused(t, dir, &fixtures.Plant{Values: []fixtures.Value{twin}})
	})
	t.Run("refuses a notation the mockup holds behind an escape", func(t *testing.T) {
		dir := copyMockup(t, filepath.Join(t.TempDir(), "hidden"))
		addResource(t, dir, "Hidden", `{"H": "PL\u0041NTED-9"}`)
		reachable(t, dir, "Hidden")
		refused(t, dir, &fixtures.Plant{
			Values: []fixtures.Value{{Class: identity.Serial, Value: "PLANTED-9"}},
			Edits:  []fixtures.Edit{fixtures.Set{Path: chassis, Pointer: "/Name", JSON: `"PLANTED-9"`}},
		})
	})
	t.Run("refuses an add whose member the body repeats", func(t *testing.T) {
		dir := copyMockup(t, filepath.Join(t.TempDir(), "repeated"))
		addResource(t, dir, "Repeated", `{"Name": "one", "Name": "two"}`)
		reachable(t, dir, "Repeated")
		refused(t, dir, &fixtures.Plant{Edits: []fixtures.Edit{
			fixtures.Add{Path: "/redfish/v1/Repeated", Member: "Name", JSON: "1"},
		}})
	})
	t.Run("a refused original is named in the refusal", func(t *testing.T) {
		plant := &fixtures.Plant{Values: []fixtures.Value{
			{Class: identity.Serial, Value: "S-PLANTED-0001", Replaces: []string{"437XR1138R2", "\xff"}},
		}}
		_, err := fixtures.Build(mockup, filepath.Join(t.TempDir(), "out"), fixtures.CrawlDir, 1, now, plant)
		if err == nil || !strings.Contains(err.Error(), "original") || !strings.Contains(err.Error(), "S-PLANTED-0001") {
			t.Errorf("Build = %v; want a refusal naming the original and its value", err)
		}
	})
	t.Run("refuses a notation the mockup holds only in a path", func(t *testing.T) {
		dir := copyMockup(t, filepath.Join(t.TempDir(), "paths"))
		addResource(t, dir, "PathOnly", `{"Name": "named by its path alone"}`)
		reachable(t, dir, "PathOnly")
		refused(t, dir, &fixtures.Plant{Values: []fixtures.Value{{Class: identity.Name, Value: "PathOnly"}}})
	})
	t.Run("a freetext or secret value may hold other values", func(t *testing.T) {
		for _, v := range []fixtures.Value{
			{Class: identity.Freetext, Value: "note for plantedbmc"},
			{Class: identity.Secret, Value: "planted-operator:pw"},
		} {
			plant := fixtures.Default()
			plant.Values = append(plant.Values, v)
			plant.Edits = append(plant.Edits, fixtures.Set{Path: chassis, Pointer: "/Name", JSON: strconv.Quote(v.Value)})
			if _, err := fixtures.Build(mockup, filepath.Join(t.TempDir(), "out"), fixtures.CrawlDir, 1, now, plant); err != nil {
				t.Errorf("%s %q: %v", v.Class, v.Value, err)
			}
		}
	})
	t.Run("edits into a dead session's body are accepted", func(t *testing.T) {
		plant := fixtures.Default()
		plant.Edits = append(plant.Edits,
			fixtures.Set{Path: gone, Pointer: "/Name", JSON: `"x"`}, fixtures.Add{Path: gone, Member: "New", JSON: "1"})
		for _, form := range forms {
			plantedBuild(t, form, plant)
		}
	})
}
