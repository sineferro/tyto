// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"bufio"
	"bytes"
	"compress/flate"
	"compress/gzip"
	"compress/zlib"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/internal/marker"
)

// rulesDir holds the shipped rule files and the data files both tools load; the tests leave the package
// directory, so it is made absolute first.
var rulesDir = "../../internal/rules"

// The checksums the shipped data files are pinned to, each the SHA-256 of the whole file. They are set when the
// files are written, and an empty one fails.
const (
	publicDocumentsSHA256 = "d73d4f54a2373f43cf60e798c0feed79a1386331624097c02a3c2a2f32d71f48"
	publicHostsSHA256     = "4f64f305014881e1c65b08026cb87e388f8b1d4065cfc9f39366940b10a7abea"
	emailNamespacesSHA256 = "ce790b08a41eaecaec11a3ac2b881ced3bafe3d1dcf54151a209ea6147f36fe1"
)

// markedHex says whether p is a marked hex pseudonym of o: o's length and separators, hex digits in o's case,
// 5a5a5a5a first, and not o.
func markedHex(o, p string) bool {
	return p != o && sameHex(o, p) && strings.HasPrefix(strings.ToLower(p), "5a5a5a5a")
}

// imageExt is an image's file extension: a dot and at most five letters and digits ending its last path segment.
var imageExt = regexp.MustCompile(`\.[A-Za-z0-9]{1,5}$`)

// imageForm says whether p is an image pseudonym of o: o's shape, its separators and file extension, and every
// segment and stem drawn anew.
func imageForm(o, p string) bool {
	ext := imageExt.FindString(o[strings.LastIndexByte(o, '/')+1:])
	if p == o || !sameShape(o, p) || !strings.HasSuffix(p, ext) {
		return false
	}
	for i := range len(o) {
		if strings.IndexByte("/.-_", o[i]) >= 0 && p[i] != o[i] {
			return false
		}
	}
	split := func(r rune) bool { return strings.ContainsRune("/.-_", r) }
	pp := strings.FieldsFunc(strings.TrimSuffix(p, ext), split)
	for i, part := range strings.FieldsFunc(strings.TrimSuffix(o, ext), split) {
		if len(part) > 2 && i < len(pp) && strings.EqualFold(pp[i], part) {
			return false
		}
	}
	return true
}

// inReserved6 says whether s is an IPv6 address in the pseudonym range.
func inReserved6(s string) bool {
	a, err := netip.ParseAddr(s)
	return err == nil && a.Is6() && netip.MustParsePrefix("2001:db8::/33").Contains(a)
}

// reply is one response of a capture made by hand.
type reply struct {
	url     string
	status  int
	headers [][2]string
	body    string
}

func okJSON(url, body string) reply {
	return reply{url, http.StatusOK, [][2]string{{"Content-Type", "application/json"}}, body}
}

func page(url string, status int, media, body string) reply {
	return reply{url, status, [][2]string{{"Content-Type", media}}, body}
}

// handmade writes a capture directory of the replies, one request each, every response with its
// Content-Length, then the links.
func handmade(t *testing.T, rs []reply, links ...capdir.Link) string {
	t.Helper()
	return handmadeCoded(t, nil, rs, links...)
}

// handmadeCoded is handmade with each body at a URL codings names written as decoded from that coding.
func handmadeCoded(t *testing.T, codings map[string]string, rs []reply, links ...capdir.Link) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "capture")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	c := capdir.Capture{Tool: marker.Fixtures.Name(), Start: now, End: now, Target: "https://bmc.small.example",
		Role: "bmc", Logout: "none", Pass2: "none", Stop: "complete"}
	w, err := capdir.Create(dir, marker.Fixtures, c)
	if err != nil {
		t.Fatal(err)
	}
	for i, r := range rs {
		headers := append(slices.Clone(r.headers), [2]string{"Content-Length", strconv.Itoa(len(r.body))})
		req := capdir.Request{Seq: i + 1, Phase: "crawl", Method: "GET", URL: r.url, Status: r.status,
			Reason: http.StatusText(r.status), ReqHeaders: [][2]string{}, RespHeaders: headers}
		if req.Body, err = w.Body(req.Seq, headers, strings.NewReader(r.body)); err != nil {
			t.Fatal(err)
		}
		req.Body.Coding = codings[r.url]
		if err := w.Add(req); err != nil {
			t.Fatal(err)
		}
	}
	for _, l := range links {
		if err := w.AddLink(l); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(c); err != nil {
		t.Fatal(err)
	}
	return dir
}

func fetched(from, pointer, raw string) capdir.Link {
	return capdir.Link{From: from, Pointer: pointer, Raw: raw, Key: raw, Action: "fetched"}
}

// withMap sanitizes in with the identity map emitted, and reads the map back.
func withMap(t *testing.T, in string, extra ...string) (string, ran, []mapLine) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "map")
	out, r := sanitized(t, in, testKey, append([]string{"--emit-map", dir}, extra...)...)
	_, lines := identityMapOf(t, dir)
	return out, r, lines
}

// mapEntry is the map's line of class and original.
func mapEntry(lines []mapLine, class, original string) (mapLine, bool) {
	i := slices.IndexFunc(lines, func(l mapLine) bool { return l.Class == class && l.Original == original })
	if i < 0 {
		return mapLine{}, false
	}
	return lines[i], true
}

// holdsOriginal says whether a map line's original holds v, case aside.
func holdsOriginal(lines []mapLine, v string) bool {
	return slices.ContainsFunc(lines, func(l mapLine) bool {
		return strings.Contains(strings.ToLower(l.Original), strings.ToLower(v))
	})
}

// lineAt is the first line for url with a body, or -1.
func lineAt(d *capdir.Dir, url string) int {
	return slices.IndexFunc(d.Requests, func(r capdir.Request) bool { return r.URL == url && r.Body != nil })
}

// outside are the findings outside file.
func outside(r wantReport, file string) []reportFinding {
	return slices.DeleteFunc(slices.Clone(r.Findings), func(f reportFinding) bool { return f.File == file })
}

// sameBodies holds each body of urls in out byte for byte as in in.
func sameBodies(t *testing.T, in, out string, urls ...string) {
	t.Helper()
	for _, u := range urls {
		if g, w := bodyFor(t, out, u), bodyFor(t, in, u); !bytes.Equal(g, w) {
			t.Errorf("%s became %s, want it unchanged", u, g)
		}
	}
}

// shippedLines reads a shipped data file: its SHA-256, and its lines that are not blank or comments.
func shippedLines(t *testing.T, name string) (string, []string) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(rulesDir, "files", name))
	if err != nil {
		t.Errorf("the shipped %s cannot be read: %v", name, err)
		return "", nil
	}
	s := sha256.Sum256(data)
	var lines []string
	sc := bufio.NewScanner(bytes.NewReader(data))
	for sc.Scan() {
		if l := sc.Text(); l != "" && !strings.HasPrefix(l, "#") {
			lines = append(lines, l)
		}
	}
	return hex.EncodeToString(s[:]), lines
}

// shippedPinned holds a shipped data file to its pinned checksum, its entries sorted, apart and lower-case.
func shippedPinned(t *testing.T, name, want string) []string {
	t.Helper()
	got, lines := shippedLines(t, name)
	if want == "" || got != want {
		t.Errorf("%s hashes to %q; want the pinned %q (none is pinned until the file is written)", name, got, want)
	}
	for i, l := range lines {
		if l != strings.ToLower(l) || i > 0 && l <= lines[i-1] {
			t.Errorf("%s: entry %d is not lower-case, sorted and apart", name, i)
		}
	}
	return lines
}

// namesOf are every member name of a JSON text, nested ones included, in document order.
func namesOf(t *testing.T, body []byte) []string {
	t.Helper()
	var out []string
	var walk func(any)
	walk = func(v any) {
		switch x := v.(type) {
		case map[string]any:
			for _, k := range slices.Sorted(maps.Keys(x)) {
				out = append(out, k)
				walk(x[k])
			}
		case []any:
			for _, e := range x {
				walk(e)
			}
		}
	}
	walk(decoded(t, body))
	return out
}

const (
	inventory = "/redfish/v1/UpdateService/FirmwareInventory"
	logEntry  = "/redfish/v1/Managers/1/LogServices/Log/Entries/1"
	manager   = "/redfish/v1/Managers/1"
)

func logBody(message string, args ...string) string {
	q := make([]string, len(args))
	for i, a := range args {
		q[i] = quoted(a)
	}
	return `{"@odata.type": "#LogEntry.v1_0_0.LogEntry", "Message": ` + quoted(message) + `, "MessageArgs": [` +
		strings.Join(q, ", ") + `]}`
}

func inventoryBody(url, id string) string {
	return `{"@odata.id": ` + quoted(url) + `, "@odata.type": "#SoftwareInventory.v1_15_0.SoftwareInventory", "Id": ` +
		quoted(id) + `}`
}

// accountSecurity is a DMTF registry of the pinned release, copied unmodified, whose example messages hold an
// address the scan would report.
var accountSecurity = "../../testing/testdata/dmtf/registries/AccountSecurity.1.0.2.json"

// shippedDocument holds the shipped list of public documents wired into both tools: a listed registry, served
// where registries are, coded or not, is not scanned; one byte changed, or an original swept in it, and it is.
func shippedDocument(t *testing.T) {
	t.Run("a document on the shipped list is not scanned; changed, or swept, it is", func(t *testing.T) {
		doc := string(readFile(t, accountSecurity))
		const at = "/redfish/v1/Registries/AccountSecurity.1.0.2.json"
		run := func(rs ...reply) (string, wantReport, ran, ran) {
			t.Helper()
			out, r := sanitized(t, handmade(t, rs), testKey)
			return out, reportOf(t, out), r, runVerify(t, "--in", out)
		}
		for name, rs := range map[string][]reply{
			"as served":                     {okJSON(at, doc)},
			"where a BMC serves registries": {okJSON("/registries/AccountSecurity.1.0.2.json", doc)},
			"gzip-coded":                    {encodedReply(at, "gzip", gzipped(t, []byte(doc), ""))},
		} {
			out, report, r, v := run(rs...)
			if len(report.Findings) > 0 || r.code != 0 || v.code != 0 {
				t.Errorf("%s: sanitize %d with %+v, verify %d; want the listed document unscanned by both", name,
					r.code, report.Findings, v.code)
			}
			if !bytes.Equal(bodyFor(t, out, rs[0].url), []byte(rs[0].body)) {
				t.Errorf("%s: the listed document changed", name)
			}
		}
		_, changed, r, v := run(okJSON(at, strings.Replace(doc, "DMTF", "DMTG", 1)))
		if len(changed.Findings) == 0 || r.code != 1 || v.code != 1 {
			t.Errorf("one byte changed: sanitize %d with %+v, verify %d; want it scanned by both", r.code, changed.Findings,
				v.code)
		}
		// The registry's name is a collected serial here, so the sweep changes its bytes: the output is no listed one.
		_, swept, r, v := run(okJSON(sys, classify("SerialNumber", "AccountSecurity")), okJSON(at, doc))
		if len(swept.Findings) == 0 || r.code != 1 || v.code != 1 {
			t.Errorf("an original swept in it: sanitize %d with %+v, verify %d; want it scanned", r.code, swept.Findings, v.code)
		}
	})
}

