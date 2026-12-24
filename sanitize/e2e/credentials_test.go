// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/tyto/internal/format/trace"
	"github.com/sineferro/tyto/sanitize"
)

const (
	rvBiosURL     = "/redfish/v1/Systems/RV1/Bios"
	rvRegistryURL = "/redfish/v1/Registries/RvBios.v1_0_0.json"
)

// rvAttributes is an attribute registry served at url whose attributes are given as a name and a type each.
func rvAttributes(url string, attrs ...[2]string) reply {
	var list []string
	for _, a := range attrs {
		list = append(list, fmt.Sprintf(`{"AttributeName":%q,"Type":%q}`, a[0], a[1]))
	}
	return okJSON(url, `{"@odata.type":"#AttributeRegistry.v1_3_8.AttributeRegistry","Id":"RvBios.v1_0_0","RegistryEntries":`+
		`{"Attributes":[`+strings.Join(list, ",")+`]}}`)
}

// rvResource is a resource served at url of the type given, holding the members given.
func rvResource(url, typ, members string) reply {
	return okJSON(url, `{"@odata.id":"`+url+`","@odata.type":"#`+typ+`.v1_2_0.`+typ+`","Id":"RV","Name":"rv",`+members+`}`)
}

// credentialsAt are the pointers of the credential findings of a report, sorted, each with its offset when it has one.
func credentialsAt(r wantReport) []string {
	var out []string
	for _, f := range r.Findings {
		if f.Matcher != "credential" {
			continue
		}
		at := f.Pointer
		if f.Offset > 0 {
			at += fmt.Sprintf("+%d", f.Offset)
		}
		out = append(out, at)
	}
	slices.Sort(out)
	return out
}

