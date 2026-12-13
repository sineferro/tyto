// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"crypto/x509/pkix"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"unicode"

	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/internal/identity"
	"github.com/sineferro/tyto/internal/marker"
	"github.com/sineferro/tyto/testing/fixtures"
)

// The mockup's paths, which a plant set's edits name.
const (
	mockSystem  = "/redfish/v1/Systems/437XR1138R2"
	mockChassis = "/redfish/v1/Chassis/1U"
	mockBios    = mockSystem + "/Bios"
	mockStorage = mockSystem + "/SimpleStorage/1"
)

// classGone holds, for the planted values named, what a whole run holds for every value: each is found in the
// input, and no notation of it is left in the output, its file names, the report or what the run printed.
func classGone(t *testing.T, m fixtures.Manifest, in, out string, r ran, values ...string) {
	t.Helper()
	var some fixtures.Manifest
	for _, e := range m {
		if slices.Contains(values, e.Value) {
			some = append(some, e)
		}
	}
	if len(some) != len(values) {
		t.Fatalf("%d of the %d values are planted", len(some), len(values))
	}
	if hits := found(t, some, files(t, in)); len(hits) != len(values) {
		t.Fatalf("the input holds %d of the %d values", len(hits), len(values))
	}
	all := withoutNames(t, withReport(t, out))
	for name := range files(t, out) {
		all["(name) "+name] = []byte(name)
	}
	all["(stdout)"], all["(stderr)"] = []byte(r.stdout), []byte(r.stderr)
	if hits := found(t, some, all); len(hits) > 0 {
		t.Errorf("planted values remain: %v", hits)
	}
}