func TestCleanCaptures(t *testing.T) {
	t.Run("T-SAN-225", func(t *testing.T) {
		markedCase(t)
		ruleForm(t)
		fullNetworks(t)
		// Each position holds values of its own, so each place's collection shows: an OEM string, an inventory Id
		// and URL, a kept log Message and its MessageArgs.
		set := func(n string) [][2]string {
			return [][2]string{{"ip", "203.0.113.2" + n}, {"ip", "2001:db8:8000::e" + n}, {"mac", "0E:11:22:33:22:5" + n},
				{"uuid", "7c2e9a41-3b5d-4e6f-8a1b-2c3d4e5f225" + n}, {"serial", "9e3779b97f4a7c15f39cc0605cedc22" + n}}
		}
		oem, inv, msg, args := set("1"), set("2"), set("3"), append(set("4"), [2]string{"serial",
			"9E3779B97F4A7C15F39CC0605CEDC22A"})
		second := []string{"203.0.113.96", "2001:db8:8000::f6", "0E:11:22:33:22:56", "7c2e9a41-3b5d-4e6f-8a1b-2c3d4e5f2256",
			"9e3779b97f4a7c15f39cc0605cedc226"}
		valuesOf := func(set [][2]string) []string {
			var out []string
			for _, v := range set {
				out = append(out, v[1])
			}
			return out
		}
		joined := func(set [][2]string) string { return strings.Join(valuesOf(set), " ") }
		rs := []reply{
			okJSON(sys, `{"@odata.type": "#ComputerSystem.v1_29_0.ComputerSystem", "Oem": {"Rv": {"Note": "seen `+
				joined(oem)+`"}}}`),
			okJSON(logEntry, logBody("from "+joined(msg), valuesOf(args)...)),
		}
		var members []string
		var links []capdir.Link
		for i, v := range valuesOf(inv) {
			u := inventory + "/" + v
			members = append(members, `{"@odata.id": `+quoted(u)+`}`)
			links = append(links, fetched(inventory, fmt.Sprintf("/Members/%d/@odata.id", i), u))
		}
		rs = append(rs, okJSON(inventory, `{"Members": [`+strings.Join(members, ", ")+`]}`))
		for _, v := range valuesOf(inv) {
			rs = append(rs, okJSON(inventory+"/"+v, inventoryBody(inventory+"/"+v, v)))
		}
		doc := jsonText(t, map[string][]string{residueArray: second})
		rs = append(rs, okJSON(shapeSchema, doc))
		in := handmade(t, rs, links...)
		out, r, lines := withMap(t, in, "--keep-logs")
		d := openCapture(t, out)
		pseudo := map[string]string{}
		var all []string
		for _, v := range slices.Concat(oem, inv, msg, args) {
			all = append(all, v[1])
			l, ok := mapEntry(lines, v[0], v[1])
			p := l.Pseudonym
			var form bool
			switch v[0] {
			case "ip":
				form = inReserved(p) || inReserved6(p)
			case "mac":
				form = isMacPseudonym(v[1], p)
			default:
				form = markedHex(v[1], p)
			}
			if !ok || !form {
				t.Errorf("%s is not collected as %s with a pseudonym of its marked form: %+v", v[1], v[0], l)
			}
			pseudo[v[1]] = p
		}
		swap := func(s string) string {
			for o, p := range pseudo {
				s = strings.ReplaceAll(s, o, p)
			}
			return s
		}
		if g := stringAt(t, decoded(t, bodyFor(t, out, sys)), "/Oem/Rv/Note"); g != swap("seen "+joined(oem)) {
			t.Errorf("the OEM string became %q", g)
		}
		entry := decoded(t, bodyFor(t, out, logEntry))
		if g := stringAt(t, entry, "/Message"); g != swap("from "+joined(msg)) {
			t.Errorf("the kept log message became %q", g)
		}
		for i, v := range valuesOf(args) {
			if g := stringAt(t, entry, "/MessageArgs/"+strconv.Itoa(i)); g != pseudo[v] {
				t.Errorf("the kept log argument %d became %q, want %q", i, g, pseudo[v])
			}
		}
		for i, v := range valuesOf(inv) {
			u := inventory + "/" + pseudo[v]
			if k := lineAt(d, u); k < 0 || stringAt(t, bodyAt(t, d, k), "/Id") != pseudo[v] ||
				stringAt(t, bodyAt(t, d, k), "/@odata.id") != u {
				t.Errorf("the inventory member of %s: no line for %s with its Id and URL the one pseudonym", v, u)
			}
			if i >= len(d.Links) || d.Links[i].Raw != u || d.Links[i].Key != u {
				t.Errorf("links.jsonl %+v; want link %d to name %s", d.Links, i, u)
			}
		}
		if bad := unresolved(t, d); len(bad) > 0 {
			t.Errorf("links that no longer resolve: %v", bad)
		}
		if left := remaining(t, out, r, all...); len(left) > 0 {
			t.Errorf("%q remain in the output, its report or what the run printed", left)
		}
		schema := fileOf(t, out, shapeSchema)
		report := reportOf(t, out)
		if f := outside(report, schema); len(f) > 0 {
			t.Errorf("findings for the collected values: %+v", f)
		}
		sameBodies(t, in, out, shapeSchema)
		for i, v := range second {
			if holdsOriginal(lines, v) {
				t.Errorf("%s, only in a verbatim document, was collected", v)
			}
			f := placesIn(report, schema, "/MessageArgs/"+strconv.Itoa(i))
			if len(f) != 1 || f[0].Kind != "scan" {
				t.Errorf("%s in the verbatim document: %+v; want one scan finding", v, f)
			}
		}
		if r.code != 1 {
			t.Errorf("exited %d, want 1 for the verbatim document's findings", r.code)
		}
	})

	t.Run("T-SAN-226", func(t *testing.T) {
		gluedGUID(t)
		guidBoundary(t)
		const (
			hw    = "9C1E5A37-2B4D-4F68-8A0B-3C5D7E9F2261"
			media = "9C1E5A37-2B4D-4F68-8A0B-3C5D7E9F2262"
			msg   = "9C1E5A37-2B4D-4F68-8A0B-3C5D7E9F2263"
			disk  = "9C1E5A37-2B4D-4F68-8A0B-3C5D7E9F2264"
			glued = "9C1E5A37-2B4D-4F68-8A0B-3C5D7E9F2265"
			bare  = "9C1E5A37-2B4D-4F68-8A0B-3C5D7E9F2266"
			ruled = "9C1E5A37-2B4D-4F68-8A0B-3C5D7E9F2267"
			own   = "9C1E5A37-2B4D-4F68-8A0B-3C5D7E9F2268"
			later = "9C1E5A37-2B4D-4F68-8A0B-3C5D7E9F2269"
			after = "9C1E5A37-2B4D-4F68-8A0B-3C5D7E9F226A"
			hexed = "9C1E5A372B4D4F688A0B3C5D7E9F226B"
			mac   = "0E:11:22:33:22:6C"
			opt   = "/redfish/v1/Systems/1/BootOptions/0001"
			bios  = "/redfish/v1/Systems/1/Bios"
		)
		path := "PciRoot(0x0)/Pci(0x1,0x0)/VenHw(" + hw + ")/VenMedia(" + media + ")/VenMsg(" + msg + ",0x1)"
		order := "Boot0001 VenHw(" + hw + ") VenMedia(" + media + ",0x2) VenMsg(" + msg + ")"
		negative := "HD(1,GPT," + disk + ",0x800,0x100000) VenHwX(" + glued + ") VenHw " + bare + " VenHw(" + ruled + ")"
		// Only a vendor node's own first argument is exempt, and only a GUID there: a second GUID in its arguments,
		// a GUID after it, and a hex run or MAC as its argument are collected.
		nodes := "VenHw(" + own + "," + later + ")/HD(1,GPT," + after + ",0x800) VenHw(" + hexed + ") VenMedia(" + mac + ")"
		in := small(t, nil,
			jsonAt(opt, classify("@odata.type", "#BootOption.v1_0_0.BootOption", "UefiDevicePath", path)),
			jsonAt(bios, `{"@odata.type": "#Bios.v1_0_0.Bios", "Oem": {"Rv": {"BootOrder": "`+order+`"}}}`),
			jsonAt(sys, classify("UUID", ruled)),
			jsonAt(sys+"/Rv", `{"Oem": {"Rv": {"Order": "`+negative+`", "Nodes": "`+nodes+`"}}}`))
		out, r, lines := withMap(t, in)
		sameBodies(t, in, out, opt, bios)
		for _, g := range []string{hw, media, msg} {
			if holdsOriginal(lines, g) {
				t.Errorf("the vendor GUID %s was collected", g)
			}
		}
		if f := reportOf(t, out).Findings; len(f) > 0 || r.code != 0 {
			t.Errorf("exited %d with findings %+v; want the vendor GUIDs unreported and the rest collected", r.code, f)
		}
		got := stringAt(t, decoded(t, bodyFor(t, out, sys+"/Rv")), "/Oem/Rv/Order")
		for _, g := range []string{disk, glued, bare, ruled} {
			l, ok := mapEntry(lines, "uuid", g)
			if !ok || !markedHex(g, l.Pseudonym) || !strings.Contains(got, l.Pseudonym) {
				t.Errorf("%s outside a vendor node: %+v, the string %q; want it collected and replaced", g, l, got)
			}
		}
		if left := remaining(t, out, r, disk, glued, bare, ruled, later, after, hexed, mac); len(left) > 0 {
			t.Errorf("%q remain", left)
		}
		if g := stringAt(t, decoded(t, bodyFor(t, out, sys+"/Rv")), "/Oem/Rv/Nodes"); !strings.HasPrefix(g, "VenHw("+own+",") ||
			holdsOriginal(lines, own) {
			t.Errorf("the nodes became %q; want the node's own first GUID kept, not collected", g)
		}
	})

	t.Run("T-SAN-227", func(t *testing.T) {
		upperMail(t)
		invalidMail(t)
		// A domain is read case aside.
		names := []string{"curve25519-sha256@libssh.org", "chacha20-poly1305@openssh.com", "ssh-ed25519-cert-v01@openssh.com",
			"hmac-sha2-256-etm@OpenSSH.com"}
		others := []string{"ops@rv-ssh.example", "kex@sub.openssh.com", "kex@notopenssh.com", "kex@openssh.com.example",
			"kex@libssh.org.rv.example"}
		list := jsonText(t, map[string]any{"Oem": map[string]any{"Rv": map[string]any{"KexAlgorithms": names}}})
		args := jsonText(t, map[string][]string{residueArray: others})
		const schemaOther = "/redfish/v1/Schemas/RvSshOther.v1_0_0.json"
		in := small(t, nil, jsonAt(sys, list), jsonAt(shapeSchema, list), jsonAt(sys+"/Other", args),
			jsonAt(schemaOther, args))
		out, _ := sanitized(t, in, testKey)
		report := reportOf(t, out)
		sameBodies(t, in, out, sys, shapeSchema)
		for _, u := range []string{sys, shapeSchema} {
			if f := placesIn(report, fileOf(t, out, u), "/Oem/Rv/KexAlgorithms/0"); len(f) > 0 {
				t.Errorf("%s: %+v", u, f)
			}
			if findingIn(report, fileOf(t, out, u), func(reportFinding) bool { return true }) {
				t.Errorf("%s, holding SSH algorithm names, has a finding: %+v", u, report.Findings)
			}
		}
		for _, u := range []string{sys + "/Other", schemaOther} {
			for i, v := range others {
				f := placesIn(report, fileOf(t, out, u), "/MessageArgs/"+strconv.Itoa(i))
				if len(f) != 1 || f[0].Matcher != "email" {
					t.Errorf("%s: %s gave %+v; want one email finding", u, v, f)
				}
			}
		}
		_, got := shippedLines(t, "email-namespaces.txt")
		if !slices.Equal(got, []string{"dell.com", "libssh.org", "openssh.com", "redhat.com"}) {
			t.Errorf("the shipped e-mail namespaces are %q; want the four exact domains", got)
		}
	})

	t.Run("T-SAN-228", func(t *testing.T) {
		for _, l := range shippedPinned(t, "public-documents.txt", publicDocumentsSHA256) {
			if !regexp.MustCompile(`^[0-9a-f]{64}$`).MatchString(l) {
				t.Errorf("an entry of the pinned public documents is no SHA-256 in hex: %d bytes", len(l))
			}
		}
		shippedDocument(t)
		runHooks(t, "pinned documents")
	})

	t.Run("T-SAN-229", func(t *testing.T) {
		pageLength(t)
		const serial = "RVSER22901"
		head, tail := "<html><body>unit "+serial+" mail ops@rv-err.example", "</body></html>\n"
		html := head + strings.Repeat(" ", 4096-len(head)-len(tail)) + tail
		plain := "unit " + serial + " down, mail ops@rv-err.example\n"
		filler := func(n int) string { return strings.Repeat("x", n) }
		// The status bounds, 400 and 599, are error pages; 302, 399 and 600 are not, nor a type that is no text/*. A
		// coded page is sized by what it decodes to.
		coded := func(url, text string) reply {
			return reply{url, 404, [][2]string{{"Content-Type", "text/html"}, {"Content-Encoding", "gzip"}},
				string(gzipped(t, []byte(text), ""))}
		}
		in := handmade(t, []reply{okJSON(sys, classify("SerialNumber", serial)),
			page(sys+"/404", 404, "text/html", html), page(sys+"/503", 503, "text/plain; charset=utf-8", plain),
			page(sys+"/400", 400, "text/plain", plain), page(sys+"/599", 599, "text/plain", plain),
			coded(sys+"/gz", plain),
			page(sys+"/big", 404, "text/html", filler(4097)), page(sys+"/ok", 200, "text/html", filler(100)),
			page(sys+"/bin", 404, "application/octet-stream", filler(100)), page(sys+"/302", 302, "text/html", filler(100)),
			page(sys+"/399", 399, "text/html", filler(100)), page(sys+"/600", 600, "text/html", filler(100)),
			page(sys+"/apptext", 404, "application/text", filler(100)), coded(sys+"/gzbig", filler(5000))})
		out, _ := sanitized(t, in, testKey)
		d, report := openCapture(t, out), reportOf(t, out)
		pseudo := stringAt(t, decoded(t, bodyFor(t, out, sys)), "/SerialNumber")
		notJSON := func(f reportFinding) bool { return f.Kind == "notice" && f.Matcher == "not-json" }
		for u, text := range map[string]string{sys + "/404": html, sys + "/503": plain, sys + "/400": plain,
			sys + "/599": plain, sys + "/gz": plain} {
			i := lineOf(t, d, u)
			req, got := d.Requests[i], bodyOf(t, d, i)
			if u == sys+"/gz" {
				trueLine(t, d, i)
				var err error
				if got, err = gunzipped(got); err != nil {
					t.Fatalf("the coded page does not decode: %v", err)
				}
				req.Body.Len, req.Body.SHA256 = len(got), sum(string(got))
				req.RespHeaders = [][2]string{{"Content-Length", strconv.Itoa(len(got))}}
			}
			file := req.Body.File
			if findingIn(report, file, notJSON) {
				t.Errorf("%s, a small error page, has a not-json notice", u)
			}
			if string(got) != strings.ReplaceAll(text, serial, pseudo) || pseudo == serial {
				t.Errorf("%s became %q; want the serial replaced", u, got)
			}
			if !findingIn(report, file, func(f reportFinding) bool { return f.Kind == "scan" && f.Matcher == "email" }) {
				t.Errorf("%s: the e-mail is not reported: %+v", u, report.Findings)
			}
			if req.Body.Len != len(got) || req.Body.SHA256 != sum(string(got)) ||
				!slices.Equal(header(req.RespHeaders, "Content-Length"), []string{strconv.Itoa(len(got))}) {
				t.Errorf("%s: length, hash and Content-Length %+v %v do not match the new bytes", u, req.Body,
					header(req.RespHeaders, "Content-Length"))
			}
		}
		for _, u := range []string{sys + "/big", sys + "/ok", sys + "/bin", sys + "/302", sys + "/399", sys + "/600",
			sys + "/apptext", sys + "/gzbig"} {
			if !findingIn(report, fileOf(t, out, u), notJSON) {
				t.Errorf("%s has no not-json notice", u)
			}
		}
		if report.Counts.ErrorPages != 5 {
			t.Errorf("counts.errorPages is %d, want the five small error pages", report.Counts.ErrorPages)
		}
	})

	t.Run("T-SAN-230", func(t *testing.T) {
		clearedGuards(t)
		const (
			fw      = "4.10.25.30"
			near    = "4.10.25.31"
			bios    = "2.99.1.6"
			msgTail = "5.2.0.4"
			attrVer = "1.3.0.2"
			msgReg  = "/redfish/v1/Registries/RvMsg." + msgTail + ".json"
			attrReg = "/redfish/v1/Registries/RvAttr.json"
		)
		// Three version values, one for each position: an inventory Id and URL, a kept log Message, an OEM string.
		const invFw, oemFw = "4.10.25.32", "4.10.25.33"
		versions := func(extra ...reply) []reply {
			return append([]reply{okJSON(manager, classify("FirmwareVersion", fw)),
				okJSON(sys, classify("BiosVersion", bios+" (build 7)")),
				okJSON(inventory+"/BMC", `{"@odata.type": "#SoftwareInventory.v1_15_0.SoftwareInventory", "Version": "`+
					invFw+`"}`),
				okJSON(sys+"/RvVer", `{"Oem": {"Rv": {"RvVersion": "`+oemFw+`"}}}`)}, extra...)
		}
		at := func(inv, msg, oem string) []reply {
			u := inventory + "/" + inv
			return []reply{okJSON(u, inventoryBody(u, inv)), okJSON(logEntry, logBody("updated to "+msg)),
				okJSON(sys+"/Rv", `{"Oem": {"Rv": {"Note": "fw `+oem+`"}}}`)}
		}
		rs := versions(at(fw, invFw, oemFw)...)
		rs = append(rs, okJSON(shapeSchema, `{"MessageArgs": ["`+fw+`"]}`),
			okJSON(msgReg, `{"@odata.type": "#MessageRegistry.v1_4_0.MessageRegistry", "Id": "RvMsg.`+msgTail+`"}`),
			okJSON(attrReg, `{"@odata.type": "#AttributeRegistry.v1_3_0.AttributeRegistry", "Id": "RvAttr",`+
				` "RegistryVersion": "`+attrVer+`"}`),
			okJSON(sys+"/Rv2", `{"Oem": {"Rv": {"Bios": "bios `+bios+` ready", "Registries": "`+msgTail+` and `+attrVer+`"}}}`))
		in := handmade(t, rs)
		out, r, lines := withMap(t, in, "--keep-logs")
		var urls []string
		for _, x := range rs {
			urls = append(urls, x.url)
		}
		sameBodies(t, in, out, urls...)
		for _, q := range []string{fw, invFw, oemFw, bios, msgTail, attrVer} {
			if holdsOriginal(lines, q) {
				t.Errorf("the version %s was collected", q)
			}
		}
		if f := reportOf(t, out).Findings; len(f) > 0 || r.code != 0 {
			t.Errorf("exited %d with findings %+v; want no version reported as an address", r.code, f)
		}
		t.Run("a quad one digit from a version is collected, and reported in a verbatim document", func(t *testing.T) {
			nears := []string{near, "4.10.25.34", "4.10.25.35"}
			in := handmade(t, versions(at(nears[0], nears[1], nears[2])...))
			out, r, lines := withMap(t, in, "--keep-logs")
			for _, q := range nears {
				if l, ok := mapEntry(lines, "ip", q); !ok || !inReserved(l.Pseudonym) {
					t.Errorf("%s: %+v; want it collected", q, l)
				}
			}
			if left := remaining(t, out, r, nears...); len(left) > 0 {
				t.Errorf("%q remain", left)
			}
			doc, _ := sanitized(t, handmade(t, versions(okJSON(shapeSchema, `{"MessageArgs": ["`+near+`"]}`))), testKey)
			if f := placesIn(reportOf(t, doc), fileOf(t, doc, shapeSchema), "/MessageArgs/0"); len(f) != 1 ||
				f[0].Matcher != "ipv4" {
				t.Errorf("%s in a verbatim document: %+v; want it reported", near, f)
			}
		})
		t.Run("a quad is a version only under a member ending Version, a registry's own Id, and in a body kept",
			func(t *testing.T) {
				// A member holding Version inside its name, a registry's nested Id and a log entry truncation drops
				// give no version: each quad they hold is collected where it stands elsewhere.
				in := handmade(t, []reply{okJSON(sys, `{"Oem": {"Rv": {"RvVersionNote": "4.10.25.36"}}}`),
					okJSON("/redfish/v1/Registries/RvNest.json", `{"@odata.type": "#MessageRegistry.v1_4_0.MessageRegistry",`+
						` "Id": "RvNest", "Messages": {"RvUp": {"Id": "RvNest.203.0.113.76"}}}`),
					okJSON(logEntry, `{"@odata.type": "#LogEntry.v1_0_0.LogEntry", "Oem": {"Rv": {"RvVersion": "4.10.25.37"}}}`),
					okJSON(sys+"/Rv", `{"Oem": {"Rv": {"Note": "at 4.10.25.36 203.0.113.76 4.10.25.37"}}}`)})
				out, r, lines := withMap(t, in)
				for _, q := range []string{"4.10.25.36", "203.0.113.76", "4.10.25.37"} {
					if _, ok := mapEntry(lines, "ip", q); !ok {
						t.Errorf("%s is no version, so collected: map %+v", q, lines)
					}
				}
				// The registry is verbatim, and its nested Id is no version tail: the scan reports it there alone.
				f := outside(reportOf(t, out), fileOf(t, out, "/redfish/v1/Registries/RvNest.json"))
				if len(f) > 0 || r.code != 1 {
					t.Errorf("exited %d with %+v outside the registry; want each quad collected", r.code, f)
				}
			})
		t.Run("a version equal to an address a rule collects is replaced everywhere", func(t *testing.T) {
			eth := manager + "/EthernetInterfaces/1"
			in := handmade(t, versions(okJSON(eth, `{"IPv4Addresses": [{"Address": "`+fw+`"}]}`)))
			out, r, lines := withMap(t, in)
			l, ok := mapEntry(lines, "ip", fw)
			if !ok || stringAt(t, decoded(t, bodyFor(t, out, manager)), "/FirmwareVersion") != l.Pseudonym {
				t.Errorf("the firmware version equal to a collected address became %s; want its pseudonym %+v",
					bodyFor(t, out, manager), l)
			}
			if left := remaining(t, out, r, fw); len(left) > 0 {
				t.Errorf("%s remains", fw)
			}
		})
	})

	t.Run("T-SAN-231", func(t *testing.T) {
		exactVersions(t)
		nestedVersions(t)
		const (
			boot  = "203.0.113.4"
			krn   = "203.0.113.8"
			micro = "6c1b0a3e-1f2d-4c5b-9a8e-7d6c5b4a2231"
			dist  = "0123456789abcdef0123456789ab2231"
			bmc   = inventory + "/BMC"
		)
		// Every member the release defines, Oem aside.
		keep := `{"@odata.type": "#SoftwareInventory.v1_15_0.SoftwareInventory", "AdditionalVersions": {"Bootloader": "` + boot +
			`", "Kernel": "` + krn + `", "Microcode": "` + micro + `", "OSDistribution": "` + dist +
			`", "BootParameters": "203.0.113.6", "FactoryConfiguration": "203.0.113.5"}}`
		in := small(t, nil, jsonAt(bmc, keep))
		out, r := sanitized(t, in, testKey)
		sameBodies(t, in, out, bmc)
		if f := reportOf(t, out).Findings; len(f) > 0 || r.code != 0 {
			t.Errorf("exited %d with findings %+v; want the DMTF members of AdditionalVersions kept", r.code, f)
		}
		// The Oem children and the members outside hold values of their own, so each place's collection shows.
		set := func(n string) string {
			return `{"Bootloader": "203.0.113.` + n + `", "Microcode": "6c1b0a3e-1f2d-4c5b-9a8e-7d6c5b4a22` + n +
				`", "OSDistribution": "0123456789abcdef0123456789ab22` + n + `"}`
		}
		// A member the release does not define, at the top or nested, is a vendor's too.
		other := `{"@odata.type": "#SoftwareInventory.v1_15_0.SoftwareInventory", "AdditionalVersions": {"Oem": {"Rv": ` +
			set("41") + `}, "RvCustom": "0E:11:22:33:23:1A", "RvAddr": "203.0.113.43", "RvDeep": ` + set("44") + `},` +
			` "Oem": {"Rv": ` + set("42") + `}}`
		nout, nr, lines := withMap(t, small(t, nil, jsonAt(bmc, other)))
		for _, c := range [][2]string{{"mac", "0E:11:22:33:23:1A"}, {"ip", "203.0.113.43"}} {
			if _, ok := mapEntry(lines, c[0], c[1]); !ok {
				t.Errorf("%s under a member the release does not define is not collected as %s", c[1], c[0])
			}
		}
		for _, n := range []string{"41", "42", "44"} {
			for _, c := range [][2]string{{"ip", "203.0.113." + n}, {"uuid", "6c1b0a3e-1f2d-4c5b-9a8e-7d6c5b4a22" + n},
				{"serial", "0123456789abcdef0123456789ab22" + n}} {
				if _, ok := mapEntry(lines, c[0], c[1]); !ok {
					t.Errorf("%s under an Oem child or outside AdditionalVersions is not collected as %s", c[1], c[0])
				}
				if left := remaining(t, nout, nr, c[1]); len(left) > 0 {
					t.Errorf("%s remains", c[1])
				}
			}
		}
	})

	t.Run("T-SAN-232", func(t *testing.T) {
		const (
			serial  = "RVSER23201"
			msgURL  = "/redfish/v1/Managers/1/Oem/RvMessages"
			attrURL = "/redfish/v1/Systems/1/Bios/RvAttributes"
		)
		msgBody := `{"@odata.type": "#MessageRegistry.v1_4_0.MessageRegistry", "Id": "RvMessages.1.0.0", "Messages":` +
			` {"RvUp": {"Message": "Unit ` + serial + ` up", "HostName": "rvlinkedhost1"}}}`
		attrBody := `{"@odata.type": "#AttributeRegistry.v1_3_0.AttributeRegistry", "Id": "RvAttributes.1.0.0",` +
			` "SupportedSystems": [{"SystemId": "` + serial + `"}], "HostName": "rvlinkedhost2"}`
		file := func(name string, location string) reply {
			return okJSON("/redfish/v1/Registries/"+name, `{"@odata.type": "#MessageRegistryFile.v1_1_0.MessageRegistryFile",`+
				` "Id": "`+name+`", "Location": [`+location+`]}`)
		}
		// The attribute registry is served with a trailing slash, which its file's Uri lacks.
		build := func(files ...reply) (string, wantReport, ran) {
			rs := append([]reply{okJSON(sys, classify("SerialNumber", serial)), okJSON(msgURL, msgBody),
				okJSON(attrURL+"/", attrBody)}, files...)
			out, r := sanitized(t, handmade(t, rs), testKey)
			return out, reportOf(t, out), r
		}
		registry := func(f reportFinding) bool { return f.Kind == "notice" && f.Matcher == "registry" }
		out, report, _ := build(file("RvMessages", `{"Language": "en", "Uri": "`+msgURL+`#/Messages"}`),
			file("RvAttributes", `{"Language": "en", "Uri": "`+attrURL+`"}`))
		pseudo := stringAt(t, decoded(t, bodyFor(t, out, sys)), "/SerialNumber")
		for u, host := range map[string]string{msgURL: "/Messages/RvUp/HostName", attrURL + "/": "/HostName"} {
			if findingIn(report, fileOf(t, out, u), registry) {
				t.Errorf("%s, linked by a MessageRegistryFile, has a registry notice", u)
			}
			body := bodyFor(t, out, u)
			if g := stringAt(t, decoded(t, body), host); !hostForm.MatchString(g) || strings.Contains(string(body), serial) {
				t.Errorf("%s became %s; want it sanitized as any body", u, body)
			}
		}
		if !strings.Contains(string(bodyFor(t, out, msgURL)), "Unit "+pseudo+" up") {
			t.Errorf("the serial in the message registry is not its pseudonym")
		}
		for name, files := range map[string][]reply{
			"no file":          nil,
			"another URL":      {file("RvMessages", `{"Uri": "/redfish/v1/Managers/1/Oem/RvOther"}`)},
			"publication only": {file("RvMessages", `{"PublicationUri": "`+msgURL+`", "ArchiveUri": "`+attrURL+`"}`)},
			"a body of another type": {okJSON("/redfish/v1/Registries/RvThing", `{"@odata.type": "#Thing.v1_0_0.Thing",`+
				` "Location": [{"Uri": "`+msgURL+`"}, {"Uri": "`+attrURL+`"}]}`)},
			"a nested Location": {file("RvMessages", `{"Oem": {"Location": [{"Uri": "`+msgURL+`"}, {"Uri": "`+attrURL+
				`"}]}}`)},
		} {
			out, report, _ := build(files...)
			for _, u := range []string{msgURL, attrURL + "/"} {
				if !findingIn(report, fileOf(t, out, u), registry) {
					t.Errorf("%s: %s has no registry notice", name, u)
				}
			}
		}
	})

	t.Run("T-SAN-233", func(t *testing.T) {
		imageQueries(t)
		imageOutside(t)
		const (
			vm    = "/redfish/v1/Managers/1/VirtualMedia/CD1"
			word  = "/redfish/v1/Managers/1/VirtualMedia/CD2"
			empty = "/redfish/v1/Managers/1/VirtualMedia/CD3"
			bare  = "/redfish/v1/Managers/1/VirtualMedia/CD4"
			odd   = "/redfish/v1/Managers/1/VirtualMedia/CD5"
			long  = "/redfish/v1/Managers/1/VirtualMedia/CD6"
			name  = "rvinstall-22.04_x86.iso"
			path  = "/isos/rv-media/" + name
			image = "https://203.0.113.233" + path
		)
		vmBody := `{"@odata.type": "#VirtualMedia.v1_6_0.VirtualMedia", "ImageName": "` + name + `", "Image": "` + image + `"}`
		in := handmade(t, []reply{okJSON(vm, vmBody),
			okJSON(sys, `{"Oem": {"Rv": {"Last": "mounted `+path+` today"}}}`),
			okJSON(word, `{"@odata.type": "#VirtualMedia.v1_6_0.VirtualMedia", "ImageName": "Thermal"}`),
			okJSON(sys+"/Rv", `{"Oem": {"Rv": {"Zone": "Thermal ok"}}}`),
			okJSON(empty, `{"@odata.type": "#VirtualMedia.v1_6_0.VirtualMedia", "ImageName": "", "Image": null}`),
			okJSON(bare, `{"@odata.type": "#VirtualMedia.v1_6_0.VirtualMedia", "Image": "https://rvnopath.example"}`),
			// A punctuated or long suffix is no extension: it is drawn with the rest.
			okJSON(odd, `{"@odata.type": "#VirtualMedia.v1_6_0.VirtualMedia", "ImageName": "rvimg-2.4-rvsitecode"}`),
			okJSON(long, `{"@odata.type": "#VirtualMedia.v1_6_0.VirtualMedia", "ImageName": "rvboot.rvcustomerlongname"}`),
			// An image that a Manufacturer value equals is still no word: a URL member gave it.
			okJSON(sys+"/Maker", classify("Manufacturer", "rvmakers/boot7.img", "Note", "built by rvmakers/boot7.img")),
			okJSON(sys+"/Media", `{"@odata.type": "#VirtualMedia.v1_6_0.VirtualMedia", "Image": "rvmakers/boot7.img"}`),
			okJSON(sys+"/Punct", `{"@odata.type": "#VirtualMedia.v1_6_0.VirtualMedia", "ImageName": "rvboot.abc_d"}`)},
			capdir.Link{From: vm, Pointer: "/Image", Raw: image, Key: image, Action: "skipped", Rule: "image"})
		out, r, lines := withMap(t, in)
		if left := remaining(t, out, r, "rvinstall", "04_x86", "isos", "rv-media", "rvsitecode", "rvcustomerlongname",
			"rvimg", "rvmakers", "boot7"); len(left) > 0 {
			t.Errorf("parts of the image names and path remain: %q", left)
		}
		if m, ok := mapEntry(lines, "name", "rvmakers/boot7.img"); !ok || m.Word {
			t.Errorf("an image a Manufacturer value equals: %+v; want a name original that is no word", m)
		}
		for u, o := range map[string]string{odd: "rvimg-2.4-rvsitecode", long: "rvboot.rvcustomerlongname",
			sys + "/Punct": "rvboot.abc_d"} {
			if g := stringAt(t, decoded(t, bodyFor(t, out, u)), "/ImageName"); !imageForm(o, g) {
				t.Errorf("an image name with no extension became %q", g)
			}
		}
		n, okName := mapEntry(lines, "name", name)
		p, okPath := mapEntry(lines, "name", path)
		if !okPath {
			p, okPath = mapEntry(lines, "name", strings.TrimPrefix(path, "/"))
		}
		pathPseudo := "/" + strings.TrimPrefix(p.Pseudonym, "/")
		if !okName || !okPath || n.Shape != "image" || p.Shape != "image" || !imageForm(name, n.Pseudonym) ||
			!imageForm(path, pathPseudo) {
			t.Errorf("map lines %+v and %+v; want the image name and path name originals of shape image, drawn in it",
				n, p)
		}
		doc := decoded(t, bodyFor(t, out, vm))
		host, rest, _ := strings.Cut(strings.TrimPrefix(stringAt(t, doc, "/Image"), "https://"), "/")
		if stringAt(t, doc, "/ImageName") != n.Pseudonym || !inReserved(host) || "/"+rest != pathPseudo {
			t.Errorf("the virtual media became %v; want the name and path their pseudonyms, the host an IP's", doc)
		}
		d := openCapture(t, out)
		if len(d.Links) != 1 || d.Links[0].Raw != stringAt(t, doc, "/Image") {
			t.Errorf("links.jsonl %+v; want the image's link as its body has it", d.Links)
		}
		if g := stringAt(t, decoded(t, bodyFor(t, out, sys)), "/Oem/Rv/Last"); g != "mounted "+pathPseudo+" today" {
			t.Errorf("the image path in another body became %q", g)
		}
		w := stringAt(t, decoded(t, bodyFor(t, out, word)), "/ImageName")
		report := reportOf(t, out)
		if w == "Thermal" || !sameShape("Thermal", w) ||
			!slices.Contains(report.Review, reviewLine{fileOf(t, out, word), "/ImageName"}) {
			t.Errorf("an image name that is a word became %q, review %+v; want it replaced there and listed", w, report.Review)
		}
		sameBodies(t, in, out, sys+"/Rv", empty)
		g := stringAt(t, decoded(t, bodyFor(t, out, bare)), "/Image")
		if h, ok := strings.CutPrefix(g, "https://"); !ok || !fqdnForm.MatchString(h) {
			t.Errorf("an image with no path became %q; want only its host replaced", g)
		}
	})

	t.Run("T-SAN-234", func(t *testing.T) {
		const (
			enum   = "standbyoffline"
			plain  = "rvplainhost234"
			serial = "UnavailableOffline"
		)
		release, sum, names := vocabulary(t)
		if release != "2026.2" || vocabularySHA256 == "" || sum != vocabularySHA256 {
			t.Errorf("the vocabulary is release %q with checksum %q; want 2026.2 and the pinned %q", release, sum,
				vocabularySHA256)
		}
		for _, v := range []string{"StandbyOffline", "UnavailableOffline", "PoweringOn", "GracefulShutdown", "Critical",
			"Absent", "Oem", "MessageArgs"} {
			if !names[v] {
				t.Errorf("the vocabulary lacks %s, an enum value or member name of the release", v)
			}
		}
		in := small(t, nil, jsonAt(sys, classify("HostName", enum)),
			jsonAt(sys+"/Rv/1", `{"Id": "`+enum+`", "Name": "StandbyOffline", "Oem": {"Rv": {"Mode": "`+enum+` now"}}}`),
			jsonAt(sys+"/2", classify("HostName", plain)), jsonAt(sys+"/3", classify("SerialNumber", serial)),
			jsonAt(sys+"/4", `{"Oem": {"Rv": {"Note": "`+plain+` is `+serial+`"}}}`))
		out, r := sanitized(t, in, testKey)
		report := reportOf(t, out)
		if g := stringAt(t, decoded(t, bodyFor(t, out, sys)), "/HostName"); !hostForm.MatchString(g) ||
			!slices.Contains(report.Review, reviewLine{fileOf(t, out, sys), "/HostName"}) {
			t.Errorf("a host name equal to an enum value became %q, review %+v; want it replaced there and listed", g,
				report.Review)
		}
		sameBodies(t, in, out, sys+"/Rv/1")
		if left := remaining(t, out, r, plain); len(left) > 0 {
			t.Errorf("%q remain: a name that is no word is swept everywhere", left)
		}
		// A serial equal to an enum value is a word: replaced where classed, its text elsewhere left.
		if g := stringAt(t, decoded(t, bodyFor(t, out, sys+"/3")), "/SerialNumber"); g == serial {
			t.Errorf("a serial word was kept at its classed place")
		}
		if g := stringAt(t, decoded(t, bodyFor(t, out, sys+"/4")), "/Oem/Rv/Note"); !strings.HasSuffix(g, " is "+serial) {
			t.Errorf("the note became %q; want the serial word left in text", g)
		}
		shown, _ := sanitized(t, small(t, nil, jsonAt(sys, `{"Oem": {"PoweringOn": {"Description": "ops@rv-enum.example"}}}`)),
			testKey)
		if f := placesIn(reportOf(t, shown), fileOf(t, shown, sys), "/Oem/PoweringOn/Description"); len(f) != 1 {
			t.Errorf("an enum value as an OEM member name is not shown in the pointer: %+v", reportOf(t, shown).Findings)
		}
	})

	t.Run("T-SAN-235", func(t *testing.T) {
		const (
			fw    = "4.10.25.35"
			guid  = "9C1E5A37-2B4D-4F68-8A0B-3C5D7E9F2351"
			model = "RVS-B12GE-NBRT-01"
			host  = "redfish.dmtf.org"
		)
		// Each body's OEM member names equal what a collector reads beside them and must not collect: a word a
		// rule classes, a version quad, a vendor GUID, a public host, an image name that is a word, a model with
		// no suffix, a member of embedded JSON no rule names and a label's word in free text.
		bodies := map[string]string{
			sys + "/rule": `{"HostName": "StandbyOffline", "Oem": {"StandbyOffline": {"a": 1}}}`,
			sys + "/fw": `{"FirmwareVersion": "` + fw + `", "Oem": {"` + fw + `": {"a": 1}, "Rv": {"Note": "at ` + fw +
				`"}}}`,
			sys + "/guid": `{"UefiDevicePath": "VenHw(` + guid + `)", "Oem": {"` + guid + `": {"a": 1}}}`,
			sys + "/host": `{"@odata.id": "/redfish/v1/Systems/1/host", "$schema": "https://` + host + `/x.json",` +
				` "Oem": {"` + host + `": 1}}`,
			sys + "/image": `{"@odata.type": "#VirtualMedia.v1_6_0.VirtualMedia", "ImageName": "Thermal", "Oem": {"Thermal": 1}}`,
			sys + "/model": `{"Model": "` + model + `", "Oem": {"` + model + `": 1, "NBRT": 1}}`,
			sys + "/json":  `{"Oem": {"Rv": {"Blob": "{\"Mode\": \"Auto\"}"}, "Auto": 1}}`,
			sys + "/text":  `{"Description": "Mode: Auto", "Oem": {"Mode": 1}}`,
		}
		var rs []served
		for _, u := range slices.Sorted(maps.Keys(bodies)) {
			rs = append(rs, jsonAt(u, bodies[u]))
		}
		in := small(t, nil, rs...)
		out, _ := sanitized(t, in, testKey)
		for _, f := range reportOf(t, out).Findings {
			if f.Kind == "kept" {
				t.Errorf("a member name kept as an original: %+v", f)
			}
		}
		for u := range bodies {
			if g, w := namesOf(t, bodyFor(t, out, u)), namesOf(t, bodyFor(t, in, u)); !slices.Equal(g, w) {
				t.Errorf("%s: member names %q, want %q", u, g, w)
			}
		}
		planted, _ := sanitized(t, small(t, nil, jsonAt(sys, `{"SerialNumber": "RVSER23501", "Oem": {"RVSER23501": 1}}`)),
			testKey)
		if f := reportOf(t, planted).Findings; len(f) != 1 || f[0].Kind != "kept" || f[0].Matcher != "kept-serial" ||
			f[0].Pointer != "/Oem/<match>" {
			t.Errorf("a serial as an OEM member name: %+v; want one kept-serial finding there", f)
		}
	})

	t.Run("T-SAN-236", func(t *testing.T) {
		out, _ := sanitized(t, small(t, nil, jsonAt(sys, classify("SerialNumber", "RVSER23601"))), testKey)
		if got, want := reportOf(t, out).Rules, []ruleFile{{"base", 6, shippedSum(t, "files/base.yaml")}}; !slices.Equal(got,
			want) {
			t.Errorf("rule files %+v; want %+v: each by name, version and SHA-256", got, want)
		}
		runHooks(t, "rule files")
	})

	t.Run("T-SAN-237", func(t *testing.T) {
		absoluteImages(t)
		imageForms(t)
		const (
			addr = "203.0.113.237"
			vm   = "/redfish/v1/Managers/1/VirtualMedia/CD1"
		)
		image := addr + "/share/isos/rvboot.iso"
		in := handmade(t, []reply{okJSON(vm, `{"@odata.type": "#VirtualMedia.v1_6_0.VirtualMedia", "Image": "`+image+`"}`),
			okJSON(manager, classify("FirmwareVersion", addr))},
			capdir.Link{From: vm, Pointer: "/Image", Raw: image, Key: image, Action: "skipped", Rule: "image"})
		out, r, lines := withMap(t, in)
		l, ok := mapEntry(lines, "ip", addr)
		got := stringAt(t, decoded(t, bodyFor(t, out, vm)), "/Image")
		if !ok || !inReserved(l.Pseudonym) || !strings.HasPrefix(got, l.Pseudonym+"/") {
			t.Errorf("the image became %q, the map %+v; want its address classed as its host, an ip original", got, l)
		}
		if d := openCapture(t, out); len(d.Links) != 1 || d.Links[0].Raw != got {
			t.Errorf("links.jsonl %+v; want the image as its body has it", d.Links)
		}
		if g := stringAt(t, decoded(t, bodyFor(t, out, manager)), "/FirmwareVersion"); !ok || g != l.Pseudonym {
			t.Errorf("the version equal to the host became %q; want the host's pseudonym", g)
		}
		for _, m := range lines {
			if m.Shape == "image" && strings.Contains(m.Original, addr) {
				t.Errorf("the image path original holds the address: %d bytes", len(m.Original))
			}
		}
		if left := remaining(t, out, r, addr); len(left) > 0 {
			t.Errorf("%s remains", addr)
		}
		// No address, or a kept one, names no host: the whole value is the one image original.
		var rs []reply
		images := []string{"share/x.iso", "1.2.3/x.iso", "1.2.3.4.5/x.iso", "127.0.0.1/x.iso"}
		for i, v := range images {
			rs = append(rs, okJSON(vm+strconv.Itoa(i), `{"@odata.type": "#VirtualMedia.v1_6_0.VirtualMedia", "Image": "`+v+`"}`))
		}
		_, _, none := withMap(t, handmade(t, rs))
		var whole []string
		for _, m := range none {
			if m.Original == "bmc.small.example" {
				continue // the capture's own target
			}
			if m.Shape != "image" {
				t.Errorf("an image whose first segment names no host added a %s original: %d bytes", m.Class, len(m.Original))
				continue
			}
			whole = append(whole, m.Original)
		}
		if slices.Sort(whole); !slices.Equal(whole, slices.Sorted(slices.Values(images))) {
			t.Errorf("image originals %q; want each whole value", whole)
		}
	})

	t.Run("T-SAN-238", func(t *testing.T) {
		monitorParameters(t)
		unreplaced(t)
		monitorForms(t)
		const (
			token = "Rv7kQ2mZ9xT4bN8cW1yL5pH3dF6gJ0sA2eU7iO9q"
			task  = "/redfish/v1/TaskService/Tasks/7"
			dir   = "/redfish/v1/TaskService/TaskMonitors/"
		)
		// A second monitor's token holds upper-case hex letters alone; its pseudonym is lower case too.
		const upper = "RV7KQ2MZ9XT4BN8CW1YL5PH3DF6GJ0SA2EU7IO9Q"
		in := handmade(t, append(taskReplies(token), okJSON("/redfish/v1/TaskService/Tasks/8",
			`{"@odata.type": "#Task.v1_7_0.Task", "Id": "8", "TaskMonitor": "`+dir+upper+`"}`)),
			fetched(task, "/TaskMonitor", dir+token))
		out, r, lines := withMap(t, in)
		marked := regexp.MustCompile(`^5a5a5a5a[0-9a-f]{32}$`)
		if u, ok := mapEntry(lines, "session", upper); !ok || !marked.MatchString(u.Pseudonym) {
			t.Errorf("an upper-case token: %+v; want its marked lower-case form", u)
		}
		l, ok := mapEntry(lines, "session", token)
		if !ok || !regexp.MustCompile(`^5a5a5a5a[0-9a-f]{32}$`).MatchString(l.Pseudonym) {
			t.Errorf("the task monitor's segment: %+v; want a session original, its marked lower-case hex form", l)
		}
		monitor := dir + l.Pseudonym
		d := openCapture(t, out)
		ti := lineOf(t, d, task)
		if g := stringAt(t, bodyAt(t, d, ti), "/TaskMonitor"); g != monitor ||
			!slices.Equal(header(d.Requests[ti].RespHeaders, "Location"), []string{monitor}) || lineAt(d, monitor) < 0 {
			t.Errorf("the monitor became %q; want %s in the body, its Location and its request line", g, monitor)
		}
		if len(d.Links) != 1 || d.Links[0].Raw != monitor || d.Links[0].Key != monitor || len(unresolved(t, d)) > 0 {
			t.Errorf("links.jsonl %+v; want the monitor's link resolving", d.Links)
		}
		if f := reportOf(t, out).Findings; len(f) > 0 || r.code != 0 {
			t.Errorf("exited %d with findings %+v", r.code, f)
		}
		if left := remaining(t, out, r, token); len(left) > 0 {
			t.Error("the token remains")
		}
		other, _ := sanitized(t, small(t, nil, jsonAt(sys, `{"MessageArgs": ["`+token+`"], "Oem": {"Rv": {"RvTaskMonitor": "`+
			dir+token+`"}}}`)), testKey)
		if f := placesIn(reportOf(t, other), fileOf(t, other, sys), "/MessageArgs/0"); len(f) != 1 || f[0].Matcher != "base64" {
			t.Errorf("the token with no task monitor naming it: %+v; want it reported as base64", f)
		}
		if f := placesIn(reportOf(t, other), fileOf(t, other, sys), "/Oem/<match>/<match>"); len(f) != 1 ||
			f[0].Matcher != "base64" {
			t.Errorf("the token under a member that only ends TaskMonitor: %+v; want it reported as base64", f)
		}
		// A short segment, a number and a word are a monitor's name: none is collected, and the same strings
		// elsewhere stay as they are.
		short := []reply{
			okJSON(task, `{"@odata.type": "#Task.v1_7_0.Task", "TaskMonitor": "/redfish/v1/TaskService/Tasks/7/Monitor"}`),
			okJSON(task+"0", `{"@odata.type": "#Task.v1_7_0.Task", "TaskMonitor": "`+dir+`8"}`),
			okJSON(task+"3", `{"@odata.type": "#Task.v1_7_0.Task", "TaskMonitor": "`+dir+`rvmon7"}`),
			okJSON(task+"1", `{"@odata.type": "#Task.v1_7_0.Task", "TaskMonitor": "`+dir+`1234567890123456"}`),
			okJSON(task+"2", `{"@odata.type": "#Task.v1_7_0.Task", "TaskMonitor": "`+dir+`AccountLockoutThreshold"}`),
			okJSON(sys, `{"Name": "Monitor", "Oem": {"Rv": {"Note": "Monitor 8 rvmon7 1234567890123456 AccountLockoutThreshold",`+
				` "Count": "8"}}}`),
		}
		sin := handmade(t, short)
		sout, _, slines := withMap(t, sin)
		if i := slices.IndexFunc(slines, func(m mapLine) bool { return m.Class == "session" }); i >= 0 {
			t.Errorf("a short, numeric or word segment is a session original: %d bytes", len(slines[i].Original))
		}
		var urls []string
		for _, x := range short {
			urls = append(urls, x.url)
		}
		sameBodies(t, sin, sout, urls...)
	})

	t.Run("T-SAN-239", func(t *testing.T) {
		const serial = "RVSER23901"
		with := []byte(`{"Oem": {"Rv": {"Note": "unit ` + serial + ` mail ops@rv-gz.example"}}}`)
		neither := []byte(`{"Oem": {"Rv": {"Note": "nothing here"}}}`)
		rs := []reply{okJSON(sys, classify("SerialNumber", serial))}
		for _, c := range codings {
			rs = append(rs, encodedReply(sys+"/"+c.name+"/with", c.header, c.encode(t, with)),
				encodedReply(sys+"/"+c.name+"/neither", c.header, c.encode(t, neither)))
		}
		// A header carrying a name, a comment, an extra field or an mtime counts as changed.
		headers := map[string]func(*gzip.Header){
			"/named":   func(h *gzip.Header) { h.Name = "rvbody.json" },
			"/comment": func(h *gzip.Header) { h.Comment = "rv comment" },
			"/extra":   func(h *gzip.Header) { h.Extra = []byte("rvextra") },
			"/mtime":   func(h *gzip.Header) { h.ModTime = now },
		}
		for _, k := range slices.Sorted(maps.Keys(headers)) {
			rs = append(rs, encodedReply(sys+k, "gzip", gzippedWith(t, neither, headers[k])))
		}
		rs = append(rs, encodedReply(sys+"/empty", "gzip", nil),
			encodedReply(sys+"/br", "br", gzipped(t, with, "")),
			encodedReply(sys+"/two", "gzip, gzip", gzipped(t, gzipped(t, with, ""), "")),
			encodedReply(sys+"/identity", "identity", with))
		in := handmade(t, rs)
		out, _ := sanitized(t, in, testKey)
		again, _ := sanitized(t, in, testKey)
		d, report := openCapture(t, out), reportOf(t, out)
		pseudo := stringAt(t, decoded(t, bodyFor(t, out, sys)), "/SerialNumber")
		want := bytes.ReplaceAll(with, []byte(serial), []byte(pseudo))
		for _, c := range codings {
			for _, which := range []string{"with", "neither"} {
				u := sys + "/" + c.name + "/" + which
				i := lineOf(t, d, u)
				file, data := d.Requests[i].Body.File, bodyOf(t, d, i)
				if noticed(report, file, "encoded") {
					t.Errorf("%s has an encoded notice", u)
				}
				if !bytes.Equal(data, bodyFor(t, again, u)) {
					t.Errorf("%s: two runs with one key differ", u)
				}
				if which == "neither" {
					if !bytes.Equal(data, bodyFor(t, in, u)) {
						t.Errorf("%s, holding no original, is not byte-identical", u)
					}
					continue
				}
				got, err := c.decode(data)
				if err != nil || !bytes.Equal(got, want) || pseudo == serial {
					t.Errorf("%s decodes to %q (%v); want the serial replaced in its form", u, got, err)
				}
				if c.name == "raw" {
					if _, err := unzlibbed(data); err == nil {
						t.Errorf("%s, read raw, is re-encoded zlib-wrapped", u)
					}
				}
				if c.header != "deflate" && !bareGzip(data) {
					t.Errorf("%s: the gzip header carries an mtime, name, comment or extra field", u)
				}
				if !findingIn(report, file, func(f reportFinding) bool {
					return f.Kind == "scan" && f.Matcher == "email" && f.Pointer == "/Oem/<match>/<match>"
				}) {
					t.Errorf("%s: the e-mail is not reported at its decoded pointer: %+v", u, report.Findings)
				}
				trueLine(t, d, i)
			}
		}
		for k := range headers {
			named := bodyFor(t, out, sys+k)
			if got, err := gunzipped(named); err != nil || !bytes.Equal(got, neither) || !bareGzip(named) {
				t.Errorf("%s: a gzip body whose header carries more decodes to %q (%v); want it re-encoded bare", k, got, err)
			}
			trueLine(t, d, lineOf(t, d, sys+k))
		}
		// An empty body holds no stream: no content, no notice, as it was.
		if noticed(report, fileOf(t, out, sys+"/empty"), "encoded") || len(bodyFor(t, out, sys+"/empty")) != 0 {
			t.Errorf("an empty coded body has an encoded notice or changed")
		}
		if g := bodyFor(t, out, sys+"/identity"); !bytes.Equal(g, want) || noticed(report, fileOf(t, out, sys+"/identity"),
			"encoded") {
			t.Errorf("an identity body became %q; want it read as JSON", g)
		}
		for _, u := range []string{sys + "/br", sys + "/two"} {
			if !noticed(report, fileOf(t, out, u), "encoded") {
				t.Errorf("%s has no encoded notice", u)
			}
		}
		sameBodies(t, in, out, sys+"/br", sys+"/two")
	})

	t.Run("T-SAN-240", func(t *testing.T) {
		const serial = "RVSER24001"
		bomb := gzipped(t, append(append([]byte(`{"Note": "`), bytes.Repeat([]byte("a"), bodyCap)...), `"}`...), "")
		whole := gzipped(t, []byte(`{"Note": "unit `+serial+`"}`), "")
		cut := whole[:len(whole)-6]
		bad := slices.Clone(whole)
		bad[len(bad)-8] ^= 0xff
		two := append(slices.Clone(whole), whole...)
		trailing := append(slices.Clone(whole), "trailing"...)
		refusedBodies := map[string][]byte{"/bomb": bomb, "/cut": cut, "/bad": bad, "/two": two, "/trailing": trailing}
		// zlib and raw deflate are refused alike: cut off, past the cap, a bad Adler-32 or followed by any byte.
		plain := []byte(`{"Note": "unit ` + serial + `"}`)
		z, raw := zlibbed(t, plain), deflated(t, plain)
		zbad := slices.Clone(z)
		zbad[len(zbad)-1] ^= 0xff
		deflatedBodies := map[string][]byte{"/zcut": z[:len(z)-6], "/zbad": zbad, "/ztrailing": append(slices.Clone(z), "x"...),
			"/rawcut": raw[:len(raw)/2], "/rawtrailing": append(slices.Clone(raw), "trailing"...),
			"/zbomb": zlibbed(t, bytes.Repeat([]byte("a"), bodyCap+1))}
		rs := []reply{okJSON(sys, classify("SerialNumber", serial))}
		for _, k := range slices.Sorted(maps.Keys(refusedBodies)) {
			rs = append(rs, encodedReply(sys+k, "gzip", refusedBodies[k]))
		}
		for _, k := range slices.Sorted(maps.Keys(deflatedBodies)) {
			rs = append(rs, encodedReply(sys+k, "deflate", deflatedBodies[k]))
			refusedBodies[k] = deflatedBodies[k]
		}
		in := handmade(t, rs)
		out, r := sanitized(t, in, testKey)
		report := reportOf(t, out)
		for k := range refusedBodies {
			if !noticed(report, fileOf(t, out, sys+k), "encoded") {
				t.Errorf("%s has no encoded notice", k)
			}
			sameBodies(t, in, out, sys+k)
		}
		if r.code != 1 {
			t.Errorf("exited %d, want 1", r.code)
		}
		bombsBounded(t)
		runHooks(t, "decode budget")
	})

	t.Run("T-SAN-241", func(t *testing.T) {
		const (
			prefix = "/redfish/v1/SessionService/Sessions/"
			pseudo = "5a5a5a5a0123456789abcdef01234567"
			seg    = "Rv7kQ2mZ9xT4bN8cW1yL5pH3dF6gJ0sA2eU7iO9q"
			jpeg   = "/9j/4AAQSkZJRgABAQEASABIAAD2wBDAAMCAgMCAgMDAwMEAwMEBQgFBQQEB"
		)
		if len(jpeg) != 60 {
			t.Fatalf("the JPEG run is %d characters", len(jpeg))
		}
		// The segment sits under no session path, which would collect it.
		const other = "/redfish/v1/Managers/1/RvTokens/"
		args := []string{"photo " + jpeg, "closed " + other + seg, "closed x" + prefix + pseudo,
			"closed /redfish/Rv/" + seg}
		in := small(t, nil, jsonAt(logEntry, logBody("closed "+prefix+pseudo, args...)))
		out, _ := sanitized(t, in, testKey, "--keep-logs")
		report, file := reportOf(t, out), fileOf(t, out, logEntry)
		base64At := func(ptr string) []int {
			var at []int
			for _, f := range placesIn(report, file, ptr) {
				if f.Matcher == "base64" {
					at = append(at, f.Offset)
				}
			}
			return at
		}
		if at := base64At("/Message"); len(at) > 0 {
			t.Errorf("an anchored run of a session pseudonym is reported as base64 at %v", at)
		}
		// A token that holds /redfish/v1/ is read as a path wherever its run starts; a run starting /redfish/ alone,
		// in a token with no /redfish/v1/, is tested whole.
		for i, want := range [][]int{{len("photo ")}, {len("closed " + other)}, nil, {len("closed ")}} {
			if at := base64At("/MessageArgs/" + strconv.Itoa(i)); !slices.Equal(at, want) {
				t.Errorf("%q: base64 at %v, want %v", args[i], at, want)
			}
		}
	})

	t.Run("T-SAN-242", func(t *testing.T) {
		// The whole run needs the test vendor rule file and a pinned document, which only a testhooks build has.
		runHooks(t, "combined run")
	})

	t.Run("T-SAN-243", func(t *testing.T) {
		classedCopies(t)
		classedDocument(t)
		listedParents(t)
		shipped := shippedPinned(t, "public-hosts.txt", publicHostsSHA256)
		for _, h := range []string{"w3.org", "www.w3.org", "dmtf.org", "redfish.dmtf.org", "www.dmtf.org"} {
			if !slices.Contains(shipped, h) {
				t.Errorf("the shipped public hosts lack %s", h)
			}
		}
		for _, h := range shipped {
			if strings.ContainsAny(h, "*/: ") || strings.HasPrefix(h, ".") {
				t.Errorf("a shipped public host is no exact host name: %d bytes", len(h))
			}
		}
		hosted := func(w3, schema, describedby, oem string) []reply {
			return []reply{page(sys+"/404", 404, "text/html", `<!DOCTYPE html PUBLIC "-//W3C//DTD XHTML 1.0 Strict//EN" "http://`+
				w3+`/TR/xhtml1/DTD/xhtml1-strict.dtd"><html><body>Not Found</body></html>`),
				{sys, 200, [][2]string{{"Content-Type", "application/json"}, {"Link", "<https://" + describedby +
					"/schemas/v1/ComputerSystem.v1_29_0.json>; rel=describedby"}},
					`{"@odata.id": "` + sys + `", "$schema": "http://` + schema + `/schemas/v1/redfish-schema-v1.json",` +
						` "Oem": {"Rv": {"Note": "see https://` + oem + `/standards/redfish"}}}`}}
		}
		// A host name is read case aside.
		in := handmade(t, hosted("www.w3.org", "redfish.dmtf.org", "REDFISH.DMTF.ORG", "DMTF.org"))
		out, _, lines := withMap(t, in)
		sameBodies(t, in, out, sys+"/404", sys)
		d := openCapture(t, out)
		g := header(d.Requests[lineOf(t, d, sys)].RespHeaders, "Link")
		if len(g) != 1 || !strings.Contains(g[0], "https://REDFISH.DMTF.ORG/") {
			t.Errorf("the describedby link became %q", g)
		}
		for _, h := range []string{"w3.org", "dmtf.org"} {
			if holdsOriginal(lines, h) {
				t.Errorf("a public host under %s was collected", h)
			}
		}
		if rv := reportOf(t, out).Review; len(rv) > 0 {
			t.Errorf("review %+v; want no entry for a public host", rv)
		}
		hosts := []string{"w3.org.example", "x.dmtf.org", "dmtf.org.example", "rvplanted.example"}
		nin := handmade(t, hosted(hosts[0], hosts[1], hosts[2], hosts[3]))
		nout, nr, nlines := withMap(t, nin)
		for _, h := range hosts {
			if _, ok := mapEntry(nlines, "name", h); !ok {
				t.Errorf("%s is not classed as a name original", h)
			}
		}
		if left := remaining(t, nout, nr, hosts...); len(left) > 0 {
			t.Errorf("%q remain", left)
		}
	})

	t.Run("T-SAN-244", func(t *testing.T) {
		bracketedText(t)
		const serial = "RVSER24401"
		texts := []string{"[Fan-1] speed low on " + serial, "[ word-2 ] text " + serial, "{tag} text " + serial,
			"[trueish] state " + serial, "[.hidden] text " + serial, "[+info] text " + serial}
		cut := []string{"[1, 2", `{"a": `, "[true,", "[null", `[[[{"a":1}]]]`}
		in := small(t, nil, jsonAt(sys, classify("SerialNumber", serial)), jsonAt(logEntry, logBody(texts[0], texts[1:]...)),
			jsonAt(logEntry+"0", logBody("cut", cut...)))
		out, _ := sanitized(t, in, testKey, "--keep-logs")
		report := reportOf(t, out)
		pseudo := stringAt(t, decoded(t, bodyFor(t, out, sys)), "/SerialNumber")
		if noticed(report, fileOf(t, out, logEntry), "embedded") {
			t.Errorf("a message starting with a bracketed word has an embedded notice: %+v", report.Findings)
		}
		doc := decoded(t, bodyFor(t, out, logEntry))
		for i, p := range []string{"/Message", "/MessageArgs/0", "/MessageArgs/1", "/MessageArgs/2", "/MessageArgs/3",
			"/MessageArgs/4"} {
			if g := stringAt(t, doc, p); g != strings.ReplaceAll(texts[i], serial, pseudo) || pseudo == serial {
				t.Errorf("%s became %q; want it swept as text", p, g)
			}
		}
		for i, v := range cut {
			f := placesIn(report, fileOf(t, out, logEntry+"0"), "/MessageArgs/"+strconv.Itoa(i))
			if len(f) != 1 || f[0].Matcher != "embedded" {
				t.Errorf("%q: %+v; want an embedded notice", v, f)
			}
		}
	})
}

