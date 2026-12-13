// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"strconv"
	"strings"
	"testing"
)

// enumSchema is a schema whose enum members are the words a ruled secret may equal, in prose and whole.
const enumSchema = `{"$schema": "http://json-schema.org/draft-07/schema#", "title": "#RvFan.v1_0_0", "definitions": {
  "ControlMode": {"type": "string", "enum": ["Automatic", "Override"],
  "enumDescriptions": {"Automatic": "Automatic control.", "Override": "Override control."},
  "enumVersionAdded": {"Automatic": "v1_0_0", "Override": "v1_0_0"}}}}`

// secretAt is a body whose token member, which base classes a secret, holds v.
func secretAt(v string) string { return `{"Oem": {"Rv": {"RvAccessToken": ` + quoted(v) + `}}}` }

// kept are the findings of out that report an original of class kept where it stands.
func kept(r wantReport, class string) []reportFinding {
	var out []reportFinding
	for _, f := range r.Findings {
		if f.Matcher == "kept-"+class {
			out = append(out, f)
		}
	}
	return out
}

// reviewedIn counts the places of file that r lists for review.
func reviewedIn(r wantReport, file string) int {
	n := 0
	for _, l := range r.Review {
		if l.File == file {
			n++
		}
	}
	return n
}

func TestSecretWords(t *testing.T) {
	t.Run("T-SAN-283", func(t *testing.T) {
		const fan = sys + "/Fan"
		t.Run("a ruled secret that is a vocabulary word, in any case, is kept and listed where a string holds it whole, "+
			"and replaced inside longer strings", func(t *testing.T) {
			for v, w := range map[string]string{"Automatic": "Automatic", "automatic": "Automatic", "OVERRIDE": "Override"} {
				fanBody := `{"Id": "` + w + `", "ControlMode": "` + w + `", "Description": "Mode ` + w + ` or Manual.",
  "Oem": {"Rv": {"Rv_` + w + `_Mode": true}}}`
				in := small(t, nil, jsonAt(sys, secretAt(v)), jsonAt(fan, fanBody), jsonAt(shapeSchema, enumSchema))
				out, _ := sanitized(t, in, testKey)
				red := "<redacted:" + strconv.Itoa(len(v)) + ">"
				if got := stringAt(t, bodyFor0(t, out, sys), "/Oem/Rv/RvAccessToken"); got != red {
					t.Errorf("%s: the token became %q, want it redacted where it stood", v, got)
				}
				f := bodyFor0(t, out, fan)
				for _, ptr := range []string{"/Id", "/ControlMode"} {
					if got := stringAt(t, f, ptr); got != w {
						t.Errorf("%s: %s became %q, want the whole word kept", v, ptr, got)
					}
				}
				if got := stringAt(t, f, "/Description"); got != "Mode "+red+" or Manual." {
					t.Errorf("%s: the description became %q, want the word in it replaced", v, got)
				}
				schema := bodyFor0(t, out, shapeSchema)
				for _, ptr := range []string{"/definitions/ControlMode/enum/0", "/definitions/ControlMode/enum/1"} {
					if got := stringAt(t, schema, ptr); got != "Automatic" && got != "Override" {
						t.Errorf("%s: the schema's enum value %s became %q", v, ptr, got)
					}
				}
				if got := stringAt(t, schema, "/definitions/ControlMode/enumDescriptions/"+w); got != red+" control." {
					t.Errorf("%s: the schema's prose became %q, want the word in it replaced", v, got)
				}
				if _, ok := valueAt(schema, "/definitions/ControlMode/enumVersionAdded/"+w); !ok {
					t.Errorf("%s: the schema's enum key was rewritten", v)
				}
				r := reportOf(t, out)
				if k := kept(r, "secret"); len(k) > 0 {
					t.Errorf("%s: kept-secret findings %+v", v, k)
				}
				for u, want := range map[string]int{sys: 1, fan: 2, shapeSchema: 1} {
					if got := reviewedIn(r, fileOf(t, out, u)); got != want {
						t.Errorf("%s: %s has %d places listed for review, want %d: %+v", v, u, got, want, r.Review)
					}
				}
			}
		})
		t.Run("a word password echoed in a message, a note and its encodings is replaced inside text, kept and listed whole",
			func(t *testing.T) {
				const acct, events, note = "/redfish/v1/AccountService/Accounts/1", sys + "/RvEvents", sys + "/RvNote"
				in := small(t, nil, jsonAt(acct, `{"UserName": "rvop", "Password": "ADMIN"}`),
					jsonAt(events, `{"Message": "password set to ADMIN by rvop", "RvText": "pw QURNSU4= set",
  "RvBase": "QURNSU4=", "RvEscaped": "set%20to%20%41DMIN"}`),
					jsonAt(note, `{"Oem": {"Rv": {"Note": "ADMIN", "RvWhole": "%41DMIN"}}}`))
				out, ran := sanitized(t, in, testKey)
				e := bodyFor0(t, out, events)
				for _, ptr := range []string{"/Message", "/RvText", "/RvBase", "/RvEscaped"} {
					if got := stringAt(t, e, ptr); holdsFold(got, "ADMIN") || strings.Contains(got, "QURNSU4") ||
						strings.Contains(got, "%41DMIN") {
						t.Errorf("%s kept the password: %q", ptr, got)
					}
				}
				if got := stringAt(t, e, "/Message"); !strings.HasPrefix(got, "password set to <redacted:5> by ") {
					t.Errorf("the message became %q", got)
				}
				n := bodyFor0(t, out, note)
				if got := stringAt(t, n, "/Oem/Rv/Note"); got != "ADMIN" {
					t.Errorf("the note became %q, want the whole word kept", got)
				}
				if got := stringAt(t, n, "/Oem/Rv/RvWhole"); got != "%41DMIN" {
					t.Errorf("the escaped whole word became %q, want it kept", got)
				}
				r := reportOf(t, out)
				if got := reviewedIn(r, fileOf(t, out, note)); got != 2 {
					t.Errorf("the note's whole words: %d places listed for review, want 2: %+v", got, r.Review)
				}
				if got := reviewedIn(r, fileOf(t, out, events)); got != 0 {
					t.Errorf("the replaced echoes: %d places listed for review, want none: %+v", got, r.Review)
				}
				if ran.code != 0 {
					t.Errorf("exited %d", ran.code)
				}
			})
		t.Run("a word password in a link is kept and listed only as a whole segment of its path, and replaced in text "+
			"after a link or a file's path", func(t *testing.T) {
			const acct, events, image = "/redfish/v1/AccountService/Accounts/1", sys + "/RvEvents", sys + "/RvImage"
			in := small(t, nil, jsonAt(acct, `{"UserName": "rvop", "Password": "ADMIN"}`),
				jsonAt(events, `{"Message": "fetched https://h.example/fw.bin, password set to ADMIN",
  "RvLog": "/var/log/auth: password ADMIN accepted", "RvAfter": "see https://h.example/a/ADMIN then ADMIN",
  "RvInside": "/a/x.ADMIN/b", "RvSaved": "fetched https://h.example/fw.bin to x/ADMIN",
  "RvFile": "/a/ADMIN.bin", "RvWide": "https://h.example/a\u0161x/ADMIN"}`),
				jsonAt(image, `{"Image": "nfs://h.example/export/ADMIN/img.iso"}`))
			out, ran := sanitized(t, in, testKey)
			e := bodyFor0(t, out, events)
			for ptr, want := range map[string]string{"/Message": ".invalid/fw.bin, password set to <redacted:5>",
				"/RvLog": "/var/log/auth: password <redacted:5> accepted", "/RvInside": "/a/x.<redacted:5>/b",
				"/RvAfter": ".invalid/a/ADMIN then <redacted:5>", "/RvSaved": " to x/<redacted:5>",
				"/RvWide": "x/<redacted:5>", "/RvFile": "/a/<redacted:5>.bin"} {
				if got := stringAt(t, e, ptr); !strings.HasSuffix(got, want) {
					t.Errorf("%s became %q, want %q", ptr, got, want)
				}
			}
			if got := stringAt(t, bodyFor0(t, out, image), "/Image"); !strings.HasSuffix(got, ".invalid/export/ADMIN/img.iso") {
				t.Errorf("the image link became %q, want its segment kept", got)
			}
			r := reportOf(t, out)
			for u, want := range map[string]int{events: 1, image: 1} {
				if got := reviewedIn(r, fileOf(t, out, u)); got != want {
					t.Errorf("%s has %d places listed for review, want %d: %+v", u, got, want, r.Review)
				}
			}
			if ran.code != 0 {
				t.Errorf("exited %d", ran.code)
			}
		})
		t.Run("a ruled secret that a Manufacturer holds alone is a word unless a rule also gave it as a name",
			func(t *testing.T) {
				const maker, board, note = "Rvmakerco", sys + "/Board", sys + "/RvNote"
				for named, want := range map[bool]bool{false: true, true: false} {
					rs := []served{jsonAt(sys, secretAt(maker)), jsonAt(board, classify("Manufacturer", maker)),
						jsonAt(note, `{"Note": "`+maker+`", "Line": "made by `+maker+`"}`)}
					if named {
						rs = append(rs, jsonAt(sys+"/Host", classify("HostName", maker)))
					}
					out, _ := sanitized(t, small(t, nil, rs...), testKey)
					n := bodyFor0(t, out, note)
					if got := stringAt(t, n, "/Note") == maker; got != want {
						t.Errorf("named %v: the whole note kept %v, want %v", named, got, want)
					}
					if got := stringAt(t, n, "/Line"); holdsFold(got, maker) {
						t.Errorf("named %v: the line kept the secret: %q", named, got)
					}
				}
			})
		t.Run("a ruled secret equal to a member name and a path segment is kept in Ids, names and links", func(t *testing.T) {
			const power = "/redfish/v1/Chassis/1/Power"
			in := small(t, nil, jsonAt("/redfish/v1/Chassis/1", `{"Power": {"@odata.id": "`+power+`"}}`),
				jsonAt(power, `{"@odata.id": "`+power+`", "Id": "Power"}`),
				jsonAt(sys, `{"Password": "Power", "Id": "Power", "Name": "Power", "Note": "Power on"}`))
			out, _ := sanitized(t, in, testKey)
			d := openCapture(t, out)
			got := bodyAt(t, d, 2)
			for ptr, want := range map[string]string{"/Password": "<redacted:5>", "/Id": "Power", "/Name": "Power",
				"/Note": "<redacted:5> on"} {
				if g := stringAt(t, got, ptr); g != want {
					t.Errorf("%s became %q, want %q", ptr, g, want)
				}
			}
			if link := stringAt(t, bodyAt(t, d, 0), "/Power/@odata.id"); link != power || d.Requests[1].URL != power {
				t.Errorf("link %q, url %q; want both kept", link, d.Requests[1].URL)
			}
			if k := kept(reportOf(t, out), "secret"); len(k) > 0 {
				t.Errorf("kept-secret findings %+v", k)
			}
		})
		t.Run("a ruled secret that is no word is swept wherever it stands", func(t *testing.T) {
			const token = "Kq7zRvPlanted"
			echo := `{"Description": "token ` + token + ` set", "Note": "` + strings.ToLower(token) + `"}`
			in := small(t, nil, jsonAt(sys, secretAt(token)), jsonAt(fan, echo))
			out, ran := sanitized(t, in, testKey)
			if left := remaining(t, out, ran, token); len(left) > 0 {
				t.Errorf("the secret stayed in the output: the sweep did not take it")
			}
		})
	})
}