func TestLeakClasses(t *testing.T) {
	q := strconv.Quote
	const sessionURL = sessions + "/PLANTEDSESSION01"

	t.Run("T-SAN-040", func(t *testing.T) {
		const order = "Boot0005 UEFI PXE IPv4 020000A1B2C3"
		// Each MAC below is planted only in a boot-order string, bare.
		alone := []string{"02:00:00:9E:AF:B0", "02:00:00:9E:AF:B2", "02:00:00:9E:AF:B4", "02:00:00:9E:AF:B5",
			"02:00:00:9E:AF:B6"}
		// None of these is a MAC: a longer hex run, one a letter touches, twelve decimal digits; so the twelve
		// digits each holds, standing alone in a string no rule reads, stay.
		notMAC := []string{"Boot0007 UEFI HDD 4A0102030405B", "Boot0009 X0200009EAFB1", "Boot000C 123456789012"}
		parts := []string{"part 4A0102030405", "part A0102030405B", "part 0200009EAFB1", "part 123456789012",
			"part 0200009EAFB7"}
		p := planted()
		for _, v := range alone {
			p.Values = append(p.Values, fixtures.Value{Class: identity.MAC, Value: v})
		}
		boot := []string{q("Boot0004"), q(order), q("Boot0006 UEFI PXE IPv6 0200009EAFB0"), q("Boot0008 0200009eafb6"),
			q("Boot000A 0200009EAFB2 next"), q("Boot000B 0200009EAFB4,0200009EAFB5")}
		for _, v := range notMAC {
			boot = append(boot, q(v))
		}
		var quoted []string
		for _, v := range parts {
			quoted = append(quoted, q(v))
		}
		p.Edits = append(p.Edits, fixtures.Add{Path: mockSystem, Pointer: "/Oem/Planted", Member: "NextBoot",
			JSON: `{"BootOrder": [` + strings.Join(boot, ", ") + `], "BootOrderOther": ["Boot0010 0200009EAFB7"],` +
				` "Part": [` + strings.Join(quoted, ", ") + `]}`})
		in, m := buildLeak(t, p)
		din := openCapture(t, in)
		si := lineOf(t, din, systemURL)
		if v := stringAt(t, bodyAt(t, din, si), "/Oem/Planted/NextBoot/BootOrder/1"); v != order {
			t.Fatalf("the boot order is not as planted: %q", v)
		}
		out, r := sanitized(t, in, testKey, "--keep-logs")
		dout := openCapture(t, out)
		classGone(t, m, in, out, r, append([]string{"02:00:00:A1:B2:C3"}, alone...)...)
		_, mac := pair(t, m, din, dout, "02:00:00:A1:B2:C3", "/MACAddress")
		sys := bodyAt(t, dout, si)
		const upper, lower = `0200005A[0-9A-F]{4}`, `0200005a[0-9a-f]{4}`
		for n, want := range []string{"^Boot0004$", "^Boot0005 UEFI PXE IPv4 " + strings.ToUpper(hexDigits(mac)) + "$",
			"^Boot0006 UEFI PXE IPv6 " + upper + "$", "^Boot0008 " + lower + "$", "^Boot000A " + upper + " next$",
			"^Boot000B " + upper + "," + upper + "$"} {
			v := stringAt(t, sys, fmt.Sprintf("/Oem/Planted/NextBoot/BootOrder/%d", n))
			if !regexp.MustCompile(want).MatchString(v) {
				t.Errorf("BootOrder/%d became %q, want it to match %s: each bare MAC a pseudonym in its case", n, v, want)
			}
		}
		for n, v := range notMAC {
			if got := stringAt(t, sys, fmt.Sprintf("/Oem/Planted/NextBoot/BootOrder/%d", 6+n)); got != v {
				t.Errorf("a boot-order string holding no MAC, %q, became %q", v, got)
			}
		}
		for n, v := range parts {
			if got := stringAt(t, sys, fmt.Sprintf("/Oem/Planted/NextBoot/Part/%d", n)); got != v {
				t.Errorf("%q, which no rule reads, became %q: twelve digits a boot order holds were taken for a MAC", v, got)
			}
		}
		if v := stringAt(t, sys, "/Oem/Planted/NextBoot/BootOrderOther/0"); v != "Boot0010 0200009EAFB7" {
			t.Errorf("a member that only starts with BootOrder was read as a boot order: %q", v)
		}

		t.Run("a letter beyond ASCII touches a run as the sweep reads it: that run is not collected", func(t *testing.T) {
			touched := "Boot0006 \u00e90200009EAF78"
			const at = "/redfish/v1/Systems/1"
			in := small(t, nil, jsonAt(at, `{"Boot":{"BootOrder":["Boot0001 0200009EAF77","`+touched+`"]}}`))
			mapDir := filepath.Join(t.TempDir(), "map")
			out, r := sanitized(t, in, testKey, "--emit-map", mapDir)
			got := decoded(t, bodyFor(t, out, at))
			if v := stringAt(t, got, "/Boot/BootOrder/1"); v != "Boot0006 \u00e90200009EAF78" {
				t.Errorf("the touched run became %q, want it kept", v)
			}
			if v := stringAt(t, got, "/Boot/BootOrder/0"); strings.Contains(v, "0200009EAF77") {
				t.Errorf("the bare MAC standing apart is kept: %q", v)
			}
			lines := string(readFile(t, filepath.Join(mapDir, "identity-map.jsonl")))
			if n := reportOf(t, out).Counts.Classes["mac"]; n != 1 || strings.Contains(lines, "0200009EAF78") || r.code != 1 {
				t.Errorf("exit %d, %d MACs counted, the touched run mapped %v; want 1, 1 and false",
					r.code, n, strings.Contains(lines, "0200009EAF78"))
			}
		})
	})

	t.Run("T-SAN-041", func(t *testing.T) {
		const locked = "User planted-operator locked out; Administrator notified"
		p := planted()
		p.Edits = append(p.Edits, fixtures.Set{Path: mockSystem + "/LogServices/Log1/Entries/1", Pointer: "/Message",
			JSON: q(locked)})
		in, m := buildLeak(t, p)
		din := openCapture(t, in)
		if stringAt(t, bodyAt(t, din, lineOf(t, din, "/redfish/v1/AccountService/Accounts/1")), "/UserName") !=
			"Administrator" {
			t.Fatal("the first account is not Administrator")
		}
		out, r := sanitized(t, in, testKey, "--keep-logs")
		dout := openCapture(t, out)
		classGone(t, m, in, out, r, "planted-operator")
		_, user := pair(t, m, din, dout, "planted-operator", "/UserName")
		if !userForm.MatchString(user) {
			t.Fatalf("the account's UserName became %q", user)
		}
		login := stringAt(t, bodyAt(t, dout, lineOf(t, din, managerURL+"/LogServices/Log/Entries/1")), "/Message")
		if parts := strings.Fields(login); len(parts) != 8 || parts[5] != user {
			t.Errorf("the login message became %q; want the user name %q in place", login, user)
		}
		got := stringAt(t, bodyAt(t, dout, lineOf(t, din, systemURL+"/LogServices/Log1/Entries/1")), "/Message")
		if want := strings.Replace(locked, "planted-operator", user, 1); got != want {
			t.Errorf("a kept message became %q; want %q, the placeholder account name kept", got, want)
		}
	})

	t.Run("T-SAN-042", func(t *testing.T) {
		// The mockup's default database lists no signature, so capture's crawl reaches the one it holds only once it
		// is listed.
		const signatures = mockSystem + "/SecureBoot/SecureBootDatabases/dbDefault/Signatures"
		p := planted()
		p.Edits = append(p.Edits, fixtures.Set{Path: signatures, Pointer: "/Members",
			JSON: `[{"@odata.id": "` + signatures + `/1"}]`})
		in, m := buildLeak(t, p)
		din := openCapture(t, in)
		owner := systemURL + "/SecureBoot/SecureBootDatabases/dbDefault/Signatures/1"
		oi := lineOf(t, din, owner)
		if v := stringAt(t, bodyAt(t, din, oi), "/UefiSignatureOwner"); v != "28d5e212-165b-4ca0-909b-c86b9cee0112" {
			t.Fatalf("the signature's owner is %q", v)
		}
		out, r := sanitized(t, in, testKey, "--keep-logs")
		dout := openCapture(t, out)
		classGone(t, m, in, out, r, "0d4c2b1a-7e6f-4a5b-9c8d-1e2f3a4b5c6d", "9a8b7c6d-5e4f-4a3b-8c2d-1e0f9a8b7c6d")
		ch := bodyAt(t, dout, lineOf(t, din, chassisURL))
		for ptr, form := range map[string]string{
			"/Oem/Planted/ChassisGUID": `^5A5A5A5A-[0-9A-F]{4}-4[0-9A-F]{3}-[0-9A-F]{4}-[0-9A-F]{12}$`,
			"/Oem/Planted/LinkGUID":    `^5a5a5a5a[0-9a-f]{4}4[0-9a-f]{19}$`,
		} {
			if v := stringAt(t, ch, ptr); !regexp.MustCompile(form).MatchString(v) {
				t.Errorf("%s became %q; want a uuid pseudonym in its notation and case, its version kept", ptr, v)
			}
		}
		if v := stringAt(t, bodyAt(t, dout, oi), "/UefiSignatureOwner"); v != "28d5e212-165b-4ca0-909b-c86b9cee0112" {
			t.Errorf("a public signature owner GUID became %q, want it kept", v)
		}
		file := dout.Requests[oi].Body.File
		if f, ok := findingAt(reportOf(t, out), file, "/UefiSignatureOwner"); ok {
			t.Errorf("the kept signature owner GUID is reported: %+v", f)
		}
	})

	t.Run("T-SAN-043", func(t *testing.T) {
		p := planted()
		p.Edits = append(p.Edits,
			fixtures.Add{Path: managerURL, Pointer: "/Oem/Planted", Member: "SignatureAlgorithm", JSON: q("RSASSA-PSS-SHA256")},
			fixtures.Add{Path: eth0, Pointer: "/Oem/Planted", Member: "DUIDType", JSON: q("DUID-LLT")})
		in, m := buildLeak(t, p)
		din := openCapture(t, in)
		out, r := sanitized(t, in, testKey, "--keep-logs")
		dout := openCapture(t, out)
		const engine, duid, licence = "80000A2B03C4D5E6F7", "00:01:00:01:2C:3D:4E:5F:02:00:00:A1:B2:C4",
			"UExBTlRFRC1MSUNFTlNFLVNJR05BVFVSRQ=="
		classGone(t, m, in, out, r, engine, duid, licence)
		for _, c := range [][2]string{{engine, "/EnterpriseSpecificMethod"}, {duid, "/DHCPv6DUID"},
			{licence, "/LicenseSignature"}} {
			o, v := pair(t, m, din, dout, c[0], c[1])
			if v == o || len(v) != len(o) || strings.Count(v, ":") != strings.Count(o, ":") ||
				!strings.HasSuffix(v, strings.Repeat("=", len(o)-len(strings.TrimRight(o, "=")))) {
				t.Errorf("%s %q became %q; want a serial pseudonym of its length and separators", c[1], o, v)
			}
			// No five letters and digits of the original survive in a row, separators aside.
			bare := func(s string) string {
				return strings.ToLower(strings.Map(func(r rune) rune {
					if r < '0' || r > '9' && r < 'A' || r > 'Z' && r < 'a' || r > 'z' {
						return -1
					}
					return r
				}, s))
			}
			bo, bv := bare(o), bare(v)
			for i := 0; i+5 <= len(bo); i++ {
				if strings.Contains(bv, bo[i:i+5]) {
					t.Errorf("%s %q became %q, which keeps %q of it", c[1], o, v, bo[i:i+5])
					break
				}
			}
		}
		if v := stringAt(t, bodyAt(t, dout, lineOf(t, din, managerURL)), "/Oem/Planted/SignatureAlgorithm"); v !=
			"RSASSA-PSS-SHA256" {
			t.Errorf("a member that only starts with Signature became %q, want it kept", v)
		}
		if v := stringAt(t, bodyAt(t, dout, lineOf(t, din, eth0)), "/Oem/Planted/DUIDType"); v != "DUID-LLT" {
			t.Errorf("a member that only starts with DUID became %q, want it kept", v)
		}
	})

	t.Run("T-SAN-044", func(t *testing.T) {
		in, m := slimBuild(t)
		din := openCapture(t, in)
		coll := lineOf(t, din, sessions)
		// Capture never reads a session, so the dead one stands in its collection's body and a skipped link alone.
		if v := stringAt(t, bodyAt(t, din, coll), "/Members/0/@odata.id"); v != sessionURL {
			t.Fatalf("the session collection's first member is %q, want the planted session", v)
		}
		out, r := sanitized(t, in, testKey, "--keep-logs")
		dout := openCapture(t, out)
		sameLines(t, din, dout)
		classGone(t, m, in, out, r, "PLANTEDSESSION01")
		named := stringAt(t, bodyAt(t, dout, coll), "/Members/0/@odata.id")
		id, ok := strings.CutPrefix(named, sessions+"/")
		if !ok || id == "PLANTEDSESSION01" || !sameShape("PLANTEDSESSION01", id) {
			t.Fatalf("the session's path became %q", named)
		}
		linked := 0
		for n, l := range din.Links {
			if l.Key == sessionURL {
				linked++
				if got := dout.Links[n]; got.Key != named || got.Raw != named {
					t.Errorf("link %d to the session became %q, the collection names %q", n+1, got.Key, named)
				}
			}
		}
		if linked == 0 {
			t.Fatal("no link names the planted session")
		}
		msg := stringAt(t, bodyAt(t, dout, lineOf(t, din, systemURL+"/LogServices/Log1/Entries/2")), "/Message")
		if msg != "Request refused: session "+id+" expired" {
			t.Errorf("the stored error became %q; want the session's pseudonym %q in place", msg, id)
		}
		if dout.Requests[coll].URL != sessions {
			t.Errorf("the session collection's path became %q", dout.Requests[coll].URL)
		}
	})

	t.Run("T-SAN-045", func(t *testing.T) {
		const (
			battery = mockChassis + "/PowerSubsystem/Batteries/Module1"
			supply  = mockChassis + "/PowerSubsystem/PowerSupplies/Bay1/Assembly"
		)
		in, _ := buildLeak(t, &fixtures.Plant{Edits: []fixtures.Edit{
			// Durations, a counter and an ISO 8601 one under a time-like name, which no shift moves.
			fixtures.Add{Path: managerURL, Member: "Oem",
				JSON: `{"Planted": {"UptimeSeconds": 5184003, "PowerOnTime": "PT2409H"}}`}}})
		din := openCapture(t, in)
		places := []struct{ url, pointer, kept, shifted string }{
			{mockSystem, "/LastResetTime", "2021-03-13T04:02:57+06:00", "2021-03-13T05:32:57+06:00"},
			{battery, "/ProductionDate", "2019-10-01T06:00:00Z", "2019-10-01T07:30:00Z"},
			{supply, "/Assemblies/0/ProductionDate", "2017-04-01T14:55:33+03:00", "2017-04-01T16:25:33+03:00"},
		}
		lines := make([]int, len(places))
		for n, pl := range places {
			lines[n] = lineOf(t, din, pl.url)
			if v := stringAt(t, bodyAt(t, din, lines[n]), pl.pointer); v != pl.kept {
				t.Fatalf("%s %s is %q, want %q", pl.url, pl.pointer, v, pl.kept)
			}
		}
		mi := lineOf(t, din, managerURL)
		for _, shift := range []string{"", "90m"} {
			extra := []string{"--keep-logs"}
			if shift != "" {
				extra = append(extra, "--time-shift", shift)
			}
			out, _ := sanitized(t, in, testKey, extra...)
			dout := openCapture(t, out)
			sameLines(t, din, dout)
			for n, pl := range places {
				want := pl.kept
				if shift != "" {
					want = pl.shifted
				}
				if v := stringAt(t, bodyAt(t, dout, lines[n]), pl.pointer); v != want {
					t.Errorf("shift %q: %s %s became %q, want %q", shift, pl.url, pl.pointer, v, want)
				}
			}
			mb := bodyAt(t, dout, mi)
			if v, ok := valueAt(mb, "/Oem/Planted/UptimeSeconds"); !ok || fmt.Sprint(v) != "5184003" {
				t.Errorf("shift %q: the uptime counter became %v, want it kept", shift, v)
			}
			if v := stringAt(t, mb, "/Oem/Planted/PowerOnTime"); v != "PT2409H" {
				t.Errorf("shift %q: a duration became %q, want it kept", shift, v)
			}
		}

		t.Run("a date and an epoch shift; any other form is kept and listed for review under a shift", func(t *testing.T) {
			body := `{"@odata.type":"#Chassis.v1_20_0.Chassis","ProductionDate":"2021-03-04T05:06:07Z","Oem":{` +
				`"A":{"ProductionDate":"2021-03-04"},"E":{"ProductionDate":1614834367},"C":{"ProductionDate":"20210304"},` +
				`"N":{"ProductionDate":"9999-12-31T23:59:59Z"},"UptimeSeconds":"PT2409H"}}`
			in := small(t, nil, jsonAt(mockChassis, body))
			for _, c := range []struct {
				shift  []string
				want   map[string]string
				review int
			}{
				{nil, map[string]string{"/ProductionDate": "2021-03-04T05:06:07Z", "/Oem/A/ProductionDate": "2021-03-04",
					"/Oem/E/ProductionDate": "1614834367", "/Oem/C/ProductionDate": "20210304"}, 0},
				{[]string{"--time-shift", "1000h"}, map[string]string{"/ProductionDate": "2021-04-14T21:06:07Z",
					"/Oem/A/ProductionDate": "2021-04-14", "/Oem/E/ProductionDate": "1618434367",
					"/Oem/C/ProductionDate": "20210304", "/Oem/N/ProductionDate": "9999-12-31T23:59:59Z",
					"/Oem/UptimeSeconds": "PT2409H"}, 2},
			} {
				out, _ := sanitized(t, in, testKey, c.shift...)
				got := decoded(t, bodyFor(t, out, mockChassis))
				for ptr, want := range c.want {
					if v, ok := valueAt(got, ptr); !ok || fmt.Sprint(v) != want {
						t.Errorf("shift %q: %s became %v, want %v", c.shift, ptr, v, want)
					}
				}
				if n := len(reportOf(t, out).Review); n != c.review {
					t.Errorf("shift %q: %d review entries, want %d", c.shift, n, c.review)
				}
			}
		})
	})

	t.Run("T-SAN-046", func(t *testing.T) {
		const (
			alt   = "02:00:00:7A:8B:9C"
			pxe   = "PXE IPv6 Netcard NX4 PCI 0001:9a:00.1 MAC " + alt
			noMAC = "UEFI HTTP PCI 0000:af:00.0"
		)
		p := planted()
		p.Values = append(p.Values, fixtures.Value{Class: identity.MAC, Value: alt})
		p.Edits = append(p.Edits,
			fixtures.Add{Path: mockBios, Pointer: "/Attributes", Member: "BootOption3", JSON: q(pxe)},
			fixtures.Add{Path: mockBios, Pointer: "/Attributes", Member: "BootOption4", JSON: q(noMAC)})
		in, m := buildLeak(t, p)
		din := openCapture(t, in)
		bi := lineOf(t, din, systemURL+"/Bios")
		out, r := sanitized(t, in, testKey, "--keep-logs")
		dout := openCapture(t, out)
		classGone(t, m, in, out, r, "02:00:00:A1:B2:C3", alt)
		_, mac := pair(t, m, din, dout, "02:00:00:A1:B2:C3", "/MACAddress")
		name := stringAt(t, bodyAt(t, dout, lineOf(t, din, systemURL)), "/Oem/Planted/BootOptionName")
		if !strings.HasPrefix(name, "PXE IPv4 Netcard NX2 PCI 0000:18:00.0 MAC "+mac+" Disk ") {
			t.Errorf("the boot-option name became %q; want the MAC's pseudonym %q and the PCI part byte for byte", name, mac)
		}
		bios := bodyAt(t, dout, bi)
		want := regexp.MustCompile(`^PXE IPv6 Netcard NX4 PCI 0001:9a:00\.1 MAC 02:00:00:5A:[0-9A-F]{2}:[0-9A-F]{2}$`)
		if v := stringAt(t, bios, "/Attributes/BootOption3"); !want.MatchString(v) {
			t.Errorf("a boot option with a MAC collected nowhere else became %q; want the MAC replaced, the PCI part kept", v)
		}
		if v := stringAt(t, bios, "/Attributes/BootOption4"); v != noMAC {
			t.Errorf("a boot option with a PCI address and no MAC became %q, want it byte for byte", v)
		}
	})

	t.Run("T-SAN-047", func(t *testing.T) {
		const (
			second = "S-PLANTED-0004"
			named  = "UEFI OS SATA Bay 2 3000GT7 " + second
		)
		p := planted()
		p.Values = append(p.Values, fixtures.Value{Class: identity.Serial, Value: second})
		p.Edits = append(p.Edits,
			fixtures.Add{Path: mockStorage, Pointer: "/Devices/1", Member: "SerialNumber", JSON: q(second)},
			fixtures.Add{Path: mockBios, Pointer: "/Attributes", Member: "BootOption2", JSON: q(named)})
		in, m := buildLeak(t, p)
		din := openCapture(t, in)
		bi, sti := lineOf(t, din, systemURL+"/Bios"), lineOf(t, din, systemURL+"/SimpleStorage/1")
		out, r := sanitized(t, in, testKey, "--keep-logs")
		dout := openCapture(t, out)
		classGone(t, m, in, out, r, "S-PLANTED-0002", second)
		storage := bodyAt(t, dout, sti)
		first, other := stringAt(t, storage, "/Devices/0/SerialNumber"), stringAt(t, storage, "/Devices/1/SerialNumber")
		name := stringAt(t, bodyAt(t, dout, lineOf(t, din, systemURL)), "/Oem/Planted/BootOptionName")
		if !strings.HasSuffix(name, " Disk "+first) {
			t.Errorf("the boot-option name became %q; want the drive's own pseudonym %q", name, first)
		}
		if v := stringAt(t, bodyAt(t, dout, bi), "/Attributes/BootOption2"); v != "UEFI OS SATA Bay 2 3000GT7 "+other {
			t.Errorf("a boot option naming the second drive became %q; want its pseudonym %q, the model kept", v, other)
		}
	})

	t.Run("T-SAN-048", func(t *testing.T) {
		const login = "PLANTEDLOGIN0001"
		p := planted()
		p.Values = append(p.Values, fixtures.Value{Class: identity.Session, Value: login})
		p.Login = login
		in, m := buildLeak(t, p)
		din := openCapture(t, in)
		create, logout := 1, len(din.Requests)-1
		if din.Requests[create].Method != "POST" || din.Requests[logout].URL != sessions+"/"+login {
			t.Fatal("the capture holds no login and logout")
		}
		root, sys := lineOf(t, din, "/redfish/v1"), lineOf(t, din, systemURL)
		cert := lineOf(t, din, systemURL+"/Certificates/contoso-root")
		out, r := sanitized(t, in, testKey, "--keep-logs")
		dout := openCapture(t, out)
		sameLines(t, din, dout)
		classGone(t, m, in, out, r, plantedSerial, "bmc-planted.example", login)
		serial := stringAt(t, bodyAt(t, dout, sys), "/SerialNumber")
		id, ok := strings.CutPrefix(dout.Requests[logout].URL, sessions+"/")
		if !ok || id == login || !sameShape(login, id) {
			t.Fatalf("the logout's URL became %q", dout.Requests[logout].URL)
		}
		if loc := header(dout.Requests[create].RespHeaders, "Location"); !slices.Equal(loc, []string{sessions + "/" + id}) {
			t.Errorf("the session create's Location became %q; want the logout's pseudonym %q", loc, id)
		}
		loc := header(dout.Requests[cert].RespHeaders, "Location")
		if !slices.Equal(loc, []string{"/redfish/v1/Systems/" + serial + "/Certificates/contoso-root"}) {
			t.Errorf("the certificate's Location became %q; want the system's pseudonym %q in it", loc, serial)
		}
		server := header(dout.Requests[root].RespHeaders, "Server")
		want := regexp.MustCompile(`^bmcweb/2\.14 \(build ` + regexp.QuoteMeta(serial) +
			` on host-[0-9a-f]{8}\.dom-[0-9a-f]{8}\.invalid\)$`)
		if len(server) != 1 || !want.MatchString(server[0]) {
			t.Errorf("the Server header became %q; want its build string's serial and host replaced, the rest kept", server)
		}
		shifted, _ := sanitized(t, in, testKey, "--keep-logs", "--time-shift", "90m")
		ds := openCapture(t, shifted)
		for i, o := range din.Requests {
			got := dout.Requests[i]
			if names := headerNames(got.RespHeaders); !slices.Equal(names, headerNames(o.RespHeaders)) {
				t.Errorf("line %d: headers %q, want the input's names in order %q", i+1, names, headerNames(o.RespHeaders))
			}
			for _, d := range []*capdir.Dir{dout, ds} {
				if got := header(d.Requests[i].RespHeaders, "Date"); !slices.Equal(got, header(o.RespHeaders, "Date")) {
					t.Errorf("line %d: Date %q, want it kept as %q, shifted run or not", i+1, got, header(o.RespHeaders, "Date"))
				}
			}
		}
	})

	t.Run("T-SAN-049", func(t *testing.T) {
		etagBlank(t)
		const (
			plain    = "/redfish/v1/Chassis/1U/Controls/CPU1Freq"
			lower    = "/redfish/v1/Chassis/1U"
			twice    = "/redfish/v1/Managers/BMC"
			bodyless = "/redfish/v1/CompositionService/Retired"
			odata    = `"W/\"5f3a\""`
		)
		in, _ := buildLeak(t, &fixtures.Plant{Edits: []fixtures.Edit{
			fixtures.Set{Path: plain, JSON: `{"@odata.type": "#Control.v1_0_0.Control", "Id": "CPU1Freq",` +
				` "Name": "CPU1 frequency", "@odata.etag": ` + odata + `, "@odata.id": "` + plain + `"}`},
			fixtures.Add{Path: mockSystem, Member: "@odata.etag", JSON: odata},
			// Nothing in the mockup links the bodyless record, so capture's crawl reads it only once linked.
			fixtures.Add{Path: "/redfish/v1/ComponentIntegrity", Member: "RvRetired", JSON: `{"@odata.id": "` + bodyless +
				`"}`}}})
		// Header layouts as capture records them: headers that are not UTF-8 before and after the ETag, an etag
		// in lower case, two ETags the second of them not UTF-8, and an ETag on a line with no body.
		relog := func(url string, f func(*capdir.Request)) {
			editLine(t, in, lineOf(t, openCapture(t, in), url), func(line string) string {
				var r capdir.Request
				if err := json.Unmarshal([]byte(line), &r); err != nil {
					t.Fatal(err)
				}
				f(&r)
				out, err := json.Marshal(r)
				if err != nil {
					t.Fatal(err)
				}
				return string(out) + "\n"
			})
		}
		relog(mockSystem, func(r *capdir.Request) {
			r.RespHeaders = slices.Concat([][2]string{{"X-Pre", `a\xfe`}}, r.RespHeaders, [][2]string{{"X-Build", `b\xff`}})
			r.RawHeaders = []int{0, len(r.RespHeaders) - 1}
		})
		relog(lower, func(r *capdir.Request) { r.RespHeaders[headerAt(t, *r, "ETag")][0] = "etag" })
		relog(twice, func(r *capdir.Request) {
			k := headerAt(t, *r, "ETag")
			r.RespHeaders = slices.Insert(r.RespHeaders, k+1, [2]string{"ETag", `"\xff1"`})
			r.RawHeaders = []int{k + 1}
		})
		relog(bodyless, func(r *capdir.Request) {
			if r.Body == nil || r.Body.Len != 0 {
				t.Fatalf("%s has a body", bodyless)
			}
			if err := os.Remove(filepath.Join(in, r.Body.File)); err != nil {
				t.Fatal(err)
			}
			r.Body = nil
			r.RespHeaders = append(r.RespHeaders, [2]string{"ETag", `"0bd1"`})
		})
		din := openCapture(t, in)
		etags := func(r capdir.Request) []string {
			var out []string
			for _, h := range r.RespHeaders {
				if strings.EqualFold(h[0], "ETag") {
					out = append(out, h[1])
				}
			}
			return out
		}
		// rawNames are the names of a line's headers that are not UTF-8, in order.
		rawNames := func(r capdir.Request) []string {
			var out []string
			for _, k := range r.RawHeaders {
				out = append(out, r.RespHeaders[k][0])
			}
			return out
		}
		reported := func(out string) json.RawMessage {
			var doc map[string]json.RawMessage
			data, err := os.ReadFile(defaultReport(out))
			if err != nil || json.Unmarshal(data, &doc) != nil {
				t.Fatalf("the report does not read: %v", err)
			}
			return doc["droppedETags"]
		}
		kept, _ := sanitized(t, in, testKey, "--keep-logs")
		dk := openCapture(t, kept)
		sameLines(t, din, dk)
		if got := string(reported(kept)); got != "[]" {
			t.Errorf("by default the report's droppedETags is %s, want []", got)
		}
		changed := map[int]bool{}
		var same []int
		for i, o := range din.Requests {
			if len(etags(o)) == 0 {
				continue
			}
			if o.Body != nil && string(bodyOf(t, din, i)) != string(bodyOf(t, dk, i)) {
				changed[i] = true
			} else {
				same = append(same, i)
			}
			if got, want := etags(dk.Requests[i]), etags(o); !slices.Equal(got, want) {
				t.Errorf("by default, line %d's ETags became %q, want %q", i+1, got, want)
			}
		}
		for _, u := range []string{mockSystem, lower, twice} {
			if !changed[lineOf(t, din, u)] {
				t.Fatalf("the run left the body of %s alone", u)
			}
		}
		if !slices.Contains(same, lineOf(t, din, plain)) || !slices.ContainsFunc(same, func(i int) bool {
			return din.Requests[i].URL == bodyless
		}) {
			t.Fatalf("%s or %s is not among the lines whose ETag has no changed body", plain, bodyless)
		}
		if v, ok := valueAt(bodyAt(t, dk, lineOf(t, din, mockSystem)), "/@odata.etag"); !ok || v != `W/"5f3a"` {
			t.Errorf("by default the system's @odata.etag became %v, want it kept", v)
		}
		dropped, _ := sanitized(t, in, testKey, "--keep-logs", "--drop-etags")
		dd := openCapture(t, dropped)
		sameLines(t, din, dd)
		want := map[string]bool{}
		for i := range changed {
			o, got := din.Requests[i], dd.Requests[i]
			want[got.URL] = true
			if e := etags(got); len(e) > 0 {
				t.Errorf("with --drop-etags, line %d, whose body changed, keeps its ETags %q", i+1, e)
			}
			others := slices.DeleteFunc(headerNames(o.RespHeaders), func(n string) bool { return strings.EqualFold(n, "ETag") })
			if names := headerNames(got.RespHeaders); !slices.Equal(names, others) {
				t.Errorf("with --drop-etags, line %d has headers %q, want the input's but its ETags %q", i+1, names, others)
			}
			rawOthers := slices.DeleteFunc(rawNames(o), func(n string) bool { return strings.EqualFold(n, "ETag") })
			if names := rawNames(got); !slices.Equal(names, rawOthers) {
				t.Errorf("with --drop-etags, line %d's headers not UTF-8 are %q, want %q", i+1, names, rawOthers)
			}
		}
		// The system's @odata.etag goes with its changed body, and so wherever its tag stands: in the control's body,
		// which then changed, so the control's ETag goes too, on each of its lines.
		for _, i := range same {
			got, w := etags(dd.Requests[i]), etags(din.Requests[i])
			if din.Requests[i].URL == plain {
				if len(got) > 0 {
					t.Errorf("with --drop-etags, line %d of the control keeps its ETags %q", i+1, got)
				}
				want[plain] = true
			} else if !slices.Equal(got, w) {
				t.Errorf("with --drop-etags, line %d, with no body the run changed, has ETags %q, want %q", i+1, got, w)
			}
		}
		if _, ok := valueAt(bodyAt(t, dd, lineOf(t, din, mockSystem)), "/@odata.etag"); ok {
			t.Error("with --drop-etags, the changed system body keeps its @odata.etag")
		}
		pi := lineOf(t, din, plain)
		var ctl map[string]any
		if err := json.Unmarshal(bodyOf(t, dd, pi), &ctl); err != nil || ctl["@odata.etag"] != nil || ctl["Id"] != "CPU1Freq" {
			t.Errorf("with --drop-etags, the control holding the system's tag became %s, want only that member gone",
				bodyOf(t, dd, pi))
		}
		var list []struct {
			URL string `json:"url"`
		}
		if err := json.Unmarshal(reported(dropped), &list); err != nil {
			t.Fatalf("droppedETags does not read: %v", err)
		}
		var got []string
		for _, d := range list {
			got = append(got, d.URL)
		}
		slices.Sort(got)
		if w := slices.Sorted(maps.Keys(want)); !slices.Equal(got, w) {
			t.Errorf("the report lists dropped ETags at %d URLs, want each of the %d URLs dropped at once", len(got), len(w))
		}
		droppedTagsSwept(t)
	})

	t.Run("T-SAN-050", func(t *testing.T) {
		t.Run("dead session links", func(t *testing.T) {
			in, _ := bareBuild(t)
			din := openCapture(t, in)
			out, r := sanitized(t, in, testKey, "--keep-logs")
			dout := openCapture(t, out)
			if len(dout.Links) != len(din.Links) {
				t.Fatalf("%d links, want the input's %d", len(dout.Links), len(din.Links))
			}
			// Capture never reads a session, so each dead one is named by links alone, which must agree.
			pseudo := map[string]string{}
			deadLinks := 0
			for n, l := range din.Links {
				got := dout.Links[n]
				id, isSession := strings.CutPrefix(l.Key, sessions+"/")
				if !isSession || l.Action != "skipped" || l.Rule != "session" {
					continue
				}
				deadLinks++
				p, ok := strings.CutPrefix(got.Key, sessions+"/")
				if prior, seen := pseudo[id]; !ok || p == id || !sameShape(id, p) || got.Raw != got.Key || seen && prior != p {
					t.Errorf("link %d to the dead session %s became %q; want its ID a pseudonym every link to it shares",
						n+1, id, got.Key)
				}
				pseudo[id] = p
				if got.Action != l.Action || got.Rule != l.Rule || got.From != l.From || got.Pointer != l.Pointer {
					t.Errorf("link %d: %s %s from %s at %s; want the input's outcome and source", n+1, got.Action, got.Rule,
						got.From, got.Pointer)
				}
			}
			if deadLinks < 2 {
				t.Fatalf("%d dead session links, want the mockup's two sessions among them", deadLinks)
			}
			if left := remaining(t, out, r, "1234567890ABCDEF", "1234567890ABCDEG"); len(left) > 0 {
				t.Errorf("session IDs remain: %q", left)
			}
		})
		t.Run("a login event naming the session", func(t *testing.T) {
			in, m := slimBuild(t)
			din := openCapture(t, in)
			out, r := sanitized(t, in, testKey, "--keep-logs")
			dout := openCapture(t, out)
			sameLines(t, din, dout)
			classGone(t, m, in, out, r, "PLANTEDSESSION01")
			var dead string
			for n, l := range din.Links {
				if l.Rule == "session" && l.Key == sessionURL {
					dead = dout.Links[n].Key
				}
			}
			id, ok := strings.CutPrefix(dead, sessions+"/")
			if !ok || id == "PLANTEDSESSION01" {
				t.Fatalf("no dead session link names the planted session's pseudonym: %q", dead)
			}
			msg := stringAt(t, bodyAt(t, dout, lineOf(t, din, managerURL+"/LogServices/Log/Entries/1")), "/Message")
			if parts := strings.Fields(msg); len(parts) != 8 || parts[0] != "Login" || parts[2] != id {
				t.Errorf("the login event became %q; want the dead link's session %q in place", msg, id)
			}
		})
	})

	t.Run("T-SAN-051", func(t *testing.T) {
		t.Run("a key held in the store alone is kept; the same key also outside it is replaced in both", func(t *testing.T) {
			cert := fixedCert(t, pkix.Name{CommonName: "keyunit77.corp.example"}, "keyunit77.corp.example")
			body := `{"@odata.type":"#Certificate.v1_8_0.Certificate","Id":"1","CertificateString":` +
				strconv.Quote(cert) + `}`
			const store = "/redfish/v1/Systems/1/SecureBoot/SecureBootDatabases/db/Certificates/1"
			const https = "/redfish/v1/Managers/1/NetworkProtocol/HTTPS/Certificates/1"
			for _, c := range []struct {
				served []served
				kept   bool
			}{{[]served{jsonAt(store, body)}, true}, {[]served{jsonAt(store, body), jsonAt(https, body)}, false}} {
				out, _ := sanitized(t, small(t, nil, c.served...), testKey)
				for _, sv := range c.served {
					got := stringAt(t, decoded(t, bodyFor(t, out, sv.url)), "/CertificateString")
					if (got == cert) != c.kept {
						t.Errorf("with %d resources, %s's certificate kept %v, want %v", len(c.served), sv.url,
							got == cert, c.kept)
					}
				}
			}
		})
		p := planted()
		// A second rack topology ID one level deeper, so its masked pointer tells it from the tray slot's.
		p.Edits = append(p.Edits, fixtures.Add{Path: mockChassis, Pointer: "/Oem/Planted", Member: "Topology",
			JSON: `{"RackTopologyId": "R12-U07-B"}`})
		in, _ := buildLeak(t, p)
		// Certificates that name a key store only in a query, a fragment, or a path not below a SecureBoot resource.
		outside := []string{
			systemURL + "/Certificates/contoso-root?$expand=/SecureBoot/SecureBootDatabases/",
			systemURL + "/Certificates/contoso-subca#/SecureBoot/SecureBootDatabases/db",
			"/redfish/v1/UpdateService/SecureBootDatabases/db/Certificates/1",
		}
		for n, from := range []string{systemURL + "/Certificates/contoso-root", systemURL + "/Certificates/contoso-subca",
			"/redfish/v1/UpdateService/ClientCertificates/1"} {
			for i, r := range openCapture(t, in).Requests {
				if r.URL == from {
					editLine(t, in, i, func(line string) string {
						return replaceOnce(t, line, `"url":"`+from+`"`, `"url":"`+outside[n]+`"`)
					})
				}
			}
		}
		din := openCapture(t, in)
		// shown is the pointer as the report shows it, a name outside the DMTF vocabulary masked.
		type place struct {
			url, pointer, shown string
			review              bool
		}
		const oem, deeper = "/Oem/<match>/<match>", "/Oem/<match>/<match>/<match>"
		places := []place{
			{chassisURL, "/Oem/Planted/TraySlot", oem, true}, {chassisURL, "/Oem/Planted/RackTopologyId", oem, true},
			{chassisURL, "/Oem/Planted/Topology/RackTopologyId", deeper, true},
			{"/redfish/v1/AccountService", "/MinPasswordLength", "/MinPasswordLength", true},
			{"/redfish/v1/AccountService", "/AccountLockoutThreshold", "/AccountLockoutThreshold", false},
		}
		// Every review entry of these bodies is one the places name.
		exact := map[string]bool{}
		for _, pl := range places {
			exact[pl.url] = true
		}
		const keys = systemURL + "/SecureBoot/SecureBootDatabases/"
		seen := map[string]bool{}
		for i, r := range din.Requests {
			if !strings.HasPrefix(r.URL, keys) || r.Body == nil || seen[r.URL] {
				continue
			}
			seen[r.URL] = true
			for _, member := range []string{"/CertificateString", "/SignatureString"} {
				if _, ok := valueAt(bodyAt(t, din, i), member); ok {
					places = append(places, place{r.URL, member, member, true})
				}
			}
		}
		if len(places) < 10 {
			t.Fatalf("%d places; want the Secure Boot keys among them", len(places))
		}
		out, _ := sanitized(t, in, testKey, "--keep-logs")
		dout := openCapture(t, out)
		want := map[reviewLine]int{}
		for _, pl := range places {
			i := lineOf(t, din, pl.url)
			o, _ := valueAt(bodyAt(t, din, i), pl.pointer)
			if v, _ := valueAt(bodyAt(t, dout, i), pl.pointer); fmt.Sprint(v) != fmt.Sprint(o) {
				t.Errorf("%s %s changed, want it kept", pl.url, pl.pointer)
			}
			at := reviewLine{dout.Requests[i].Body.File, pl.shown}
			want[at] += 0
			if pl.review {
				want[at]++
			}
		}
		for _, u := range append([]string{certURL}, outside...) {
			i := lineOf(t, din, u)
			if stringAt(t, bodyAt(t, dout, i), "/CertificateString") == stringAt(t, bodyAt(t, din, i), "/CertificateString") {
				t.Errorf("the certificate at %s, no key store, was kept", u)
			}
			want[reviewLine{dout.Requests[i].Body.File, "/CertificateString"}] += 0
		}
		exactFiles := map[string]int{}
		for u := range exact {
			exactFiles[dout.Requests[lineOf(t, din, u)].Body.File] = lineOf(t, din, u)
		}
		got := map[reviewLine]int{}
		for _, l := range reportOf(t, out).Review {
			// An original too short to draw is kept and listed where it stands.
			i, exactFile := exactFiles[l.File]
			if exactFile && shortAt(t, din, i, l.Pointer) {
				continue
			}
			if _, ok := want[l]; ok || exactFile {
				got[l]++
			}
		}
		for at := range got {
			if _, ok := want[at]; !ok {
				t.Errorf("%s %s is listed for review, which no place there is", at.File, at.Pointer)
			}
		}
		for at, n := range want {
			if got[at] != n {
				t.Errorf("%s %s is listed for review %d times, want %d", at.File, at.Pointer, got[at], n)
			}
		}
	})

	t.Run("T-SAN-273", func(t *testing.T) {
		const bios = sys + "/Bios"
		t.Run("credentials named by their ending and the standard secrets are replaced, and verify passes", func(t *testing.T) {
			planted := []string{"pwPlanted7Kq", "ppPlanted5Gd", "cmPlanted3Xv", "tkPlanted9Lm", "scPlanted4Rw",
				"akPlanted6Tz", "pkPlanted2Hn", "pwPlanted8Jd", "tcPlanted5Qc", "csPlanted1Nf", "skPlanted6Yb",
				"hdPlanted1Wb", "tsPlanted0Ms"}
			biosBody := `{"@odata.type": "#Bios.v1_2_0.Bios", "Attributes": {"AdminPassword": "pwPlanted7Kq",` +
				` "DiskPassphrase": "ppPlanted5Gd", "SnmpCommunity": "cmPlanted3Xv", "ApiToken": "tkPlanted9Lm",` +
				` "OAuthSecret": "scPlanted4Rw", "SnmpAuthKey": "akPlanted6Tz", "SnmpPrivKey": "pkPlanted2Hn",` +
				` "Users.2.LoginPassword": "pwPlanted8Jd", "MinPasswordLength": 8, "PasswordChangeRequired": true,` +
				` "PassphraseState": "Unlocked"}}`
			eventBody := `{"@odata.type": "#EventDestination.v1_14_0.EventDestination", "SNMP": {"TrapCommunity":` +
				` "tcPlanted5Qc"}, "OAuth2": {"ClientSecret": "csPlanted1Nf", "SecretKey": "skPlanted6Yb"},` +
				` "HttpHeaders": [{"X-Auth-Token": "hdPlanted1Wb"}]}`
			taskBody := `{"@odata.type": "#Task.v1_7_0.Task", "Payload": {"HttpHeaders": ["X-Auth-Token: tsPlanted0Ms"],` +
				` "HttpOperation": "POST", "TargetUri": "/redfish/v1/AccountService/Accounts"}}`
			in := small(t, nil, jsonAt(bios, biosBody), jsonAt("/redfish/v1/EventService/Subscriptions/1", eventBody),
				jsonAt("/redfish/v1/TaskService/Tasks/1", taskBody))
			out, r := sanitized(t, in, testKey)
			if r.code != 0 {
				t.Fatalf("exit %d, want 0 (stderr %q)", r.code, r.stderr)
			}
			if left := remaining(t, out, r, planted...); len(left) > 0 {
				t.Errorf("%q remain", left)
			}
			doc := decoded(t, bodyFor(t, out, bios))
			for p, want := range map[string]string{"/Attributes/MinPasswordLength": "8",
				"/Attributes/PasswordChangeRequired": "true", "/Attributes/PassphraseState": "Unlocked"} {
				if got, _ := valueAt(doc, p); fmt.Sprint(got) != want {
					t.Errorf("%s became %v, want %v", p, got, want)
				}
			}
			if v := runVerify(t, "--in", out); v.code != 0 {
				t.Errorf("verify exited %d, want 0 (stderr %q)", v.code, v.stderr)
			}
		})
		t.Run("a credential-like name no rule classes is a finding of its place and length, never its value", func(t *testing.T) {
			const value = "flPlanted3Zx"
			body := `{"@odata.type": "#Bios.v1_2_0.Bios", "Attributes": {"IpmiPwd": "` + value + `", "PwdMinLen": 8,` +
				` "VncPwds": ["arPlanted4Kd"], "SnmpCommunityName": "cnPlanted2Lq",` +
				` "PwdExpires": true, "VncPwd": "", "KeyType": "SSH", "AdminPassword": "pwPlanted7Kq"}, "Actions":` +
				` {"#Bios.ChangePassword": {"PasswordName@Redfish.AllowableValues": ["AdminPassword"]}}}`
			in := small(t, nil, jsonAt(bios, body))
			out, r := sanitized(t, in, testKey)
			rep := reportOf(t, out)
			var got []reportFinding
			for _, f := range rep.Findings {
				if f.Matcher == "credential" {
					got = append(got, f)
				}
			}
			places := map[string]int{"/Attributes/<match>#1": len(value), "/Attributes/<match>/0": len("arPlanted4Kd"),
				"/Attributes/<match>#2": len("cnPlanted2Lq")}
			names := map[string]string{"/Attributes/<match>#1": "IpmiPwd", "/Attributes/<match>/0": "VncPwds",
				"/Attributes/<match>#2": "SnmpCommunityName"}
			if r.code != 1 || len(got) != len(places) {
				t.Fatalf("exit %d, findings %+v; want exit 1 and a credential finding at each hidden name", r.code, got)
			}
			for _, f := range got {
				n, ok := places[f.Pointer]
				if !ok || f.File != fileOf(t, out, bios) || f.Kind != "scan" ||
					!strings.Contains(f.Context, strconv.Itoa(n)+" bytes") {
					t.Errorf("finding %+v; want one at a hidden name, giving the string's length", f)
				}
				// A capture holding no attribute registry is why nothing of its Bios is exempt; an array's string is
				// no attribute's value.
				why := strings.HasSuffix(f.Context, "; no attribute registry found")
				if why == strings.HasSuffix(f.Pointer, "/0") {
					t.Errorf("finding %+v; want the missing registry named for an attribute's string alone", f)
				}
			}
			data, err := os.ReadFile(defaultReport(out))
			if err != nil {
				t.Fatal(err)
			}
			v := runVerify(t, "--in", out)
			if v.code != 1 || remainsIn(string(data)+r.stdout+r.stderr+v.stdout+v.stderr, value, "arPlanted4Kd", "cnPlanted2Lq") {
				t.Errorf("verify exited %d, want 1; or the report or a run's output shows the value", v.code)
			}
			var lines []waiverLine
			for _, f := range got {
				lines = append(lines, credWaiverFor(f, names[f.Pointer], places[f.Pointer]))
			}
			waived := writeTemp(t, "waivers.jsonl", waivers(lines...))
			if _, w := sanitized(t, in, testKey, "--waivers", waived); w.code != 0 {
				t.Errorf("with the finding waived, exit %d, want 0", w.code)
			}
		})
	})

	t.Run("T-SAN-280", func(t *testing.T) {
		const bios = sys + "/Bios"
		t.Run("a vendor's flags, states, settings, lengths and key labels verify clean, kept as they were", func(t *testing.T) {
			attrs := map[string]any{"AdminPasswordStatus": "NotInstalled", "PowerOnPasswordPolicy": "Disabled",
				"KeyboardLayout": "US", "TpmKeyHierarchy": "Enabled", "HotKeySupport": "Enabled",
				"SecureBootKeyMode": "Standard", "NumLockKey": "On", "PasswordRequired": "No", "SetupPassword": "",
				"UserPasswordState": "Unlocked", "TokenType": "Bearer", "BootMenuKey": "F12", "KeyRepeatDelay": "Fast",
				"PasswordComplexityEnabled": "Enabled", "PwdMinLen": 8, "PasswordMaxLength": 1024,
				"PasswordHistoryCount": 5, "PasswordExpiryDays": 3650, "SessionTokenTimeout": 1800}
			data, err := json.Marshal(map[string]any{"@odata.type": "#Bios.v1_2_0.Bios", "Attributes": attrs})
			if err != nil {
				t.Fatal(err)
			}
			out, r := sanitized(t, small(t, nil, jsonAt(bios, string(data))), testKey)
			if r.code != 0 {
				t.Fatalf("exit %d, findings %+v; want a clean run", r.code, reportOf(t, out).Findings)
			}
			if v := runVerify(t, "--in", out); v.code != 0 {
				t.Errorf("verify exited %d, want 0", v.code)
			}
			doc := decoded(t, bodyFor(t, out, bios))
			for k, want := range attrs {
				if got, _ := valueAt(doc, "/Attributes/"+k); fmt.Sprint(got) != fmt.Sprint(want) {
					t.Errorf("%s became %v, want %v", k, got, want)
				}
			}
		})
		t.Run("a vendor's credentials, by word, by a key's ending and by a member above, each flag", func(t *testing.T) {
			body := `{"@odata.type": "#Bios.v1_2_0.Bios", "Attributes": {"BmcCredential": "rvPlanted21",
  "Authorization": "Basic rvPlanted22", "SnmpPsk": "rvPlanted23", "ApiKey": "rvPlanted24", "LicenseKey2": "rvPlanted25",
  "SshKeys": ["rvPlanted26"], "BootPwd": 73019428, "PasswordExpiration": "rvPlanted27"},
  "Oem": {"Rv": {"IpmiPwd": {"Value": "rvPlanted28"}}}}`
			out, r := sanitized(t, small(t, nil, jsonAt(bios, body)), testKey)
			n := 0
			for _, f := range reportOf(t, out).Findings {
				if f.Matcher == "credential" && !f.Waived {
					n++
				}
			}
			if r.code != 1 || n != 9 {
				t.Errorf("exit %d with %d credential findings, want 1 and 9", r.code, n)
			}
			if v := runVerify(t, "--in", out); v.code != 1 {
				t.Errorf("verify exited %d, want 1", v.code)
			}
		})
	})

	t.Run("T-SAN-281", func(t *testing.T) {
		const bios = sys + "/Bios"
		attrs := func(member, value string) string {
			return `{"@odata.type": "#Bios.v1_2_0.Bios", "Attributes": {"` + member + `": "` + value + `"}}`
		}
		first := small(t, nil, jsonAt(bios, attrs("VncPwd", "rvPlanted31")))
		out, r := sanitized(t, first, testKey)
		var found reportFinding
		for _, f := range reportOf(t, out).Findings {
			if f.Matcher == "credential" {
				found = f
			}
		}
		if r.code != 1 || found.Pointer == "" {
			t.Fatalf("exit %d, no credential finding to waive", r.code)
		}
		bound := writeTemp(t, "bound.jsonl", waivers(credWaiverFor(found, "VncPwd", len("rvPlanted31"))))
		t.Run("a credential waiver waives the value under its member name of its length", func(t *testing.T) {
			out, r := sanitized(t, first, testKey, "--waivers", bound)
			if r.code != 0 {
				t.Fatalf("exit %d, want 0", r.code)
			}
			if v := runVerify(t, "--in", out, "--waivers", bound); v.code != 0 {
				t.Errorf("verify exited %d, want 0", v.code)
			}
		})
		t.Run("another member's value or another length at the same place stands; a waiver of the place alone waives none",
			func(t *testing.T) {
				for name, c := range map[string]struct{ in, waiver string }{
					"another member":    {small(t, nil, jsonAt(bios, attrs("IpmiPwd", "rvPlanted32"))), bound},
					"another length":    {small(t, nil, jsonAt(bios, attrs("VncPwd", "rvPlanted3233"))), bound},
					"no name or length": {first, writeTemp(t, "place.jsonl", waivers(waiverFor(found, "a test")))},
				} {
					out, r := sanitized(t, c.in, testKey, "--waivers", c.waiver)
					if r.code != 1 {
						t.Errorf("%s: exit %d, want 1", name, r.code)
					}
					if v := runVerify(t, "--in", out, "--waivers", c.waiver); v.code != 1 {
						t.Errorf("%s: verify exited %d, want 1", name, v.code)
					}
					rep := reportOf(t, out)
					if len(rep.UnusedWaivers) != 1 || rep.UnusedWaivers[0].Name != "" {
						t.Errorf("%s: unused waivers %+v; want the one, its member name left out", name, rep.UnusedWaivers)
					}
				}
			})
		t.Run("a name or a length on a waiver of another matcher is refused", func(t *testing.T) {
			w := waiverLine{File: "bodies/1.json", Pointer: "/X", Matcher: "mac", Name: "X", Reason: "a test"}
			r := runSanitize(t, "--in", first, "--out", filepath.Join(t.TempDir(), "out"), "--key", keyFile(t, testKey),
				"--waivers", writeTemp(t, "bad.jsonl", waivers(w)))
			if r.code != 2 {
				t.Errorf("exit %d, want 2", r.code)
			}
		})
	})
}