func TestTypedPasswords(t *testing.T) {
	const value, echo = "rvPlanted31Qz", "a note that says rvPlanted31Qz aloud"
	typed := rvAttributes(rvRegistryURL, [2]string{"SETUP001", "Password"}, [2]string{"SETUP002", "String"},
		[2]string{"PartNumber", "Password"})
	bios := func(attrs string) reply {
		return rvResource(rvBiosURL, "Bios", `"AttributeRegistry":"RvBios.v1_0_0","Attributes":{`+attrs+`}`)
	}
	system := rvResource("/redfish/v1/Systems/RV1", "ComputerSystem", `"Oem":{"Rv":{"Note":"`+echo+
		`","SETUP001":"rvStays01","State":"Enabled","Slot":"ab1"}},"Attributes":{"SETUP001":"rvStays04"}`)
	t.Run("T-SAN-288", func(t *testing.T) {
		t.Run("a Bios attribute any registry copy types Password is redacted, in any order read, and its echoes with it",
			func(t *testing.T) {
				held := bios(`"SETUP001":"` + value + `","SETUP002":"rvStays02","PartNumber":"rvStays03"`)
				untyped := rvAttributes("/redfish/v1/Systems/RV1/Bios/BiosRegistry", [2]string{"SETUP001", "String"})
				for what, rs := range map[string][]reply{
					"the registry first": {typed, held, system}, "the registry last": {system, held, typed},
					"a copy that types it otherwise": {untyped, held, system, typed},
					"a registry the body does not name": {rvAttributes("/redfish/v1/Rv/Other", [2]string{"SETUP001",
						"Password"}), held, system},
				} {
					out, _ := sanitized(t, handmade(t, rs), testKey)
					got := decoded(t, bodyFor(t, out, rvBiosURL))
					for ptr, want := range map[string]string{"/Attributes/SETUP001": "<redacted:13>",
						"/Attributes/SETUP002": "rvStays02", "/Attributes/PartNumber": "rvStays03"} {
						if v := stringAt(t, got, ptr); v != want {
							t.Errorf("%s: %s is %q, want %q", what, ptr, v, want)
						}
					}
					sys := decoded(t, bodyFor(t, out, "/redfish/v1/Systems/RV1"))
					if v := stringAt(t, sys, "/Oem/Rv/Note"); v != "a note that says <redacted:13> aloud" {
						t.Errorf("%s: the echo reads %q", what, v)
					}
					for ptr, want := range map[string]string{"/Oem/Rv/SETUP001": "rvStays01",
						"/Attributes/SETUP001": "rvStays04"} {
						if v := stringAt(t, sys, ptr); v != want {
							t.Errorf("%s: the same name in no Bios body, at %s, reads %q", what, ptr, v)
						}
					}
					r := reportOf(t, out)
					if at := credentialsAt(r); len(at) > 0 || r.Counts.Redacted != 1 {
						t.Errorf("%s: credential findings at %v, %d redacted in place, want one", what, at, r.Counts.Redacted)
					}
				}
			})
		t.Run("a setting's word so typed goes there and where a credential's name holds it alone; what looks a secret everywhere",
			func(t *testing.T) {
				const url = "/redfish/v1/Managers/RV"
				for v, swept := range map[string]bool{"Auto": false, "0000": false, "Administrator": false,
					"Not Installed": false, "Installed": false, "PowerState": false, "73019428": false, "rvplantedword": false,
					"Rv-1x": false, "NOT INSTALLED": false,
					"Rv-planted": true, "RvPlanted": true, "rv planted 9": true} {
					gone := fmt.Sprintf("<redacted:%d>", len(v))
					schema := okJSON("/redfish/v1/JsonSchemas/Rv.json", `{"BindPw":"`+v+`"}`)
					other := rvResource(url, "Manager", `"SnmpPw":73019428,"Description":"The `+v+
						` setting","Oem":{"Rv":{"Mode":"`+v+`","BindPw":"`+v+`","VncPwd":"the `+v+`","Conf":"{\"BindPw\":\"`+v+
						`\",\"Mode\":\"`+v+`\"}"}}`)
					out, _ := sanitized(t, handmade(t, []reply{typed, bios(`"SETUP001":"` + v + `"`), other, schema}), testKey)
					if got := stringAt(t, decoded(t, bodyFor(t, out, rvBiosURL)), "/Attributes/SETUP001"); got != gone {
						t.Errorf("%s: its own attribute reads %q", v, got)
					}
					w := v
					if swept {
						w = gone
					}
					if s := stringAt(t, decoded(t, bodyFor(t, out, schema.url)), "/BindPw"); s != w {
						t.Errorf("%s: a schema's own word reads %q, want %q", v, s, w)
					}
					got := decoded(t, bodyFor(t, out, url))
					if n, _ := valueAt(got, "/SnmpPw"); fmt.Sprint(n) != "73019428" {
						t.Errorf("%s: a number reads %v", v, n)
					}
					for ptr, want := range map[string]string{"/Description": "The " + w + " setting", "/Oem/Rv/Mode": w,
						"/Oem/Rv/BindPw": gone, "/Oem/Rv/VncPwd": "the " + w,
						"/Oem/Rv/Conf": `{"BindPw":"` + gone + `","Mode":"` + w + `"}`} {
						if s := stringAt(t, got, ptr); s != want {
							t.Errorf("%s: %s reads %q, want %q", v, ptr, s, want)
						}
					}
				}
			})
		t.Run("a word, a short value and a mask are redacted where they stand and nowhere else; none is no value",
			func(t *testing.T) {
				for v, want := range map[string]string{`"Enabled"`: "<redacted:7>", `"ab1"`: "<redacted:3>",
					`"****"`: "<redacted:4>", `"<redacted:12>"`: "<redacted:12>",
					`""`: "", `null`: "<nil>"} {
					out, _ := sanitized(t, handmade(t, []reply{typed, bios(`"SETUP001":` + v), system}), testKey)
					got, _ := valueAt(decoded(t, bodyFor(t, out, rvBiosURL)), "/Attributes/SETUP001")
					if fmt.Sprint(got) != want {
						t.Errorf("%s became %v, want %q", v, got, want)
					}
					sys := decoded(t, bodyFor(t, out, "/redfish/v1/Systems/RV1"))
					for ptr, stays := range map[string]string{"/Oem/Rv/State": "Enabled", "/Oem/Rv/Slot": "ab1"} {
						if v := stringAt(t, sys, ptr); v != stays {
							t.Errorf("%s became %q", ptr, v)
						}
					}
					if n := len(reportOf(t, out).Findings); n > 0 {
						t.Errorf("%s: %d findings", v, n)
					}
				}
			})
		t.Run("the registry the Bios names decides over another", func(t *testing.T) {
			own := rvAttributes(rvRegistryURL, [2]string{"SETUP001", "String"})
			other := okJSON("/redfish/v1/Registries/RvOther.json", strings.ReplaceAll(typed.body, "RvBios", "RvOther"))
			out, r := sanitized(t, handmade(t, []reply{other, bios(`"SETUP001":"` + value + `"`), own}), testKey)
			if v := stringAt(t, decoded(t, bodyFor(t, out, rvBiosURL)), "/Attributes/SETUP001"); v != value || r.code != 0 {
				t.Errorf("exit %d, the value became %q", r.code, v)
			}
		})
		t.Run("a Bios inside another resource is judged, and any object that names a registry held", func(t *testing.T) {
			const url, gone = "/redfish/v1/Rv/Holder", "<redacted:13>"
			const attrs = `"Attributes":{"SETUP001":"` + value + `","SETUP002":"rvStays02"}`
			named := `"AttributeRegistry":"RvBios.v1_0_0",` + attrs
			elsewhere := strings.Replace(named, "v1_0", "v2_0", 1)
			vendors := okJSON(typed.url, strings.Replace(typed.body, "#AttributeRegistry.v1_3_8.", "#RvRegistry.v1_0_0.Rv", 1))
			none := okJSON(typed.url, strings.Replace(typed.body, "@odata.type", "Kind", 1))
			for what, c := range map[string]struct {
				registry            reply
				typ, body, at, want string
			}{
				"a Bios expanded in a system": {typed, "ComputerSystem",
					`"Bios":{"@odata.type":"#Bios.v1_2_0.Bios",` + attrs + `}`, "/Bios", gone},
				"a vendor's attributes":              {typed, "RvAttributes", named, "", gone},
				"an Oem member of the Bios":          {typed, "Bios", `"Oem":{"Rv":{` + named + `}}`, "/Oem/Rv", gone},
				"by a registry of a vendor's type":   {vendors, "RvAttributes", named, "", gone},
				"by a registry of no type":           {none, "RvAttributes", named, "", gone},
				"an object that names no registry":   {typed, "RvAttributes", attrs, "", value},
				"one that names a registry not held": {typed, "RvAttributes", elsewhere, "", value},
			} {
				out, _ := sanitized(t, handmade(t, []reply{c.registry, rvResource(url, c.typ, c.body)}), testKey)
				got := decoded(t, bodyFor(t, out, url))
				for name, want := range map[string]string{"SETUP001": c.want, "SETUP002": "rvStays02"} {
					if v := stringAt(t, got, c.at+"/Attributes/"+name); v != want {
						t.Errorf("%s: %s reads %q, want %q", what, name, v, want)
					}
				}
			}
		})
		t.Run("a registry cut short tells what it gives before the cut, and that it was not read to its end", func(t *testing.T) {
			whole := typed.body
			for what, c := range map[string]struct{ body, want string }{
				"its last brackets missing": {whole[:len(whole)-3], "<redacted:13>"},
				"nothing of it read":        {whole[:20], value},
			} {
				in := handmade(t, []reply{okJSON(rvRegistryURL, c.body), bios(`"SETUP001":"` + value + `"`)})
				out, r := sanitized(t, in, testKey)
				if v := stringAt(t, decoded(t, bodyFor(t, out, rvBiosURL)), "/Attributes/SETUP001"); v != c.want {
					t.Errorf("%s: the value became %q, want %q", what, v, c.want)
				}
				f := reportOf(t, out).Findings
				if len(f) != 1 || f[0].Matcher != "registry" || f[0].Kind != "notice" || r.code == 0 {
					t.Errorf("%s: exit %d with findings %+v, want the registry's notice", what, r.code, f)
				}
			}
		})
		t.Run("a licence in a string has its signature replaced, and its name and date are no findings", func(t *testing.T) {
			const at = "/redfish/v1/LicenseService"
			sig := strings.Repeat("Ab3+", 85) + "Ab=="
			licence := func(member, v string) reply {
				return rvResource(at, "LicenseService", `"Licenses":["{\"ProductKey\":{\"Node\":{\"`+member+
					`\":\"`+v+`\"},\"Signature\":\"`+sig+`\"}}"]`)
			}
			for member, findings := range map[string]int{"LicenseName": 0, "CreateDate": 0, "create_date": 0, "Code": 1,
				"Update": 1} {
				out, _ := sanitized(t, handmade(t, []reply{licence(member, "rvPlain81Qz")}), testKey)
				v := stringAt(t, decoded(t, bodyFor(t, out, at)), "/Licenses/0")
				if at := credentialsAt(reportOf(t, out)); len(at) != findings || strings.Contains(v, sig[:20]) {
					t.Errorf("%s: credential findings at %v, the signature kept %t", member, at, strings.Contains(v, sig[:20]))
				}
			}
		})
		t.Run("a password in an array is left, and is a finding", func(t *testing.T) {
			out, _ := sanitized(t, handmade(t, []reply{typed, bios(`"SETUP001":["` + value + `"]`)}), testKey)
			at := credentialsAt(reportOf(t, out))
			v := stringAt(t, decoded(t, bodyFor(t, out, rvBiosURL)), "/Attributes/SETUP001/0")
			if v != value || !slices.Equal(at, []string{"/Attributes/<match>/0"}) {
				t.Errorf("the value reads %q, credential findings at %v", v, at)
			}
		})
		t.Run("a number so typed keeps its type, so it is a finding", func(t *testing.T) {
			out, _ := sanitized(t, handmade(t, []reply{typed, bios(`"SETUP001":73019428,"SETUP002":73019428`), system}), testKey)
			if at := credentialsAt(reportOf(t, out)); !slices.Equal(at, []string{"/Attributes/<match>"}) {
				t.Errorf("credential findings at %v", at)
			}
		})
	})
}