func TestEnumeratedAttributesRun(t *testing.T) {
	t.Run("T-SAN-285", func(t *testing.T) {
		const reg = "/redfish/v1/Registries/RvBiosRegistry.v1_0_0.json"
		registry := `{"@odata.type": "#AttributeRegistry.v1_3_8.AttributeRegistry", "Id": "RvBiosRegistry.v1_0_0",
  "RegistryEntries": {"Attributes": [{"AttributeName": "RvSetupPwdLock", "Type": "Enumeration",
  "Value": [{"ValueName": "Unlocked"}, {"ValueName": "Locked"}]}]}}`
		bios := `{"@odata.type": "#Bios.v1_2_0.Bios", "AttributeRegistry": "RvBiosRegistry.v1_0_0",
  "Attributes": {"RvSetupPwdLock": "Locked"}}`
		t.Run("sanitize and verify read a listed enumeration value as no credential, and flag it with no registry",
			func(t *testing.T) {
				for _, c := range []struct {
					rs   []served
					want int
				}{{[]served{jsonAt(reg, registry), jsonAt(sys+"/Bios", bios)}, 0}, {[]served{jsonAt(sys+"/Bios", bios)}, 1}} {
					out, ran := sanitized(t, small(t, nil, c.rs...), testKey)
					n := 0
					for _, f := range reportOf(t, out).Findings {
						if f.Matcher == "credential" {
							n++
						}
					}
					if n != c.want || ran.code != min(c.want, 1) {
						t.Errorf("with %d bodies: %d credential findings, exit %d; want %d", len(c.rs), n, ran.code, c.want)
					}
					if v := runVerify(t, "--in", out); v.code != min(c.want, 1) {
						t.Errorf("with %d bodies verify exited %d (%q)", len(c.rs), v.code, v.stderr)
					}
				}
			})
	})
}