// shortAt says whether the input's value at a shown pointer of line i is a string of one to three letters and digits.
func shortAt(t *testing.T, d *capdir.Dir, i int, pointer string) bool {
	v, ok := valueAt(bodyAt(t, d, i), pointer)
	s, isString := v.(string)
	n := 0
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			n++
		}
	}
	return ok && isString && n > 0 && n < 4
}

// tagLine is one line of a capture built for its ETags: a request, its headers and its body, if any.
type tagLine struct {
	method, url string
	status      int
	sent, got   [][2]string
	body        string
	bodiless    bool
}

// tagCapture writes a capture directory of the lines given.
func tagCapture(t *testing.T, ls ...tagLine) string {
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
	for i, l := range ls {
		sent := l.sent
		if sent == nil {
			sent = [][2]string{}
		}
		req := capdir.Request{Seq: i + 1, Phase: "crawl", Method: l.method, URL: l.url, Status: l.status,
			Reason: http.StatusText(l.status), ReqHeaders: sent, RespHeaders: l.got}
		if !l.bodiless {
			if req.Body, err = w.Body(req.Seq, l.got, strings.NewReader(l.body)); err != nil {
				t.Fatal(err)
			}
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

// droppedTagsSwept holds a dropped ETag's tag swept from the whole output: other lines' ETags and conditions, other
// bodies' members and text; a tag dropped nowhere stays wherever it is.
func droppedTagsSwept(t *testing.T) {
	t.Run("a dropped tag goes wherever it stands; a tag dropped nowhere stays", func(t *testing.T) {
		const tag = `W/"ABCD1234"`
		js := [2]string{"Content-Type", "application/json"}
		etag := func(v string) [2]string { return [2]string{"ETag", v} }
		u := func(n string) string { return "/redfish/v1/Systems/" + n }
		in := tagCapture(t,
			tagLine{"GET", u("1"), 200, nil, [][2]string{js, etag(tag)},
				`{"SerialNumber":"SNPLANT00001","@odata.etag":"W/\"ABCD1234\"","Id":"1"}`, false},
			tagLine{"GET", u("1"), 304, [][2]string{{"If-None-Match", tag}, {"If-Range", tag}}, [][2]string{etag(tag)}, "",
				true},
			tagLine{"PATCH", u("1"), 412, [][2]string{{"If-Match", tag}}, [][2]string{js, etag(tag)},
				`{"error":{"message":"etag W/\"ABCD1234\" does not match"}}`, false},
			tagLine{"GET", u("2"), 200, [][2]string{{"If-None-Match", `"UNCHANGED1"`}}, [][2]string{js, etag(`"UNCHANGED1"`)},
				`{"Id":"2","@odata.etag":"\"UNCHANGED1\""}`, false},
			tagLine{"GET", u("3"), 200, nil, [][2]string{js},
				`{"Id":"3","SerialNumber":"SNPLANT00001","@odata.etag":"W/\"ONLYBODY\""}`, false},
			tagLine{"GET", u("4"), 200, nil, [][2]string{js, etag(`"DUP1"`)},
				`{"SerialNumber":"SNPLANT00001","@odata.etag":"\"DUP1\"","@odata.etag":"\"DUP1\""}`, false},
			tagLine{"GET", "/redfish/v1/Systems", 200, nil, [][2]string{js, etag(`"COLL"`)},
				`{"Members":[{"@odata.id":"/redfish/v1/Systems/1","@odata.etag":"W/\"ABCD1234\""},` +
					`{"@odata.id":"/redfish/v1/Systems/2","@odata.etag":"\"UNCHANGED1\""}]}`, false},
		)
		din := openCapture(t, in)
		out, r := sanitized(t, in, testKey, "--drop-etags")
		if v := runVerify(t, "--in", out); r.code != 0 || v.code != 0 {
			t.Errorf("sanitize exited %d and verify %d (%q), want 0 and 0", r.code, v.code, v.stderr)
		}
		dout := openCapture(t, out)
		for i, o := range din.Requests {
			got := dout.Requests[i]
			keeps := o.URL == u("2")
			if e := header(got.RespHeaders, "ETag"); (len(e) > 0) != keeps {
				t.Errorf("line %d (%s %d) has ETags %q", i+1, o.URL, o.Status, e)
			}
			for k, h := range o.ReqHeaders {
				want := h[1]
				if !keeps {
					want = fmt.Sprintf("<redacted:%d>", len(h[1]))
				}
				if got.ReqHeaders[k][1] != want {
					t.Errorf("line %d's %s became %q, want %q", i+1, h[0], got.ReqHeaders[k][1], want)
				}
			}
			if got.Body == nil {
				continue
			}
			b := bodyOf(t, dout, i)
			if !json.Valid(b) {
				t.Errorf("line %d's body is no longer JSON: %s", i+1, b)
			}
			if has := strings.Contains(string(b), "@odata.etag"); has != (keeps || o.URL == "/redfish/v1/Systems") {
				t.Errorf("line %d's body %s", i+1, b)
			}
		}
		coll := string(bodyOf(t, dout, lineOf(t, din, "/redfish/v1/Systems")))
		if !strings.Contains(coll, `"@odata.etag":"\"UNCHANGED1\""`) || strings.Count(coll, "@odata.etag") != 1 {
			t.Errorf("the collection became %s, want only its member's dropped tag gone", coll)
		}
		var doc struct {
			DroppedETags []struct{ URL string }
		}
		if err := json.Unmarshal(readFile(t, defaultReport(out)), &doc); err != nil {
			t.Fatal(err)
		}
		var listed []string
		for _, d := range doc.DroppedETags {
			listed = append(listed, d.URL)
		}
		want := []string{"/redfish/v1/Systems", u("1"), u("3"), u("4")}
		if slices.Sort(listed); !slices.Equal(listed, want) {
			t.Errorf("droppedETags lists %q, want %q once each", listed, want)
		}
		if left := remaining(t, out, r, "ABCD1234", "ONLYBODY", "DUP1", "COLL\""); len(left) > 0 {
			t.Errorf("%q remain", left)
		}
	})
	t.Run("in the fixture every dropped tag goes, the conditional probe's included", func(t *testing.T) {
		in, _ := slimBuild(t)
		din := openCapture(t, in)
		out, _ := sanitized(t, in, testKey, "--keep-logs", "--drop-etags")
		dout := openCapture(t, out)
		dropped := map[string]bool{}
		for i, o := range din.Requests {
			if e := header(o.RespHeaders, "ETag"); len(e) > 0 && len(header(dout.Requests[i].RespHeaders, "ETag")) == 0 {
				dropped[e[0]] = true
			}
		}
		if len(dropped) == 0 {
			t.Fatal("no ETag was dropped")
		}
		conditions := 0
		for i, o := range dout.Requests {
			for _, h := range slices.Concat(o.RespHeaders, o.ReqHeaders) {
				if dropped[h[1]] {
					t.Errorf("line %d keeps a dropped tag in %s", i+1, h[0])
				}
			}
			conditions += len(header(din.Requests[i].ReqHeaders, "If-None-Match"))
		}
		if conditions == 0 {
			t.Fatal("the fixture sends no condition")
		}
	})
}

// remainsIn says whether text holds any of the values.
func remainsIn(text string, values ...string) bool {
	return slices.ContainsFunc(values, func(v string) bool { return strings.Contains(text, v) })
}