// bodyCap is the most bytes a body decodes to.
const bodyCap = 64 << 20

func gzipped(t testing.TB, data []byte, name string) []byte {
	t.Helper()
	var b bytes.Buffer
	zw := gzip.NewWriter(&b)
	zw.Name = name
	if _, err := zw.Write(data); err != nil || zw.Close() != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// gzippedWith is data gzip-coded with a header changed by set.
func gzippedWith(t testing.TB, data []byte, set func(*gzip.Header)) []byte {
	t.Helper()
	var b bytes.Buffer
	zw := gzip.NewWriter(&b)
	set(&zw.Header)
	if _, err := zw.Write(data); err != nil || zw.Close() != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func zlibbed(t testing.TB, data []byte) []byte {
	t.Helper()
	var b bytes.Buffer
	zw := zlib.NewWriter(&b)
	if _, err := zw.Write(data); err != nil || zw.Close() != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func deflated(t testing.TB, data []byte) []byte {
	t.Helper()
	var b bytes.Buffer
	zw, err := flate.NewWriter(&b, flate.BestCompression)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := zw.Write(data); err != nil || zw.Close() != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func gunzipped(data []byte) ([]byte, error) {
	zr, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	zr.Multistream(false)
	return io.ReadAll(zr)
}

func unzlibbed(data []byte) ([]byte, error) {
	zr, err := zlib.NewReader(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	return io.ReadAll(zr)
}

func inflated(data []byte) ([]byte, error) { return io.ReadAll(flate.NewReader(bytes.NewReader(data))) }

// coding is one content coding a body is read in, with how a test writes and reads it.
type coding struct {
	name, header string
	encode       func(testing.TB, []byte) []byte
	decode       func([]byte) ([]byte, error)
}

var codings = []coding{
	{"gzip", "gzip", func(t testing.TB, b []byte) []byte { return gzipped(t, b, "") }, gunzipped},
	{"x-gzip", "x-gzip", func(t testing.TB, b []byte) []byte { return gzipped(t, b, "") }, gunzipped},
	{"zlib", "deflate", zlibbed, unzlibbed},
	{"raw", "deflate", deflated, inflated},
}

func encodedReply(url, coding string, body []byte) reply {
	return reply{url, 200, [][2]string{{"Content-Type", "application/json"}, {"Content-Encoding", coding}}, string(body)}
}

// bareGzip says whether a gzip stream's header carries mtime 0 and no name, comment or extra field.
func bareGzip(data []byte) bool {
	return len(data) > 10 && data[0] == 0x1f && data[1] == 0x8b && data[3] == 0 && bytes.Equal(data[4:8], []byte{0, 0, 0, 0})
}

// trueLine holds a line's body length, hash and Content-Length to the bytes it names.
func trueLine(t *testing.T, d *capdir.Dir, i int) {
	t.Helper()
	r, data := d.Requests[i], bodyOf(t, d, i)
	if r.Body.Len != len(data) || r.Body.SHA256 != sum(string(data)) ||
		!slices.Equal(header(r.RespHeaders, "Content-Length"), []string{strconv.Itoa(len(data))}) {
		t.Errorf("%s: length, hash and Content-Length %+v %v do not match its bytes", r.URL, r.Body,
			header(r.RespHeaders, "Content-Length"))
	}
}

func noticed(r wantReport, file, matcher string) bool {
	return findingIn(r, file, func(f reportFinding) bool { return f.Kind == "notice" && f.Matcher == matcher })
}

// shippedSum is the SHA-256 of a shipped rule file, by its path under the rules directory.
func shippedSum(t *testing.T, rel string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(rulesDir, rel))
	if err != nil {
		t.Fatal(err)
	}
	return sum(string(data))
}

// treeSize is the bytes of the files under dir.
func treeSize(t *testing.T, dir string) uint64 {
	t.Helper()
	var n uint64
	err := filepath.WalkDir(dir, func(_ string, e fs.DirEntry, err error) error {
		if err != nil || e.IsDir() {
			return err
		}
		info, err := e.Info()
		n += uint64(info.Size())
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// bombsBounded holds a run's total allocation within its bound however many bodies decode past the cap: each is
// refused before its decoded bytes are held, so none adds to what the run may allocate; what it inflated is charged
// to the run's budget of decoded bytes, which bounds the time they all take.
func bombsBounded(t *testing.T) {
	t.Run("bodies decoding past the cap keep the run within its memory bound, one or several", func(t *testing.T) {
		bomb := gzipped(t, append(append([]byte(`{"Note": "`), bytes.Repeat([]byte("a"), bodyCap)...), `"}`...), "")
		for _, n := range []int{1, 8} {
			var rs []reply
			for i := range n {
				rs = append(rs, encodedReply(sys+"/bomb"+strconv.Itoa(i), "gzip", bomb))
			}
			in := handmade(t, rs)
			var before, after runtime.MemStats
			runtime.GC()
			runtime.ReadMemStats(&before)
			out, r := sanitized(t, in, testKey)
			runtime.ReadMemStats(&after)
			bound := 256<<20 + 256*treeSize(t, in)
			if n == 1 {
				bound = bodyCap / 4 // a refused body is counted, never held
			}
			if grown := after.TotalAlloc - before.TotalAlloc; grown > bound || r.code != 1 {
				t.Errorf("%d bombs: exit %d, %d bytes allocated, bound %d", n, r.code, grown, bound)
			}
			if len(reportOf(t, out).Findings) != n {
				t.Errorf("%d bombs: findings %+v; want one encoded notice each", n, reportOf(t, out).Findings)
			}
		}
	})
}

// taskReplies are a task naming its monitor by token, with the monitor's Location and its own request.
func taskReplies(token string) []reply {
	const task, dir = "/redfish/v1/TaskService/Tasks/7", "/redfish/v1/TaskService/TaskMonitors/"
	monitor := dir + token
	return []reply{
		{task, 200, [][2]string{{"Content-Type", "application/json"}, {"Location", monitor}},
			`{"@odata.type": "#Task.v1_7_0.Task", "Id": "7", "TaskMonitor": "` + monitor + `"}`},
		{monitor, 202, [][2]string{{"Content-Type", "application/json"}}, `{"@odata.type": "#Task.v1_7_0.Task", "Id": "7"}`},
	}
}

// caseMarked says whether p is a marked hex pseudonym of the hex run o, a letter of p wherever o has a letter
// taking that letter's case.
func caseMarked(o, p string) bool {
	upper := func(c byte) bool { return c >= 'A' && c <= 'Z' }
	lower := func(c byte) bool { return c >= 'a' && c <= 'z' }
	if p == o || len(p) != len(o) || strings.Trim(p, "0123456789abcdefABCDEF") != "" ||
		!strings.EqualFold(p[:8], "5a5a5a5a") {
		return false
	}
	for i := range len(o) {
		if upper(o[i]) && lower(p[i]) || lower(o[i]) && upper(p[i]) {
			return false
		}
	}
	return true
}

// nestedVersions holds that the AdditionalVersions keep covers a string directly under a defined member of a
// SoftwareInventory's own AdditionalVersions, and nothing else.
func nestedVersions(t *testing.T) {
	t.Run("only a direct string of a defined member of a SoftwareInventory's AdditionalVersions is kept", func(t *testing.T) {
		const (
			sw   = `"@odata.type": "#SoftwareInventory.v1_15_0.SoftwareInventory"`
			kept = "6.1.0-rv build 4.5.6.7"
		)
		macs := []string{"0E:11:22:33:44:01", "0E:11:22:33:44:02", "0E:11:22:33:44:03", "0E:11:22:33:44:04",
			"0E:11:22:33:44:05", "0E:11:22:33:44:06"}
		in := handmade(t, []reply{
			okJSON(inventory+"/BMC", `{`+sw+`, "AdditionalVersions": {"Kernel": {"Kernel": "`+macs[0]+`"}, "Bootloader": ["`+
				macs[1]+`"], "Microcode": "`+kept+`"}, "Oem": {"Rv": {"AdditionalVersions": {"Kernel": "`+macs[2]+`"}}}}`),
			okJSON(sys, `{"@odata.type": "#ComputerSystem.v1_29_0.ComputerSystem", "Oem": {"Rv": {"AdditionalVersions": `+
				`{"Kernel": "`+macs[3]+`"}}}, "AdditionalVersions": {"Kernel": "`+macs[4]+`"}}`),
			okJSON(inventory+"/BIOS", `{`+sw+`, "AdditionalVersions": "`+macs[5]+`"}`),
		})
		out, r := sanitized(t, in, testKey)
		if left := remaining(t, out, r, macs...); r.code != 0 || len(left) > 0 {
			t.Errorf("exit %d, %q remain; want each collected and replaced", r.code, left)
		}
		if g := stringAt(t, decoded(t, bodyFor(t, out, inventory+"/BMC")), "/AdditionalVersions/Microcode"); g != kept {
			t.Errorf("the defined member's version became %q, want it kept", g)
		}
	})
}

// monitorForms holds that a task monitor's token is the last segment of its path, past a query, a fragment and
// trailing slashes.
func monitorForms(t *testing.T) {
	t.Run("a monitor token before a query, a fragment or a trailing slash is collected", func(t *testing.T) {
		const dir = "/redfish/v1/TaskService/TaskMonitors/"
		tokens := []string{"rvtokenqqqqqqqqqqqqqqqqqqqq", "rvtokenabcdefghijklmnopqrstuvwxyz", "rvtokfragabcdefghijklmnop"}
		urls := []string{dir + tokens[0] + "?x=1", dir + tokens[1] + "//", dir + tokens[2] + "#frag", dir + "7/?x=rvq"}
		var rs []reply
		for i, u := range urls {
			rs = append(rs, okJSON("/redfish/v1/TaskService/Tasks/"+strconv.Itoa(i),
				`{"@odata.type": "#Task.v1_7_0.Task", "Id": "`+strconv.Itoa(i)+`", "TaskMonitor": "`+u+`"}`))
		}
		rs = append(rs, okJSON(sys, `{"Oem": {"Rv": {"Note": "monitor `+strings.Join(tokens, " ")+` done"}}}`))
		out, r, lines := withMap(t, handmade(t, rs))
		for _, tok := range tokens {
			if _, ok := mapEntry(lines, "session", tok); !ok {
				t.Errorf("token %s is not a session original", tok)
			}
		}
		if left := remaining(t, out, r, tokens...); len(left) > 0 {
			t.Errorf("%q remain", left)
		}
		for _, l := range lines {
			if l.Class == "session" && !strings.HasPrefix(l.Original, "rvtok") {
				t.Errorf("a short segment became a session original: %d bytes", len(l.Original))
			}
		}
	})
}

// markedCase holds that a long mixed-case hex original keeps its case, bare and glued after a separator.
func markedCase(t *testing.T) {
	t.Run("mixed-case hex originals of 32 and more keep their case and give no base64 finding", func(t *testing.T) {
		const h = "DeadBeefDeadBeefDeadBeefDeadBeefDeadBeef0123"
		values := []string{"9e3779B97f4a7c15F39cc0605cedc2aa9e3779B9",
			"9e3779B97f4a7c15F39cc0605cedc2aa9e3779B97f4a7c15F39cc0605cedc2aa",
			"ABCDEFabcdefABCDEFabcdefABCDEFabcdefABCDEF", "aBcDeFaB12345678901234567890123456789012", h}
		glued := []string{"sha1=" + h, "checksum=DEADBEEFdeadbeefDEADBEEFdeadbeef"}
		var parts []string
		for _, v := range append(values, glued...) {
			parts = append(parts, quoted(v))
		}
		in := small(t, nil, jsonAt(sys, `{"Oem": {"Rv": {"V": [`+strings.Join(parts, ", ")+`]}}}`))
		out, r, lines := withMap(t, in)
		if r.code != 0 {
			t.Errorf("exited %d with findings %+v; want 0", r.code, reportOf(t, out).Findings)
		}
		for _, v := range append(values, "DEADBEEFdeadbeefDEADBEEFdeadbeef") {
			l, ok := mapEntry(lines, "serial", v)
			if !ok || !caseMarked(v, l.Pseudonym) || !strings.ContainsAny(l.Pseudonym, "ABCDEF") {
				t.Errorf("%s became %q (%v); want the marked form in its case", v, l.Pseudonym, ok)
			}
		}
	})
}

// ruleForm holds that a value a rule classes and the shape scan also collects takes the rule's form, whichever
// is read first.
func ruleForm(t *testing.T) {
	t.Run("a hex value both classed and shaped takes the rule's form in either order", func(t *testing.T) {
		const h = "9e3779b97f4a7c15f39cc0605cedc2aa"
		serial, note := `{"SerialNumber": "`+h+`"}`, `{"Oem": {"Rv": {"Note": "sn `+h+` ok"}}}`
		var got []string
		for _, rs := range [][]reply{{okJSON(sys, serial), okJSON(sys+"/a", note)},
			{okJSON(sys+"/a", note), okJSON(sys, serial)}} {
			_, r, lines := withMap(t, handmade(t, rs))
			l, ok := mapEntry(lines, "serial", h)
			if !ok || r.code != 0 || strings.HasPrefix(l.Pseudonym, "5a5a5a5a") || l.Shaped {
				t.Errorf("exit %d, line %+v; want the rule's form", r.code, l)
			}
			got = append(got, l.Pseudonym)
		}
		if got[0] != got[1] {
			t.Errorf("pseudonyms %q depend on the order read", got)
		}
	})
}

// fullNetworks holds that more unclassed addresses than the reserved networks hold are reported, not refused,
// while as many classed ones are still refused.
func fullNetworks(t *testing.T) {
	t.Run("unclassed addresses past the reserved networks are reported; classed ones still refuse", func(t *testing.T) {
		var quads []string
		for i := range 600 {
			quads = append(quads, fmt.Sprintf("10.%d.%d.%d", 1+i/250/250, i/250%250, i%250+1))
		}
		out, r := sanitized(t, small(t, nil, jsonAt(sys, classify("Description", strings.Join(quads, " ")))), testKey)
		if f := placesIn(reportOf(t, out), fileOf(t, out, sys), "/Description"); r.code != 1 || len(f) != len(quads) {
			t.Errorf("exit %d, %d findings; want 1 and one for each address", r.code, len(f))
		}
		var classed []string
		for _, q := range quads {
			classed = append(classed, `{"Address": "`+q+`"}`)
		}
		in := small(t, nil, jsonAt(sys, `{"IPv4Addresses": [`+strings.Join(classed, ", ")+`]}`))
		r = runSanitize(t, "--in", in, "--out", filepath.Join(t.TempDir(), "out"), "--key", keyFile(t, testKey))
		if r.code != 2 {
			t.Errorf("classed addresses past the networks exited %d, want 2", r.code)
		}
	})
}

// clearedGuards holds that a version in log entries the run drops gives no guard, so the same quad elsewhere is
// replaced; with the entries kept it stays as the version.
func clearedGuards(t *testing.T) {
	t.Run("a version only in dropped log entries guards nothing", func(t *testing.T) {
		const quad = "10.20.30.70"
		rs := []reply{okJSON("/redfish/v1/Managers/1/LogServices/Log/Entries", `{"@odata.type": `+
			`"#LogEntryCollection.LogEntryCollection", "Members": [{"@odata.type": "#LogEntry.v1_0_0.LogEntry", "Id": "1", `+
			`"OemVersion": "`+quad+`"}], "Members@odata.count": 1}`),
			okJSON(sys, `{"Oem": {"Rv": {"Note": "peer `+quad+` up"}}}`)}
		out, r := sanitized(t, handmade(t, rs), testKey)
		if left := remaining(t, out, r, quad); r.code != 0 || len(left) > 0 {
			t.Errorf("exit %d, %q remain; want the quad collected and replaced", r.code, left)
		}
		out, r = sanitized(t, handmade(t, rs), testKey, "--keep-logs")
		if g := stringAt(t, decoded(t, bodyFor(t, out, sys)), "/Oem/Rv/Note"); r.code != 0 || g != "peer "+quad+" up" {
			t.Errorf("with the entries kept: exit %d, the note became %q; want it kept as a version", r.code, g)
		}
	})
}

// verifiedFiles are the body files verify's open findings name, from what it printed.
func verifiedFiles(v ran) map[string]bool {
	out := map[string]bool{}
	for _, l := range strings.Split(v.stderr, "\n") {
		rest, ok := strings.CutPrefix(l, "tyto capture verify: finding in ")
		file, _, cut := strings.Cut(rest, " at ")
		if f, err := strconv.Unquote(file); ok && cut && err == nil {
			out[f] = true
		}
	}
	return out
}

// sameVerdict holds that sanitize and verify on its output exit alike with findings in the same files.
func sameVerdict(t *testing.T, out string, r ran) {
	t.Helper()
	v := runVerify(t, "--in", out)
	files := map[string]bool{}
	for _, f := range reportOf(t, out).Findings {
		files[f.File] = true
	}
	if got := verifiedFiles(v); v.code != r.code || len(got) != len(files) {
		t.Errorf("sanitize exited %d with findings in %v, verify %d in %v; want the same", r.code, files, v.code, got)
	}
}

// pageLength holds that the output's length decides a page's notice as verify decides it, and that a page the input
// read differently is reported too.
func pageLength(t *testing.T) {
	t.Run("a page's notice is decided by its output as verify decides it; a page the input read otherwise is reported",
		func(t *testing.T) {
			pad := func(n int, s string) string { return s + strings.Repeat("x", n-len(s)) }
			grows := page(sys+"/404", 404, "text/html", pad(4090, "<html>see http://rvab.example/ "))
			out, r := sanitized(t, handmade(t, []reply{grows}), testKey)
			if len(bodyFor(t, out, sys+"/404")) <= 4096 {
				t.Fatal("the page does not grow past the limit")
			}
			if report := reportOf(t, out); r.code != 1 || !noticed(report, fileOf(t, out, sys+"/404"), "not-json") ||
				report.Counts.ErrorPages != 1 {
				t.Errorf("a page that grows: exit %d, findings %+v, %d error pages; want its notice, counted as read",
					r.code, report.Findings, report.Counts.ErrorPages)
			}
			sameVerdict(t, out, r)
			shrinks := page(sys+"/405", 405, "text/html",
				pad(4100, "<html>see http://rvuser:rvpassw0rdlong1234567890@198.51.100.7/ "))
			out, r = sanitized(t, handmade(t, []reply{shrinks}), testKey)
			if len(bodyFor(t, out, sys+"/405")) > 4096 {
				t.Fatal("the page does not shrink under the limit")
			}
			if report := reportOf(t, out); r.code != 1 || !noticed(report, fileOf(t, out, sys+"/405"), "not-json") {
				t.Errorf("a page that shrinks: exit %d, findings %+v; want the input's notice", r.code, report.Findings)
			}
			out, r = sanitized(t, handmade(t, []reply{page(sys+"/406", 404, "text/plain", "not found: rvab.example")}), testKey)
			if r.code != 0 {
				t.Errorf("a small page exited %d, want 0", r.code)
			}
			sameVerdict(t, out, r)
		})
}

// listedParents holds that a listed public host is never rewritten through the parent of an unlisted sibling.
func listedParents(t *testing.T) {
	t.Run("a listed host stays whole beside an unlisted sibling", func(t *testing.T) {
		const listed = "http://redfish.dmtf.org/schemas/v1/x.json"
		in := small(t, nil, jsonAt(sys, classify("Description", "see http://rvsub.dmtf.org/x", "Comment", listed)))
		out, r := sanitized(t, in, testKey)
		if g := stringAt(t, decoded(t, bodyFor(t, out, sys)), "/Comment"); g != listed {
			t.Errorf("the listed host's URL became %q", g)
		}
		if left := remaining(t, out, r, "rvsub"); len(left) > 0 {
			t.Errorf("the unlisted sibling remains")
		}
	})
}

// imageForms holds that an address with a port, and a user and host before a colon, start an image value as its
// host, and the image original is the path after them.
func imageForms(t *testing.T) {
	t.Run("an image's address with a port, or user and host before a colon, is its host", func(t *testing.T) {
		const vm = "/redfish/v1/Managers/1/VirtualMedia/CD"
		vmT := `"@odata.type": "#VirtualMedia.v1_6_0.VirtualMedia"`
		images := []string{"10.20.30.50:8080/rvdir3/rvc.iso", "rvuser7@rvhost7.corp.example:rvdir7/rvg.iso"}
		var rs []reply
		for i, v := range images {
			rs = append(rs, okJSON(vm+strconv.Itoa(i), `{`+vmT+`, "Image": "`+v+`"}`))
		}
		rs = append(rs, okJSON(manager, classify("FirmwareVersion", "10.20.30.50")))
		out, r, lines := withMap(t, handmade(t, rs))
		if r.code != 0 {
			t.Errorf("exited %d with findings %+v; want 0", r.code, reportOf(t, out).Findings)
		}
		if left := remaining(t, out, r, "10.20.30.50", "rvuser7", "rvhost7", "rvdir3", "rvdir7"); len(left) > 0 {
			t.Errorf("%q remain", left)
		}
		for _, p := range []string{"rvdir3/rvc.iso", "rvdir7/rvg.iso"} {
			if l, ok := mapEntry(lines, "name", p); !ok || l.Shape != "image" {
				t.Errorf("the path after the host is no image original: %+v", l)
			}
		}
		if g := stringAt(t, decoded(t, bodyFor(t, out, vm+"0")), "/Image"); !strings.Contains(g, ":8080/") {
			t.Errorf("the port is not kept: %q", g)
		}
	})
}

// guidBoundary holds that a vendor node's name is a whole word: a GUID after a longer name is collected.
func guidBoundary(t *testing.T) {
	t.Run("a GUID after a name that ends in VenHw is collected; after VenHw it is not", func(t *testing.T) {
		const g1, g2 = "5c3f9a1e-7d2b-4e8f-9a0c-1b2d3e4f5a61", "5c3f9a1e-7d2b-4e8f-9a0c-1b2d3e4f5a62"
		in := small(t, nil, jsonAt(sys, classify("Description", "xVenHw("+g1+")", "Comment", "PciRoot(0x0)/VenHw("+g2+")")))
		out, r := sanitized(t, in, testKey)
		doc := decoded(t, bodyFor(t, out, sys))
		if left := remaining(t, out, r, g1); r.code != 0 || len(left) > 0 {
			t.Errorf("exit %d, %q remain; want the GUID collected", r.code, left)
		}
		if g := stringAt(t, doc, "/Comment"); g != "PciRoot(0x0)/VenHw("+g2+")" {
			t.Errorf("the vendor node became %q", g)
		}
	})
	t.Run("an IPMI table's vendor GUID is not collected; one in another node is", func(t *testing.T) {
		const g1, g2 = "5c3f9a1e-7d2b-4e8f-9a0c-1b2d3e4f5a63", "5c3f9a1e-7d2b-4e8f-9a0c-1b2d3e4f5a64"
		in := ipmiDir(t, map[string]string{"sdr": "Boot Path        | PciRoot(0x0)/VenHw(" + g1 + ") | ok\n" +
			"Boot Disk        | HD(1,GPT," + g2 + ") | ok\n"})
		out, r, lines := withMap(t, in)
		if holdsOriginal(lines, g1) || !holdsOriginal(lines, g2) {
			t.Errorf("map %+v; want only the GUID outside the vendor node", lines)
		}
		sdr := string(readFile(t, filepath.Join(out, "sdr")))
		if left := remaining(t, out, r, g2); len(left) > 0 || !strings.Contains(sdr, g1) {
			t.Errorf("the vendor GUID is not kept, or %q remain", left)
		}
	})
}

// bracketedText holds that a log line starting with a bracketed number or date is text, not JSON.
func bracketedText(t *testing.T) {
	t.Run("bracketed numbers and dates start no JSON; cut-off arrays of numbers do", func(t *testing.T) {
		args := []string{"[1] fan low", "{0} restarted", "[2026-11-28] boot", "[1, 2", "[3]x"}
		in := small(t, nil, jsonAt(logEntry, logBody("[7] text", args...)))
		out, _ := sanitized(t, in, testKey, "--keep-logs")
		report, file := reportOf(t, out), fileOf(t, out, logEntry)
		for i, want := range []bool{false, false, false, true, false} {
			if got := len(placesIn(report, file, "/MessageArgs/"+strconv.Itoa(i))) > 0; got != want {
				t.Errorf("%q: notice %v, want %v", args[i], got, want)
			}
		}
		if len(placesIn(report, file, "/Message")) > 0 {
			t.Errorf("%q has a notice", "[7] text")
		}
	})
}

// imageOutside holds that an Image member outside VirtualMedia names no image.
func imageOutside(t *testing.T) {
	t.Run("an Image member outside VirtualMedia is no image original", func(t *testing.T) {
		in := handmade(t, []reply{
			okJSON(sys, `{"@odata.type": "#ComputerSystem.v1_29_0.ComputerSystem", "Oem": {"Rv": {"B": {"Image": "primary"}, `+
				`"Note": "primary image active"}}}`),
			okJSON("/redfish/v1/Chassis/1", `{"@odata.type": "#Chassis.v1_20_0.Chassis", "Id": "1", "Name": "primary"}`),
			okJSON("/redfish/v1/Managers/1/VirtualMedia/CD1", `{"@odata.type": "#VirtualMedia.v1_6_0.VirtualMedia", `+
				`"Image": "rvimages/rvboot.iso"}`),
		})
		out, _, lines := withMap(t, in)
		for _, l := range lines {
			if l.Shape == "image" && l.Original != "rvimages/rvboot.iso" {
				t.Errorf("an image original from outside VirtualMedia: %d bytes", len(l.Original))
			}
		}
		if _, ok := mapEntry(lines, "name", "rvimages/rvboot.iso"); !ok {
			t.Error("the VirtualMedia image is no original")
		}
		if g := stringAt(t, decoded(t, bodyFor(t, out, "/redfish/v1/Chassis/1")), "/Name"); g != "primary" {
			t.Errorf("a chassis name became %q", g)
		}
	})
}

// absoluteImages holds that a scheme-less image whose path after the host is absolute has its host and user
// collected as the relative form does.
func absoluteImages(t *testing.T) {
	t.Run("an image's user and host before a colon and an absolute path are collected", func(t *testing.T) {
		const vm = "/redfish/v1/Managers/1/VirtualMedia/CD"
		vmT := `"@odata.type": "#VirtualMedia.v1_6_0.VirtualMedia"`
		images := []string{"rv.user9@rvhost9.corp.example:/rvdir9/rvi.iso", "rvuser8@rvhost8.corp.example:/rvdir8/rvh.iso",
			"rvuser7@10.20.30.77:/rvdir7/rvg.iso", "rvhost6.corp.example:/rvdir6/rvf.iso"}
		rs := []reply{okJSON(manager, classify("HostName", "rvbmc.corp.example"))}
		for i, v := range images {
			rs = append(rs, okJSON(vm+string(rune('0'+i)), `{`+vmT+`, "Image": "`+v+`"}`))
		}
		out, r, lines := withMap(t, handmade(t, rs))
		if left := remaining(t, out, r, "rv.user9", "rvuser8", "rvuser7", "rvhost9", "rvhost8", "rvhost6",
			"10.20.30.77", "rvdir9", "rvdir6"); r.code != 0 || len(left) > 0 {
			t.Errorf("exit %d, %q remain; want users, hosts and paths replaced", r.code, left)
		}
		for _, p := range []string{"rvdir9/rvi.iso", "rvdir6/rvf.iso"} {
			if l, ok := mapEntry(lines, "name", p); !ok || l.Shape != "image" {
				t.Errorf("the path after the host is no image original: %+v", l)
			}
		}
		if _, ok := mapEntry(lines, "account", "rvuser8"); !ok {
			t.Error("the user is no account original")
		}
	})
}

// exactVersions holds that only the exact names of AdditionalVersions and its members are kept.
func exactVersions(t *testing.T) {
	t.Run("AdditionalVersions is kept only under its exact name and its members' exact names", func(t *testing.T) {
		const sw = `"@odata.type": "#SoftwareInventory.v1_15_0.SoftwareInventory"`
		macs := []string{"0E:11:22:33:44:11", "0E:11:22:33:44:12", "0E:11:22:33:44:13"}
		in := handmade(t, []reply{
			okJSON(inventory+"/A", `{`+sw+`, "additionalversions": {"Kernel": "`+macs[0]+`"}}`),
			okJSON(inventory+"/B", `{`+sw+`, "Rv.AdditionalVersions": {"Kernel": "`+macs[1]+`"}}`),
			okJSON(inventory+"/C", `{`+sw+`, "AdditionalVersions": {"kernel": "`+macs[2]+`"}}`),
		})
		out, r := sanitized(t, in, testKey)
		if left := remaining(t, out, r, macs...); r.code != 0 || len(left) > 0 {
			t.Errorf("exit %d, %q remain; want each collected and replaced", r.code, left)
		}
	})
}

// monitorParameters holds that a monitor token before a path parameter is collected.
func monitorParameters(t *testing.T) {
	t.Run("a monitor token before a path parameter is collected", func(t *testing.T) {
		const token = "rvtokenabcdefghijklmnopqrstuvwxyz1"
		in := handmade(t, []reply{okJSON("/redfish/v1/TaskService/Tasks/1", `{"@odata.type": "#Task.v1_7_0.Task", "Id": "1", `+
			`"TaskMonitor": "/redfish/v1/TaskService/TaskMonitors/`+token+`;jsessionid=rvsess1"}`)})
		out, r, lines := withMap(t, in)
		if _, ok := mapEntry(lines, "session", token); !ok || r.code != 0 || len(remaining(t, out, r, token)) > 0 {
			t.Errorf("exit %d, map %+v; want the token a session original and replaced", r.code, lines)
		}
	})
}

// unreplaced holds that a classed value is collected as it reads once its URLs' query values are redacted, so the
// whole value is replaced; one the sweep still does not replace where it was classed is a finding there.
func unreplaced(t *testing.T) {
	t.Run("a classed value with a query is replaced whole; one left unreplaced where classed is a finding", func(t *testing.T) {
		const host = "http://rvhost24501.example/rvpath?x=rvq24501value"
		in := small(t, nil, jsonAt(sys, classify("SerialNumber", "/rv?k=RVSER24501", "HostName", host)))
		out, r := sanitized(t, in, testKey)
		doc := decoded(t, bodyFor(t, out, sys))
		if left := remaining(t, out, r, "RVSER24501", "rvhost24501", "rvpath", "rvq24501value", "/rv?k"); r.code != 0 ||
			len(left) > 0 {
			t.Errorf("exit %d, findings %+v, %q remain; want each value replaced whole", r.code, reportOf(t, out).Findings,
				left)
		}
		if g := stringAt(t, doc, "/HostName"); strings.Contains(g, "?") || strings.Contains(g, "redacted") {
			t.Errorf("the host name became %q, want it replaced whole", g)
		}
		out, r = sanitized(t, small(t, nil, jsonAt(sys, classify("HostName", "https://Chassis/rvdir24502?q=rvq24502"))), testKey)
		if f := placesIn(reportOf(t, out), fileOf(t, out, sys), "/HostName"); r.code != 1 || len(f) != 1 ||
			f[0].Kind != "kept" {
			t.Errorf("exit %d, findings %+v; want one kept finding at the classed place", r.code, f)
		}
	})
}

// invalidMail holds that an address on .invalid is exempt only when it is all pseudonym forms, so an original left
// beside a drawn domain is reported.
func invalidMail(t *testing.T) {
	t.Run("an e-mail address on .invalid is exempt only in pseudonym form", func(t *testing.T) {
		for v, want := range map[string]int{"rvjsmith@dom-1234abcd.invalid": 1,
			"user-1234abcd@rvlabel.dom-1234abcd.invalid": 1, "user-1234abcd@host-1234abcd.dom-1234abcd.invalid": 0} {
			out, r := sanitized(t, small(t, nil, jsonAt(sys, classify("Description", "mail "+v))), testKey)
			if r.code != want {
				t.Errorf("%s: exit %d with %+v, want %d", v, r.code, reportOf(t, out).Findings, want)
			}
		}
	})
}

// gluedGUID holds that a GUID glued to a prefix in a boot order gives no bare MAC.
func gluedGUID(t *testing.T) {
	t.Run("a GUID glued to a prefix in a boot order is no bare MAC", func(t *testing.T) {
		const order = "Boot0001 x-9C1E5A37-2B4D-4F68-8A0B-3C5D7E9F2201 y"
		_, _, lines := withMap(t, small(t, nil, jsonAt(sys, `{"Boot": {"BootOrder": ["`+order+`"]}}`)))
		for _, l := range lines {
			if l.Class == "mac" {
				t.Errorf("a MAC original from the GUID: %d bytes", len(l.Original))
			}
		}
	})
}

// etagBlank holds that a body's first member dropped as an ETag leaves no blank before the next.
func etagBlank(t *testing.T) {
	t.Run("a dropped first ETag member leaves no blank before the next member", func(t *testing.T) {
		in := small(t, nil, jsonAt(sys, `{"@odata.etag": "W/\"rvtag24501\"", "SerialNumber": "RVSER24503"}`))
		out, _ := sanitized(t, in, testKey, "--drop-etags")
		if b := string(bodyFor(t, out, sys)); !strings.HasPrefix(b, `{"SerialNumber"`) {
			t.Errorf("the body became %q", b)
		}
	})
}

// classedCopies holds that every copy of a classed URL with a query is replaced whole: as written, percent-encoded
// inside another URL and with no scheme.
func classedCopies(t *testing.T) {
	t.Run("copies of a classed URL with a query are replaced whole, encoded or with no scheme", func(t *testing.T) {
		const value = "https://rvhost42.corp.example/rvp42/x?q=rvsecret42q"
		copies := []string{"see " + value, "https://rvother.example/fwd/" + url.PathEscape(value),
			"bare rvhost42.corp.example/rvp42/x?q=rvsecret42q here", "frag " + value + "#rvfrag42"}
		in := small(t, nil, jsonAt(manager, classify("HostName", value)),
			jsonAt(sys, jsonText(t, map[string]any{"Oem": map[string]any{"Rv": map[string]any{"Notes": copies}}})))
		out, r := sanitized(t, in, testKey)
		if left := remaining(t, out, r, "rvhost42", "rvp42", "rvsecret42q"); r.code != 0 || len(left) > 0 {
			t.Errorf("exit %d, findings %+v, %q remain", r.code, reportOf(t, out).Findings, left)
		}
	})
}

// upperMail holds that a pseudonym e-mail address in upper case is no finding.
func upperMail(t *testing.T) {
	t.Run("a pseudonym e-mail address in upper case is no finding", func(t *testing.T) {
		in := small(t, nil, jsonAt(sys, classify("Description", "mail USER-1234ABCD@HOST-1234ABCD.DOM-1234ABCD.INVALID")))
		if out, r := sanitized(t, in, testKey); r.code != 0 {
			t.Errorf("exit %d with %+v, want 0", r.code, reportOf(t, out).Findings)
		}
	})
}

// imageQueries holds that an image's path parameters and the query of a scheme-less image are redacted, and the
// path replaced, with no finding.
func imageQueries(t *testing.T) {
	t.Run("an image's path parameters and a scheme-less image's query are redacted, its path replaced", func(t *testing.T) {
		const vm = "/redfish/v1/Managers/1/VirtualMedia/CD"
		vmT := `"@odata.type": "#VirtualMedia.v1_6_0.VirtualMedia"`
		images := []string{"https://rvh37.corp.example/rvd37/rv37.iso;type=a",
			"rvh35.corp.example:/rvd35/rv35.iso?token=rvt35secret"}
		var rs []reply
		for i, v := range images {
			rs = append(rs, okJSON(vm+strconv.Itoa(i), `{`+vmT+`, "Image": "`+v+`"}`))
		}
		out, r := sanitized(t, handmade(t, rs), testKey)
		if left := remaining(t, out, r, "rvd37", "rvd35", "rvt35secret", "rvh35", "rvh37"); r.code != 0 || len(left) > 0 {
			t.Errorf("exit %d, findings %+v, %q remain", r.code, reportOf(t, out).Findings, left)
		}
	})
}

// classedDocument holds that a classed value holding JSON is replaced whole.
func classedDocument(t *testing.T) {
	t.Run("a classed value holding JSON with a URL is replaced whole", func(t *testing.T) {
		in := small(t, nil, jsonAt(sys, classify("HostName", `{"u": "https://rvh53.example/rvp53/x?q=rvs53secret"}`)))
		out, r := sanitized(t, in, testKey)
		if left := remaining(t, out, r, "rvh53", "rvp53", "rvs53secret"); r.code != 0 || len(left) > 0 {
			t.Errorf("exit %d, findings %+v, %q remain", r.code, reportOf(t, out).Findings, left)
		}
	})
}

func TestCodedLines(t *testing.T) {
	t.Run("T-SAN-286", func(t *testing.T) {
		// A capture writes a coded body decoded, naming its coding on its line: the output line names it too, so that
		// what serves the capture sends the body as the unit did.
		rs := []reply{okJSON(sys, `{"Id": "1"}`), okJSON(sys+"/Bios", `{"Id": "Bios"}`)}
		out, r := sanitized(t, handmadeCoded(t, map[string]string{sys: "gzip"}, rs), testKey)
		if r.code != 0 {
			t.Fatalf("sanitize exited %d", r.code)
		}
		d := openCapture(t, out)
		for _, c := range []struct{ url, coding string }{{sys, "gzip"}, {sys + "/Bios", ""}} {
			if got := d.Requests[lineOf(t, d, c.url)].Body.Coding; got != c.coding {
				t.Errorf("%s: the output line names coding %q, want %q", c.url, got, c.coding)
			}
		}
	})
}

func TestGluedOriginals(t *testing.T) {
	t.Run("T-SAN-287", func(t *testing.T) {
		const (
			serial, mac, bare, password = "RVGLUE7Q42", "02:00:00:5A:7E:91", "0200005A7E91", "Rv7pw3secret"
			decimal, host, word, v6     = "02:00:00:12:34:56", "rvgl.lab.example", "admin", "2001:db8:77::5"
			short, letters, digits      = "Xy7k9", "hunterlemon", "8675309"
			label, prefix, inner, part  = "rvquill", "rvquil", "rvmarlin", "vmarli"
			six, sixDigits, escaped     = "public", "123456", "Wq5escaped9"
			account, secretFirst, many  = "quietharbor", "stillmeadow", "Zq81fz"
		)
		type glued struct {
			url, text, matcher string
			at                 []int
		}
		cases := []glued{
			{sys + "/a", "unit" + serial + "rev PN " + serial + "7 SN" + serial, "kept-serial", []int{4, 21, 35}},
			{sys + "/b", "node" + bare + "x bmc" + bare, "kept-mac", []int{4, 21}},
			{sys + "/c", "cfg" + password + "end", "kept-secret", []int{3}},
			{sys + "/d", "nic020000123456x", "kept-mac", []int{3}},
			// A secret is reported glued whatever its length or shape.
			{sys + "/f", "pfx" + short + "sfx", "kept-secret", []int{3}},
			{sys + "/g", "qq" + letters + "jj", "kept-secret", []int{2}},
			{sys + "/h", "pin" + digits + "w", "kept-secret", []int{3}},
			// A longer name glued there, which is not reported, hides no secret.
			{sys + "/i", "dev" + label + "ok", "kept-secret", []int{3}},
			{sys + "/j", "box" + inner + "zz", "kept-secret", []int{4}},
			// A MAC inside a name glued there is reported with it, as one.
			{sys + "/k", "qv" + "rvbmc" + bare + "z", "kept-name", []int{2}},
			// Six letters alone or six digits alone are reported glued, as one written percent-escaped is.
			{sys + "/l", "x" + six + "y", "kept-secret", []int{1}},
			{sys + "/m", "pn" + sixDigits + "q", "kept-secret", []int{2}},
			{sys + "/n", "ab" + "Wq5%65scaped9" + "c", "kept-secret", []int{2}},
			// A text collected as a secret is judged as one, whichever class collected it first.
			{sys + "/o", "u" + account + "v", "kept-secret", []int{1}},
			{sys + "/p", "u" + secretFirst + "v", "kept-secret", []int{1}},
			// Past 64 places of one original, the rest are one finding, at the first of them.
			{sys + "/q", strings.Repeat("q"+many+"q ", 200), "kept-secret", manyAt(65)},
			// A short name part, a word and an address a further digit or group continues into another stand inside
			// other text by chance: none is reported.
			{sys + "/e", "rvglServers " + word + "istrator " + v6 + "1 w" + v6 + ":9", "", nil},
		}
		collected := map[string]string{sys + "/a": classify("SerialNumber", serial), sys + "/b": classify("MACAddress", mac),
			sys + "/c": classify("Password", password), sys + "/d": classify("MACAddress", decimal),
			sys + "/e": classify("HostName", host, "Password", word, "Address", v6),
			sys + "/f": classify("Password", short), sys + "/g": classify("Password", letters),
			sys + "/h": classify("Password", digits), sys + "/i": classify("HostName", label+".lab.example", "Password", prefix),
			sys + "/j": classify("HostName", inner+".lab.example", "Password", part),
			sys + "/k": classify("HostName", "rvbmc"+bare+".lab.example", "MACAddress", mac),
			sys + "/l": classify("Password", six), sys + "/m": classify("Password", sixDigits),
			sys + "/n": classify("Password", escaped), sys + "/o": classify("UserName", account, "Password", account),
			sys + "/p": classify("Password", secretFirst, "UserName", secretFirst), sys + "/q": classify("Password", many)}
		// Where the replacements below miss, each original standing apart.
		apartOf := map[string]string{sys + "/l": "x " + six + " y", sys + "/m": "pn " + sixDigits + " q",
			sys + "/n": "ab " + escaped + " c", sys + "/o": "u " + account + " v", sys + "/p": "u " + secretFirst + " v",
			sys + "/q": strings.Repeat("q "+many+" q ", 200)}
		// Glued, a body whose type and URL hold the serial, whose ETag the run drops, so that the report lists both.
		tagged := sys + "/Tag" + serial + "z"
		// A log entry is dropped, and the report lists its URL.
		build := func(entry string, desc func(glued) string) string {
			rs := []served{jsonAt(sys+"/LogServices/Log/Entries/"+entry, `{"@odata.type": "#LogEntry.v1_15_0.LogEntry"}`)}
			if entry != serial {
				rs = append(rs, served{tagged, `{"@odata.type":"#Tag.v1_0_0.Tag` + serial + `z","SerialNumber":"` + serial + `"}`,
					[][2]string{{"Content-Type", "application/json"}, {"ETag", `"rv1"`}}})
			}
			for _, c := range cases {
				body := strings.TrimSuffix(collected[c.url], "}") + `,"Description":` + quoted(desc(c)) + "}"
				rs = append(rs, jsonAt(c.url, body))
			}
			return small(t, nil, rs...)
		}
		needles := []string{serial, bare, mac, password, "020000123456", short, letters, digits, prefix, part, six, sixDigits,
			escaped, account, secretFirst, many}

		// Each original standing apart is replaced, with no finding.
		apart, r := sanitized(t, build(serial, func(c glued) string {
			if a, ok := apartOf[c.url]; ok {
				return a
			}
			return strings.NewReplacer("unit", "unit ", "rev", " rev", "PN ", "PN ", "7 SN", " 7 SN ", "node", "node ",
				"x bmc", " x bmc ", "cfg", "cfg ", "end", " end", "nic", "nic ", "6x", "6 x", "Servers", " Servers",
				"istrator", " istrator", v6+"1", v6+" 1", "pfx", "pfx ", "sfx", " sfx", "qq", "qq ", "jj", " jj", "pin", "pin ",
				"9w", "9 w", "dev", "dev ", "ok", " ok", "w2", "w 2", "box", "box ", "zz", " zz", "qv", "qv ",
				"1z", "1 z").Replace(c.text)
		}), testKey)
		if left := remaining(t, apart, r, needles...); r.code != 0 || len(left) > 0 || len(reportOf(t, apart).Findings) > 0 {
			t.Errorf("standing apart: exit %d, %q remain, findings %+v; want 0, none and none", r.code, left,
				reportOf(t, apart).Findings)
		}

		// Glued to a letter or digit, each is left in place and reported where it stands, by class alone.
		in := build("e"+serial, func(c glued) string { return c.text })
		out, r := sanitized(t, in, testKey, "--drop-etags")
		if r.code != 1 {
			t.Errorf("glued: exited %d, want 1", r.code)
		}
		if _, err := os.Stat(filepath.Join(out, "UNSANITIZED")); err != nil {
			t.Errorf("glued: the output is not marked: %v", err)
		}
		report := reportOf(t, out)
		var lines []waiverLine
		for _, c := range cases {
			file := fileOf(t, out, c.url)
			if g := stringAt(t, decoded(t, bodyFor(t, out, c.url)), "/Description"); g != c.text {
				t.Errorf("%s: the glued text became %q, want it left as it was", c.url, g)
			}
			var at []int
			for _, f := range report.Findings {
				if f.File != file {
					continue
				}
				const more = "and more places of the same original, counted in this finding"
				if wantMore := c.url == sys+"/q" && f.Offset == manyAt(65)[64]; wantMore != (f.Context == more) {
					t.Errorf("%s: finding %+v; want only the one at offset %d to count the rest", c.url, f, manyAt(65)[64])
				}
				if f.Pointer != "/Description" || f.Kind != "kept" || f.Matcher != c.matcher {
					t.Errorf("%s: finding %+v; want only %s at /Description", c.url, f, c.matcher)
					continue
				}
				at = append(at, f.Offset)
				lines = append(lines, waiverLine{File: f.File, Pointer: f.Pointer, Offset: f.Offset, Matcher: f.Matcher,
					Reason: "glued"})
			}
			if slices.Sort(at); !slices.Equal(at, c.at) {
				t.Errorf("%s: kept at %v, want %v", c.url, at, c.at)
			}
		}
		for _, f := range report.Findings {
			if f.File == fileOf(t, out, tagged) || f.File == "requests.jsonl" {
				lines = append(lines, waiverLine{File: f.File, Pointer: f.Pointer, Offset: f.Offset, Matcher: f.Matcher,
					Reason: "glued"})
			}
		}
		raw, err := os.ReadFile(defaultReport(out))
		if err != nil {
			t.Fatal(err)
		}
		var etags struct{ DroppedETags []struct{ URL string } }
		if err := json.Unmarshal(raw, &etags); err != nil || len(etags.DroppedETags) != 1 {
			t.Errorf("glued: droppedETags %+v (%v), want the tagged body's URL alone", etags.DroppedETags, err)
		}
		for _, n := range needles {
			if strings.Contains(strings.ToLower(string(raw)+r.text()), strings.ToLower(n)) {
				t.Errorf("the report or what the run printed shows the original %q", n)
			}
		}

		// A word, or a secret shorter than six of letters alone or digits alone, glued is as common as one: none is
		// reported.
		var common []served
		for i, v := range []string{"root", "pass", "key", "12", "0", "a", "lemon", "54321"} {
			common = append(common, jsonAt(fmt.Sprintf("%s/Common%d", sys, i), strings.TrimSuffix(classify("Password", v), "}")+
				`,"Description":`+quoted("x"+v+"z")+"}"))
		}
		if out, r := sanitized(t, small(t, nil, common...), testKey); r.code != 0 || len(reportOf(t, out).Findings) > 0 {
			t.Errorf("common secrets glued: exit %d, findings %+v; want 0 and none", r.code, reportOf(t, out).Findings)
		}

		// A certificate's subject and issuer keep what their sweep leaves in an attribute's type, or in a subject that
		// is no distinguished name, and report it where it stands; so does a string whose private key, before the
		// original, is redacted, and one inside the key goes with it; a string that holds JSON reports each where it
		// stands in the string, once.
		const key = "-----BEGIN PRIVATE KEY-----\nMIIBVQIB" + password + "ADANBgkqhkiG9w0BAQEFAASC\n-----END PRIVATE KEY-----\n"
		dn := small(t, func(c *capdir.Capture) {
			c.TLS.Subject, c.TLS.Issuer = "CN=ok,abc"+bare, "q"+password+"z=ok"
		}, jsonAt(sys, classify("MACAddress", mac, "Password", password, "SerialNumber", serial)),
			jsonAt(sys+"/Key", `{"Description":`+quoted(key+"u"+password+"v")+"}"),
			jsonAt(sys+"/Embedded", `{"Description":`+quoted(`{"Note": "ab`+serial+`x", "More": "q`+serial+`z", `+
				`"Link": "https://rv:Qp4wordz@bmc.example/x", "Role": "`+word+`"}`)+"}"),
			jsonAt(sys+"/Word", classify("Password", word)))
		dnOut, r := sanitized(t, dn, testKey)
		got := openCapture(t, dnOut).Capture.TLS
		keyed := stringAt(t, decoded(t, bodyFor(t, dnOut, sys+"/Key")), "/Description")
		embedded := stringAt(t, decoded(t, bodyFor(t, dnOut, sys+"/Embedded")), "/Description")
		want := map[reportFinding]bool{
			{File: "capture.json", Pointer: "/tls/subject", Offset: strings.Index(got.Subject, bare), Matcher: "kept-mac"}: true,
			{File: "capture.json", Pointer: "/tls/issuer", Offset: strings.Index(got.Issuer, password),
				Matcher: "kept-secret"}: true,
			{File: fileOf(t, dnOut, sys+"/Key"), Pointer: "/Description", Offset: strings.Index(keyed, password),
				Matcher: "kept-secret"}: true,
			{File: fileOf(t, dnOut, sys+"/Embedded"), Pointer: "/Description", Offset: strings.Index(embedded, serial),
				Matcher: "kept-serial"}: true,
			{File: fileOf(t, dnOut, sys+"/Embedded"), Pointer: "/Description", Offset: strings.LastIndex(embedded, serial),
				Matcher: "kept-serial"}: true,
		}
		var extra []reportFinding
		for _, f := range reportOf(t, dnOut).Findings {
			k := reportFinding{File: f.File, Pointer: f.Pointer, Offset: f.Offset, Matcher: f.Matcher}
			if !want[k] {
				extra = append(extra, f)
			}
			delete(want, k)
		}
		// The key, and the embedded document's URL user and password, are each redacted and counted; the document's
		// word standing alone is listed for review.
		if r.code != 1 || len(want) > 0 || len(extra) > 0 || reportOf(t, dnOut).Counts.Redacted != 3 ||
			!slices.ContainsFunc(reportOf(t, dnOut).Review, func(e reviewLine) bool {
				return e.File == fileOf(t, dnOut, sys+"/Embedded") && e.Pointer == "/Description"
			}) {
			t.Errorf("a subject, an issuer and a keyed string glued: exit %d (subject %q, issuer %q), missing %+v, "+
				"more %+v, %d redacted; want 1, none missing, no more and 3", r.code, got.Subject, got.Issuer, want, extra,
				reportOf(t, dnOut).Counts.Redacted)
		}

		// A place found twice, as written and unescaped, counts once toward the 64.
		const twice = "Vb63kd"
		dup, r := sanitized(t, small(t, nil, jsonAt(sys, classify("Password", twice)),
			jsonAt(sys+"/Twice", `{"Description":`+quoted("%41 "+strings.Repeat("w"+twice+"w ", 40))+"}"),
			jsonAt(sys+"/Later", `{"Description":`+quoted("w"+twice+"w")+"}")), testKey)
		var later, counted int
		dupReport := reportOf(t, dup)
		for _, f := range dupReport.Findings {
			if f.File == fileOf(t, dup, sys+"/Later") && f.Offset == 1 {
				later++
			}
			if f.Context == "and more places of the same original, counted in this finding" {
				counted++
			}
		}
		if r.code != 1 || len(dupReport.Findings) != 41 || later != 1 || counted != 0 {
			t.Errorf("a place found twice: exit %d, %d findings, %d later, %d counted; want 1, 41, 1 and 0", r.code,
				len(dupReport.Findings), later, counted)
		}

		// A waiver of each kept finding clears the run.
		waived, r := sanitized(t, in, testKey, "--drop-etags", "--waivers", writeTemp(t, "w.txt", waivers(lines...)))
		rep := reportOf(t, waived)
		if _, err := os.Stat(filepath.Join(waived, "UNSANITIZED")); r.code != 0 || err == nil || len(rep.UnusedWaivers) > 0 ||
			slices.ContainsFunc(rep.Findings, func(f reportFinding) bool { return !f.Waived }) {
			t.Errorf("waived: exit %d, marker absent %v, unused %+v, findings %+v; want 0, all waived", r.code, err != nil,
				rep.UnusedWaivers, rep.Findings)
		}
	})
}

// manyAt are the offsets of the first n of the glued secret TestGluedOriginals repeats.
func manyAt(n int) []int {
	var out []int
	for i := range n {
		out = append(out, 1+9*i)
	}
	return out
}