// A trace sanitized alone, with no capture, knows a password's attribute by a registry it holds, wherever it was served.
func TestTraceTypedPasswords(t *testing.T) {
	const value, echo = "rvPlanted81Qz", "a note that says rvPlanted81Qz aloud"
	line := func(r reply) handLine { return get(r.url, 200, jsonType, r.body) }
	registry := line(rvAttributes(rvRegistryURL, [2]string{"SETUP001", "Password"}, [2]string{"SETUP002", "String"}))
	bios := func(v string) handLine {
		return line(rvResource(rvBiosURL, "Bios", `"Attributes":{"SETUP001":`+v+`,"SETUP002":"rvStays02","RvPwdLock":"Locked"}`))
	}
	system := line(rvResource("/redfish/v1/Systems/RV1", "ComputerSystem",
		`"Oem":{"Rv":{"Note":"`+echo+`"}},"Attributes":{"SETUP001":"rvStays04"}`))
	at := func(out string, seq int, ptr string) string {
		return stringAt(t, decoded(t, answerAt(t, out, seq)), ptr)
	}
	for what, lines := range map[string][]handLine{
		"the registry first": {registry, bios(`"` + value + `"`), system},
		"the registry last":  {system, bios(`"` + value + `"`), registry},
	} {
		for _, extra := range [][]string{nil, {"--keep-logs"}} {
			_, out, tr := handled(t, lines, extra...)
			for i, l := range tr.Lines {
				for ptr, want := range map[string]map[string]string{
					rvBiosURL: {"/Attributes/SETUP001": "<redacted:13>", "/Attributes/SETUP002": "rvStays02"},
					"/redfish/v1/Systems/RV1": {"/Oem/Rv/Note": "a note that says <redacted:13> aloud",
						"/Attributes/SETUP001": "rvStays04"},
				}[string(l.RawPath)] {
					if got := at(out, i+1, ptr); got != want {
						t.Errorf("%s, %v: %s of %s is %q, want %q", what, extra, ptr, l.RawPath, got, want)
					}
				}
			}
			// The setting whose own name reads as a credential's is a finding as before, no registry exempting it.
			for _, f := range reportAt(t, out).Findings {
				if f.Matcher != "credential" || f.Pointer != "/Attributes/<match>" ||
					!strings.HasSuffix(f.Context, "no rule classes") {
					t.Errorf("%s, %v: finding %+v", what, extra, f)
				}
			}
		}
	}
	t.Run("a value set by a request is redacted there and in its echoes", func(t *testing.T) {
		set := sent("PATCH", rvBiosURL+"/Settings", jsonType,
			`{"Attributes":{"SETUP001":"`+value+`","SETUP002":"rvStays02"},"Oem":{"SETUP001":"rvStays04"}}`, 200, jsonType, `{}`)
		_, out, _ := handled(t, []handLine{set, system, registry})
		want := `{"Attributes":{"SETUP001":"<redacted:13>","SETUP002":"rvStays02"},"Oem":{"SETUP001":"rvStays04"}}`
		if got := string(readFile(t, filepath.Join(out, "bodies/1.req"))); got != want {
			t.Errorf("the request became %s, want %s", got, want)
		}
		if got := at(out, 2, "/Oem/Rv/Note"); got != "a note that says <redacted:13> aloud" {
			t.Errorf("the echo reads %q", got)
		}
	})
	t.Run("a setting's word a request sets goes there, and where a credential's name holds it", func(t *testing.T) {
		set := sent("PATCH", rvBiosURL+"/Settings", jsonType, `{"Attributes":{"SETUP001":"0000"}}`, 200, jsonType, `{}`)
		_, out, _ := handled(t, []handLine{set, registry, line(rvResource("/redfish/v1/Managers/RV", "Manager",
			`"Oem":{"Rv":{"Mode":"0000","BindPw":"0000"}}`))})
		if got := string(readFile(t, filepath.Join(out, "bodies/1.req"))); got != `{"Attributes":{"SETUP001":"<redacted:4>"}}` {
			t.Errorf("the request became %s", got)
		}
		if mode, pw := at(out, 3, "/Oem/Rv/Mode"), at(out, 3, "/Oem/Rv/BindPw"); mode != "0000" || pw != "<redacted:4>" {
			t.Errorf("elsewhere the setting reads %q and the password %q", mode, pw)
		}
	})
	t.Run("a number in an answer is a finding, of verify too, and with no registry nothing is known", func(t *testing.T) {
		for what, c := range map[string]struct {
			lines []handLine
			want  int
		}{
			"with the registry": {[]handLine{bios(`73019428`), registry}, 2}, "without one": {[]handLine{bios(`73019428`)}, 1},
		} {
			_, out, _ := handled(t, c.lines)
			if at := credentialsAt(reportAt(t, out)); len(at) != c.want {
				t.Errorf("%s: credential findings at %v, want %d", what, at, c.want)
			}
			ts, err := sanitize.ScanTrace(out, "", "", func(trace.Line) bool { return false })
			if err != nil {
				t.Fatal(err)
			}
			if len(ts.Findings) != c.want {
				t.Errorf("%s: verify finds %+v, want %d", what, ts.Findings, c.want)
			}
			ts.Close()
		}
		_, out, _ := handled(t, []handLine{bios(`"` + value + `"`), system})
		if got := at(out, 1, "/Attributes/SETUP001"); got != value {
			t.Errorf("with no registry the value became %q", got)
		}
	})
}

func TestEmbeddedCredentials(t *testing.T) {
	const url = "/redfish/v1/Managers/RV"
	t.Run("T-SAN-289", func(t *testing.T) {
		t.Run("a credential in JSON a string holds is found where it stands, one a rule names redacted, and a waiver binds one",
			func(t *testing.T) {
				in := handmade(t, []reply{rvResource(url, "Manager",
					`"Oem":{"Rv":{"Config":"{\"rootPwdHash\":\"rvPlanted42\",`+
						`\"vncPwdHash\":\"rvPlanted43\",\"Password\":\"rvPlanted44\"}"}}`)})
				out, _ := sanitized(t, in, testKey)
				const swept = `{"rootPwdHash":"rvPlanted42","vncPwdHash":"rvPlanted43","Password":"<redacted:11>"}`
				if v := stringAt(t, decoded(t, bodyFor(t, out, url)), "/Oem/Rv/Config"); v != swept {
					t.Errorf("the string became %s, want %s", v, swept)
				}
				r := reportOf(t, out)
				if at := credentialsAt(r); !slices.Equal(at, []string{"/Oem/<match>/<match>+16", "/Oem/<match>/<match>+43"}) {
					t.Fatalf("credential findings at %q", at)
				}
				list := writeTemp(t, "w.jsonl", waivers(credWaiverFor(r.Findings[0], "rootPwdHash", 11),
					credWaiverFor(r.Findings[1], "rootPwdHash", 11)))
				out, _ = sanitized(t, in, testKey, "--waivers", list)
				if r := reportOf(t, out); len(r.Findings) != 2 || !r.Findings[0].Waived || r.Findings[1].Waived {
					t.Errorf("with a waiver of each place, the second under the first's name: %+v", r.Findings)
				}
			})
	})
}

// A header whose name would be a credential's in a body is redacted, and its value swept where it looks a secret.
func TestCaptureHeaders(t *testing.T) {
	r := rvResource("/redfish/v1/Managers/RV", "Manager", `"Description":"by rvPlanted90Qz"`)
	r.headers = append(r.headers, [2]string{"X-Bind-Pw", "rvPlanted90Qz"}, [2]string{"X-Bypass", "RvStays90"})
	out, _ := sanitized(t, handmade(t, []reply{r}), testKey)
	lines := string(readFile(t, filepath.Join(out, "requests.jsonl")))
	if !strings.Contains(lines, `["X-Bind-Pw","<redacted:13>"],["X-Bypass","RvStays90"]`) {
		t.Errorf("the headers became %s", lines)
	}
	if v := stringAt(t, decoded(t, bodyFor(t, out, r.url)), "/Description"); v != "by <redacted:13>" {
		t.Errorf("the echo reads %q", v)
	}
}

func TestCredentialShapes(t *testing.T) {
	const (
		url   = "/redfish/v1/Managers/RV"
		crypt = "$5$rvsalt$rvPlantedHash./0123456rvPlantedHash./012345"
		jwt   = "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiJydiJ9.rv-Planted_Signature0123"
	)
	t.Run("T-SAN-290", func(t *testing.T) {
		t.Run("a crypt hash and a JSON web token are findings under any name, and no text of the report shows one",
			func(t *testing.T) {
				in := handmade(t, []reply{rvResource(url, "Manager",
					`"Description":"shadow root:`+crypt+`:19000","Oem":{"Rv":{"Text":"`+jwt+
						`","Conf":"{\"a\":\"`+jwt+`\"}"}}`)})
				out, r := sanitized(t, in, testKey)
				var got []string
				for _, f := range reportOf(t, out).Findings {
					got = append(got, f.Matcher+" "+f.Pointer)
				}
				slices.Sort(got)
				want := []string{"crypt /Description", "jwt /Oem/<match>/<match>", "jwt /Oem/<match>/<match>"}
				if !slices.Equal(got, want) {
					t.Errorf("findings %q, want %q", got, want)
				}
				text := string(withReport(t, out)["(report)"]) + r.text()
				if strings.Contains(text, "rvPlantedHash") || strings.Contains(text, "rv-Planted") {
					t.Error("the report or what the run printed shows a credential")
				}
			})
	})
}
