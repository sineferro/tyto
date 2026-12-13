// SPDX-License-Identifier: BSD-3-Clause

package sanitize

import (
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sineferro/tyto/internal/rules"
)

// credFound runs the scan of one answer at url, with the body's rules or, for a trace's answer, none but those its
// credentials are read by, and gives each credential finding's place as written, with its member name and length.
func credFound(t *testing.T, body string, set, creds *rules.Set) map[string][2]any {
	t.Helper()
	s, err := newScanner(scanOptions{creds: creds}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return credsOf(t, s, body, set)
}

// credsOf is credFound with the scanner given.
func credsOf(t *testing.T, s *scanner, body string, set *rules.Set) map[string][2]any {
	t.Helper()
	if err := s.scanBody("bodies/1.json", "/redfish/v1/Systems/1/Bios", 200, nil, opened{plain: []byte(body)}, set,
		true); err != nil {
		t.Fatal(err)
	}
	out := map[string][2]any{}
	for _, r := range s.raw {
		if r.matcher == credMatcher {
			out[r.written] = [2]any{r.name, r.length}
		}
	}
	return out
}

// bundledWith is base and a bundled file of the rules given, which may keep and list for review as a roost's may not.
func bundledWith(t *testing.T, props ...string) *rules.Set {
	t.Helper()
	base, err := rules.Embedded("base")
	if err != nil {
		t.Fatal(err)
	}
	text := "apiVersion: tyto/v1\nkind: SanitizerRules\nrevision: 1\nproperties:\n"
	for _, p := range props {
		text += "  - " + p + "\n"
	}
	extra, err := rules.Parse("extra", []byte(text), rules.Bundled)
	if err != nil {
		t.Fatal(err)
	}
	set, err := rules.New(base, extra)
	if err != nil {
		t.Fatal(err)
	}
	return set
}

func baseRules(t testing.TB) *rules.Set {
	t.Helper()
	set, err := ruleSet("", "")
	if err != nil {
		t.Fatal(err)
	}
	return set
}

func TestCredentialNames(t *testing.T) {
	t.Run("T-SAN-274", func(t *testing.T) {
		t.Run("a credential's name holds its word or ends in key; a flag's, a state's or a setting's is not", func(t *testing.T) {
			for _, n := range []string{"IpmiPwd", "RootPasswd", "DiskPassphraseValue", "OAuthSecretValue", "ApiTokenValue",
				"SnmpCommunityName", "BmcCredential", "Authorization", "SnmpPsk", "ApiKey", "SshKeys", "LicenseKey2",
				"pass", "PASS", "HMACKEY"} {
				if !credMember(n) {
					t.Errorf("%s: not read as a credential's name", n)
				}
			}
			for _, n := range []string{"AdminPasswordStatus", "PowerOnPasswordPolicy", "SecureBootKeyMode",
				"UserPasswordState", "TokenType", "PasswordRequired", "PasswordComplexityEnabled", "HotKeySupport",
				"KeyboardLayout", "TpmKeyHierarchy", "KeyRepeatDelay", "Passage", "Bypass", "Name", "Monkeys2Count"} {
				if credMember(n) {
					t.Errorf("%s: read as a credential's name", n)
				}
			}
		})
		t.Run("four letters or digits or more may be a secret; a switch's word or a key's label is not", func(t *testing.T) {
			for v, want := range map[string]bool{"On": false, "F12": false, "--x-": false, "abcd": true, "ab-12": true,
				"été!": false, "étés": true} {
				if got := secretLike(v); got != want {
					t.Errorf("%q: %v, want %v", v, got, want)
				}
			}
		})
		t.Run("a whole number of four digits or more may be one, unless its name measures or counts", func(t *testing.T) {
			for _, c := range []struct {
				name, raw string
				want      bool
			}{{"BootPwd", "7301", true}, {"BootPwd", "-7301", true}, {"BootPwd", "730", false}, {"BootPwd", "73.01", false},
				{"BootPwd", "7e301", false}, {"PasswordMaxLength", "1024", false}, {"PasswordHistoryCount", "1000", false},
				{"PasswordExpiryDays", "3650", false}, {"TokenLifetimeSeconds", "3600", false},
				{"TokenLifetimeMinutes", "1440", false}, {"SessionTokenTimeout", "1800", false},
				{"SnmpCommunityPort", "1161", false}} {
				if got := secretNumber(c.name, c.raw); got != c.want {
					t.Errorf("%s %s: %v, want %v", c.name, c.raw, got, c.want)
				}
			}
		})
	})
}

func TestCredentialFindings(t *testing.T) {
	base := baseRules(t)
	t.Run("T-SAN-275", func(t *testing.T) {
		t.Run("a standard property name is exempt only as the schemas spell it, and not under Attributes or Oem",
			func(t *testing.T) {
				body := `{"@odata.type": "#ManagerAccount.v1_13_0.ManagerAccount", "PasswordExpiration": "2027-01-01T00:00:00Z",
  "passwordExpiration": "2027-01-01T00:00:00Z", "Attributes": {"PasswordExpiration": "rvPlanted01"},
  "Oem": {"Rv": {"PasswordExpiration": "rvPlanted02"}}, "CommunityStrings": [{"Name": "rvread"}],
  "Links": {"Oem": {"Rv": {"CommunityStrings": [{"Name": "rvread"}]}}}}`
				want := map[string][2]any{"/passwordExpiration": {"passwordExpiration", 20},
					"/Attributes/PasswordExpiration":        {"PasswordExpiration", 11},
					"/Oem/Rv/PasswordExpiration":            {"PasswordExpiration", 11},
					"/Links/Oem/Rv/CommunityStrings/0/Name": {"Name", 6}}
				if got := credFound(t, body, base, nil); !maps.Equal(got, want) {
					t.Errorf("findings %v, want %v", got, want)
				}
			})
		t.Run("an enum value of the schemas is no property name, so it exempts no member", func(t *testing.T) {
			body := `{"PasswordWithLocalKey": "rvPlanted03", "ProgrammedKey": "rvPlanted04"}`
			want := map[string][2]any{"/PasswordWithLocalKey": {"PasswordWithLocalKey", 11},
				"/ProgrammedKey": {"ProgrammedKey", 11}}
			if got := credFound(t, body, base, nil); !maps.Equal(got, want) {
				t.Errorf("findings %v, want %v", got, want)
			}
		})
	})
	t.Run("T-SAN-276", func(t *testing.T) {
		t.Run("a credential's name over a member flags the strings and numbers under it, but a flag's", func(t *testing.T) {
			body := `{"Oem": {"Rv": {"IpmiPwd": {"Value": "rvPlanted05", "Kind": {"Text": "rvPlanted06"}},
  "ApiKey": {"KeyType": "Bearer", "Value": "rvPlanted07"}, "VncPwds": [["rvPlanted08"]], "BootPwd": 73019428,
  "PwdMinLen": 8, "PasswordMaxLength": 1024, "AdminPassword": {"Value": "rvPlanted09"}, "BiosPassword": 73019428}},
  "Actions": {"#Bios.ChangePassword": {"target": "/redfish/v1/Systems/1/Bios/Actions/Rv",
  "PasswordName@Redfish.AllowableValues": ["AdminPassword"]}}}`
			want := map[string][2]any{"/Oem/Rv/IpmiPwd/Value": {"Value", 11}, "/Oem/Rv/IpmiPwd/Kind/Text": {"Text", 11},
				"/Oem/Rv/ApiKey/Value": {"Value", 11}, "/Oem/Rv/VncPwds/0/0": {"VncPwds", 11},
				"/Oem/Rv/BootPwd": {"BootPwd", 8}}
			if got := credFound(t, body, base, nil); !maps.Equal(got, want) {
				t.Errorf("findings %v, want %v", got, want)
			}
		})
		t.Run("a redaction, an empty string and a short word are no finding", func(t *testing.T) {
			body := `{"Oem": {"Rv": {"IpmiPwd": "<redacted:12>", "VncPwd": "", "NumLockKey": "On", "BootMenuKey": "F12"}}}`
			if got := credFound(t, body, base, nil); len(got) != 0 {
				t.Errorf("findings %v", got)
			}
		})
	})
	t.Run("T-SAN-277", func(t *testing.T) {
		set := bundledWith(t, "{property: LegacyPwd, action: review}", "{property: VaultTokens, action: keep}")
		t.Run("a credential's name under a keep or a review rule is ruled: the roost has said what it holds", func(t *testing.T) {
			body := `{"Oem": {"Rv": {"LegacyPwd": "rvPlanted10", "VaultTokens": {"Primary": "rvPlanted11"},
  "TokenVersion": "rvPlanted12", "OtherPwd": "rvPlanted13"}}}`
			want := map[string][2]any{"/Oem/Rv/OtherPwd": {"OtherPwd", 11}}
			if got := credFound(t, body, set, nil); !maps.Equal(got, want) {
				t.Errorf("findings %v, want %v", got, want)
			}
		})
	})
	t.Run("T-SAN-278", func(t *testing.T) {
		const body = `{"Oem": {"Rv": {"BmcPwd": "rvPlanted14", "AdminPassword": "rvPlanted15"}}}`
		t.Run("a trace's answer is read for credentials by the rules it is given, and exempts nothing else",
			func(t *testing.T) {
				want := map[string][2]any{"/Oem/Rv/BmcPwd": {"BmcPwd", 11}}
				if got := credFound(t, body, nil, base); !maps.Equal(got, want) {
					t.Errorf("findings %v, want %v", got, want)
				}
				if got := credFound(t, body, nil, nil); len(got) != 0 {
					t.Errorf("with no rules given, findings %v", got)
				}
				s, err := newScanner(scanOptions{creds: base}, nil)
				if err != nil {
					t.Fatal(err)
				}
				kept := `{"Oem": {"Rv": {"Hash": "aa:bb:cc:12:34:56", "MinPasswordLength": 8}}}`
				if err := s.scanBody("trace/bodies/1.resp", "/redfish/v1/Managers/1", 200, nil, opened{plain: []byte(kept)},
					nil, true); err != nil {
					t.Fatal(err)
				}
				if len(s.review) != 0 || !slices.ContainsFunc(s.raw, func(r rawFinding) bool { return r.matcher == "mac" }) {
					t.Errorf("a trace's answer had a rule exempt a shape or list a review: %+v, review %+v", s.raw, s.review)
				}
			})
		t.Run("a line of a file of fixed fields is never read for credentials, links' keys among them", func(t *testing.T) {
			s, err := newScanner(scanOptions{creds: base}, nil)
			if err != nil {
				t.Fatal(err)
			}
			line := `{"from": "/redfish/v1", "pointer": "/Systems", "raw": "/redfish/v1/Systems", "key": "/redfish/v1/Systems",` +
				` "action": "follow"}`
			if err := (&jsonScan{s: s, file: "links.jsonl", prefix: []string{"0"}}).run([]byte(line)); err != nil {
				t.Fatal(err)
			}
			if slices.ContainsFunc(s.raw, func(r rawFinding) bool { return r.matcher == credMatcher }) {
				t.Errorf("a link's key was a credential finding: %+v", s.raw)
			}
		})
	})
	t.Run("T-SAN-279", func(t *testing.T) {
		t.Run("a schema document's prose under a credential's name is no finding", func(t *testing.T) {
			body := `{"$id": "http://rv.example/RvAccount.json", "definitions": {"RvAccount": {"properties": {"IpmiPwd":
  {"description": "The IPMI password of the account.", "readonly": false}}}}}`
			s, err := newScanner(scanOptions{}, nil)
			if err != nil {
				t.Fatal(err)
			}
			if err := s.scanBody("bodies/1.json", "/redfish/v1/JsonSchemas/RvAccount.json", 200, nil,
				opened{plain: []byte(body)}, base, true); err != nil {
				t.Fatal(err)
			}
			if slices.ContainsFunc(s.raw, func(r rawFinding) bool { return r.matcher == credMatcher }) {
				t.Errorf("findings %+v", s.raw)
			}
		})
		t.Run("a registry's current and default values of a password attribute are findings, verbatim or not",
			func(t *testing.T) {
				body := `{"@odata.type": "#AttributeRegistry.v1_3_0.AttributeRegistry", "RegistryEntries": {"Attributes": [
  {"AttributeName": "AdminPassword", "CurrentValue": "rvPlanted16", "Type": "Password", "DefaultValue": "rvPlanted17"},
  {"AttributeName": "SetupPassword", "Type": "Password", "CurrentValue": null, "DefaultValue": ""},
  {"AttributeName": "AssetTag", "Type": "String", "CurrentValue": "rvPlanted18", "DefaultValue": "rvPlanted19"}]}}`
				want := map[string][2]any{"/RegistryEntries/Attributes/0/CurrentValue": {"CurrentValue", 11},
					"/RegistryEntries/Attributes/0/DefaultValue": {"DefaultValue", 11}}
				for _, c := range []struct {
					url        string
					set, creds *rules.Set
				}{{"/redfish/v1/Registries/RvBios.1.0.0", base, nil}, {"/redfish/v1/Systems/1/Bios", base, nil},
					{"/redfish/v1/Registries/RvBios.1.0.0", nil, base}} {
					url := c.url
					s, err := newScanner(scanOptions{creds: c.creds}, nil)
					if err != nil {
						t.Fatal(err)
					}
					if err := s.scanBody("bodies/1.json", url, 200, nil, opened{plain: []byte(body)}, c.set, true); err != nil {
						t.Fatal(err)
					}
					got := map[string][2]any{}
					for _, r := range s.raw {
						if r.matcher == credMatcher {
							got[r.written] = [2]any{r.name, r.length}
						}
					}
					if !maps.Equal(got, want) {
						t.Errorf("%s: findings %v, want %v", url, got, want)
					}
				}
			})
	})
}

// rvRegistry is an attribute registry of the Id given, its attributes each a name, a type and the values it lists,
// each value shown by a name of its own that could be a secret.
func rvRegistry(id string, attrs ...[]string) string {
	var list []string
	for _, a := range attrs {
		var values []string
		for _, v := range a[2:] {
			values = append(values, `{"ValueName": "`+v+`", "ValueDisplayName": "RvShown`+v+`"}`)
		}
		list = append(list, `{"AttributeName": "`+a[0]+`", "Type": "`+a[1]+`", "Value": [`+strings.Join(values, ", ")+`]}`)
	}
	return `{"@odata.type": "#AttributeRegistry.v1_3_8.AttributeRegistry", "Id": "` + id +
		`", "RegistryEntries": {"Attributes": [` + strings.Join(list, ", ") + `]}}`
}

// rvFile is a registry file giving the locations for the registry name.
func rvFile(name string, uris ...string) string {
	var locs []string
	for _, u := range uris {
		locs = append(locs, `{"Language": "en", "Uri": "`+u+`"}`)
	}
	return `{"@odata.type": "#MessageRegistryFile.v1_1_5.MessageRegistryFile", "Id": "RvFile", "Registry": "` + name +
		`", "Location": [` + strings.Join(locs, ", ") + `]}`
}

// rvBios is a Bios body naming the registry given and holding the attributes given, by name.
func rvBios(registry string, attrs map[string]string) string {
	var list []string
	for _, k := range slices.Sorted(maps.Keys(attrs)) {
		list = append(list, `"`+k+`": "`+attrs[k]+`"`)
	}
	return `{"@odata.type": "#Bios.v1_2_0.Bios", "AttributeRegistry": "` + registry + `", "Attributes": {` +
		strings.Join(list, ", ") + `}, "Oem": {"Rv": {"RvSetupPwdLock": "Locked"}}}`
}

// attrDoc is a body the first pass reads: where it is served, and its type, or none to read it from the body.
type attrDoc struct{ url, body, typ string }

// enumFound is credFound for a Bios body read after the first pass has read it and the documents given; left, when
// positive, is what that pass may keep.
func enumFound(t *testing.T, bios string, left int, docs ...attrDoc) map[string][2]any {
	t.Helper()
	return credsOf(t, firstPassed(t, bios, left, docs...), bios, baseRules(t))
}

// whyFound is the context of each credential finding of the Bios body enumFound reads, by its pointer as written.
func whyFound(t *testing.T, bios string, left int, docs ...attrDoc) map[string]string {
	t.Helper()
	s := firstPassed(t, bios, left, docs...)
	credsOf(t, s, bios, baseRules(t))
	out := map[string]string{}
	for _, r := range s.raw {
		if r.matcher == credMatcher {
			out[r.written] = r.context
		}
	}
	return out
}

// firstPassed is a scanner whose first pass has read the Bios body and the documents given.
func firstPassed(t *testing.T, bios string, left int, docs ...attrDoc) *scanner {
	t.Helper()
	s, err := newScanner(scanOptions{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if left > 0 {
		s.attrLeft = left
	}
	for i, d := range append([]attrDoc{{url: "/redfish/v1/Systems/1/Bios", body: bios}}, docs...) {
		if d.typ == "" {
			d.typ, _ = rules.TypeOf([]byte(d.body))
		}
		s.attributes(d.typ, "bodies/"+strconv.Itoa(i+1)+".json", d.url, []byte(d.body))
	}
	return s
}

func TestEnumeratedAttributes(t *testing.T) {
	const id, at = "RvBiosRegistry.v1_0_0", "/redfish/v1/Registries/RvBiosRegistry.v1_0_0.json"
	reg := rvRegistry(id, []string{"RvSetupPwdLock", "Enumeration", "Unlocked", "Locked"},
		[]string{"RvAdminPwdText", "String"}, []string{"RvBootPwd", "Password"})
	all := map[string]string{"RvSetupPwdLock": "Locked", "RvAdminPwdText": "Locked", "RvBootPwd": "Locked",
		"RvOtherPwdLock": "Locked"}
	allFound := map[string][2]any{"/Attributes/RvSetupPwdLock": {"RvSetupPwdLock", 6},
		"/Attributes/RvAdminPwdText": {"RvAdminPwdText", 6}, "/Attributes/RvBootPwd": {"RvBootPwd", 6},
		"/Attributes/RvOtherPwdLock": {"RvOtherPwdLock", 6}, "/Oem/Rv/RvSetupPwdLock": {"RvSetupPwdLock", 6}}
	lock := func(v string) string { return rvBios(id, map[string]string{"RvSetupPwdLock": v}) }
	exempt := func(got map[string][2]any) bool { _, ok := got["/Attributes/RvSetupPwdLock"]; return !ok }
	t.Run("T-SAN-284", func(t *testing.T) {
		t.Run("a value the Bios's registry lists for an Enumeration attribute is no credential; any other value is",
			func(t *testing.T) {
				want := maps.Clone(allFound)
				delete(want, "/Attributes/RvSetupPwdLock")
				if got := enumFound(t, rvBios(id, all), 0, attrDoc{url: at, body: reg}); !maps.Equal(got, want) {
					t.Errorf("findings %v, want %v", got, want)
				}
				twice := rvRegistry(id, []string{"RvSetupPwdLock", "Enumeration", "Locked"},
					[]string{"RvSetupPwdLock", "Password"})
				reversed := rvRegistry(id, []string{"RvSetupPwdLock", "Password"},
					[]string{"RvSetupPwdLock", "Enumeration", "Locked"})
				for _, r := range []string{twice, reversed} {
					if got := enumFound(t, lock("Locked"), 0, attrDoc{url: at, body: r}); exempt(got) {
						t.Errorf("an attribute the registry also gives another type: findings %v", got)
					}
				}
				for _, v := range []string{"locked", "LOCKED", "Locked2", "RvShownLocked", "rvPlanted21"} {
					if got := enumFound(t, lock(v), 0, attrDoc{url: at, body: reg}); exempt(got) {
						t.Errorf("%q, which the registry does not list as a value's name as written, is no finding", v)
					}
				}
			})
		t.Run("only a string at /Attributes/<name> of a Bios body is read so", func(t *testing.T) {
			nested := `{"@odata.type": "#Bios.v1_2_0.Bios", "AttributeRegistry": "` + id + `", "RvSettings": ` +
				`{"RvSetupPwdLock": "Locked"}, "Attributes": {"RvInner": {"RvSetupPwdLock": "Locked"}, ` +
				`"RvSetupPwdLock": ["Locked"]}}`
			want := map[string][2]any{"/RvSettings/RvSetupPwdLock": {"RvSetupPwdLock", 6},
				"/Attributes/RvInner/RvSetupPwdLock": {"RvSetupPwdLock", 6},
				"/Attributes/RvSetupPwdLock/0":       {"RvSetupPwdLock", 6}}
			if got := enumFound(t, nested, 0, attrDoc{url: at, body: reg}); !maps.Equal(got, want) {
				t.Errorf("findings %v, want %v", got, want)
			}
			other := strings.Replace(lock("Locked"), "#Bios.v1_2_0.Bios", "#RvAttributes.v1_0_0.RvAttributes", 1)
			if got := enumFound(t, other, 0, attrDoc{url: at, body: reg}); exempt(got) {
				t.Errorf("a body of another type with the same members: findings %v", got)
			}
			keyed := `{"@odata.type": "#AttributeRegistry.v1_3_8.AttributeRegistry", "Id": "` + id + `", "RegistryEntries": ` +
				`{"Attributes": {"0": {"AttributeName": "RvSetupPwdLock", "Type": "Enumeration", ` +
				`"Value": [{"ValueName": "Locked"}]}}}}`
			if got := enumFound(t, lock("Locked"), 0, attrDoc{url: at, body: keyed}); exempt(got) {
				t.Errorf("a registry whose attributes are no array: findings %v", got)
			}
		})
		t.Run("the registry is found by its Id, or through the location a registry file gives for the name", func(t *testing.T) {
			const name, file = "RvBiosRegistry.1.0.0", "/redfish/v1/Registries/RvBiosRegistry.1.0.0"
			other := rvRegistry("RvOtherId", []string{"RvSetupPwdLock", "Enumeration", "Locked"})
			bios := rvBios(name, map[string]string{"RvSetupPwdLock": "Locked"})
			located := attrDoc{url: file, body: rvFile(name, at)}
			if got := enumFound(t, bios, 0, located, attrDoc{url: at, body: other}); !exempt(got) {
				t.Errorf("through the file's location, findings %v", got)
			}
			if got := enumFound(t, bios, 0, attrDoc{url: at, body: other}); exempt(got) {
				t.Errorf("with no file to resolve the name, findings %v", got)
			}
			naming := strings.Replace(reg, `"Id": `, `"AttributeRegistry": "RvElse", "Id": `, 1)
			if got := enumFound(t, lock("Locked"), 0, attrDoc{url: at, body: naming}); !exempt(got) {
				t.Errorf("a registry that holds an AttributeRegistry member of its own: findings %v", got)
			}
			if got := enumFound(t, bios, 0, attrDoc{url: file, body: rvFile(name, at, "/rv/missing.json")},
				attrDoc{url: at, body: other}); exempt(got) {
				t.Errorf("a location where no registry is: findings %v", got)
			}
		})
		t.Run("copies of a registry exempt only the values all list, by Id or by location, in any order", func(t *testing.T) {
			less := rvRegistry(id, []string{"RvSetupPwdLock", "Enumeration", "Unlocked"})
			const name, a, b = "RvBiosRegistry.1.0.0", "/rv/a.json", "/rv/b.json"
			typed := rvRegistry("RvOtherId", []string{"RvSetupPwdLock", "Password"})
			for _, c := range []struct {
				bios string
				docs []attrDoc
			}{
				{id, []attrDoc{{url: at, body: reg}, {url: "/redfish/v1/Systems/1/Bios/BiosRegistry", body: less}}},
				{id, []attrDoc{{url: "/redfish/v1/Systems/1/Bios/BiosRegistry", body: less}, {url: at, body: reg}}},
				{name, []attrDoc{{url: "/f/1", body: rvFile(name, a)}, {url: "/f/2", body: rvFile(name, b)},
					{url: a, body: strings.Replace(reg, id, "RvOtherId", 1)}, {url: b, body: typed}}},
				{name, []attrDoc{{url: "/f/2", body: rvFile(name, b)}, {url: "/f/1", body: rvFile(name, a)},
					{url: b, body: typed}, {url: a, body: strings.Replace(reg, id, "RvOtherId", 1)}}},
			} {
				got := enumFound(t, rvBios(c.bios, map[string]string{"RvSetupPwdLock": "Locked"}), 0, c.docs...)
				if exempt(got) {
					t.Errorf("Locked, which one copy does not list: findings %v", got)
				}
			}
			for _, docs := range [][]attrDoc{{{url: at, body: reg}, {url: "/b", body: less}},
				{{url: "/b", body: less}, {url: at, body: reg}}} {
				if got := enumFound(t, lock("Unlocked"), 0, docs...); !exempt(got) {
					t.Errorf("Unlocked, which both copies list: findings %v", got)
				}
			}
		})
		t.Run("a Bios body that names no registry, or a number, names none", func(t *testing.T) {
			noID := strings.Replace(reg, `"Id": "`+id+`", `, ``, 1)
			for what, c := range map[string]struct {
				bios string
				docs []attrDoc
			}{
				"an empty name": {lock("Locked"), []attrDoc{{url: at, body: strings.Replace(reg, id, "", 1)},
					{url: "/f", body: rvFile("", at)}}},
				"a number": {strings.Replace(lock("Locked"), `"`+id+`"`, `777`, 1), []attrDoc{
					{url: at, body: strings.Replace(reg, `"`+id+`"`, `777`, 1)},
					{url: "/f", body: strings.Replace(rvFile("x", at), `"x"`, `777`, 1)}}},
				"no Id at all": {strings.Replace(lock("Locked"), `"`+id+`"`, `""`, 1), []attrDoc{{url: at, body: noID}}},
			} {
				c.bios = strings.Replace(c.bios, `"AttributeRegistry": "`+id+`"`, `"AttributeRegistry": ""`, 1)
				if got := enumFound(t, c.bios, 0, c.docs...); exempt(got) {
					t.Errorf("%s: findings %v", what, got)
				}
			}
		})
		t.Run("with the registry missing, unreadable, misnamed or past the bound, every value is a finding",
			func(t *testing.T) {
				cut := reg[:len(reg)-3]
				long := "/rv/" + strings.Repeat("x", 200)
				for what, c := range map[string]struct {
					bios string
					docs []attrDoc
					left int
				}{"missing": {}, "misnamed": {docs: []attrDoc{{url: at, body: rvRegistry("RvOther.v1_0_0",
					[]string{"RvSetupPwdLock", "Enumeration", "Locked"})}}},
					"cut short":      {docs: []attrDoc{{url: at, body: cut, typ: "AttributeRegistry"}}},
					"past the bound": {docs: []attrDoc{{url: at, body: reg}}, left: 250},
					"a registry file past the bound": {docs: []attrDoc{{url: at, body: reg},
						{url: "/f", body: rvFile("RvX", long)}}, left: 900},
					"a Bios name past the bound": {bios: strings.Replace(rvBios(id, all), id, id+strings.Repeat(" ", 200), 1),
						docs: []attrDoc{{url: at, body: reg}}, left: 900},
				} {
					if c.bios == "" {
						c.bios = rvBios(id, all)
					}
					if got := enumFound(t, c.bios, c.left, c.docs...); !maps.Equal(got, allFound) {
						t.Errorf("%s: findings %v, want %v", what, got, allFound)
					}
				}
				if got := enumFound(t, rvBios(id, all), 900, attrDoc{url: at, body: reg}); maps.Equal(got, allFound) {
					t.Errorf("the bound the cases past it use leaves no room for the registry itself")
				}
			})
		t.Run("a credential at /Attributes/<name> of a Bios body says why no registry exempts it", func(t *testing.T) {
			const note = "a string of 6 bytes under a credential-like name no rule classes; "
			typed := func(typ string) string { return rvRegistry(id, []string{"RvSetupPwdLock", typ, "Locked"}) }
			less := rvRegistry(id, []string{"RvSetupPwdLock", "Enumeration", "Unlocked"})
			for _, c := range []struct {
				what, bios, why string
				docs            []attrDoc
				left            int
			}{
				{what: "no registry in the capture", why: "no attribute registry found"},
				{what: "a Bios body naming no registry", why: "no attribute registry found", bios: strings.Replace(lock("Locked"),
					`"AttributeRegistry": "`+id+`", `, "", 1), docs: []attrDoc{{url: at, body: reg}}},
				{what: "a location where no registry is", why: "no attribute registry found",
					bios: rvBios("RvBios.1.0.0", map[string]string{"RvSetupPwdLock": "Locked"}),
					docs: []attrDoc{{url: "/f", body: rvFile("RvBios.1.0.0", "/rv/missing.json")}}},
				{what: "a registry without the attribute", why: "registry lacks the attribute",
					docs: []attrDoc{{url: at, body: rvRegistry(id, []string{"RvOtherLock", "Enumeration", "Locked"})}}},
				{what: "a String", why: "registry types it String", docs: []attrDoc{{url: at, body: typed("String")}}},
				{what: "a Password", why: "registry types it Password", docs: []attrDoc{{url: at, body: typed("Password")}}},
				{what: "an Integer", why: "registry types it Integer", docs: []attrDoc{{url: at, body: typed("Integer")}}},
				{what: "a Boolean", why: "registry types it Boolean", docs: []attrDoc{{url: at, body: typed("Boolean")}}},
				{what: "a type of no Redfish word", why: "registry types it other",
					docs: []attrDoc{{url: at, body: typed("RvOddType")}}},
				{what: "a type word in another case", why: "registry types it other",
					docs: []attrDoc{{url: at, body: typed("enumeration")}}},
				{what: "an Enumeration also given another type", why: "registry types it Password",
					docs: []attrDoc{{url: at, body: rvRegistry(id, []string{"RvSetupPwdLock", "Enumeration", "Locked"},
						[]string{"RvSetupPwdLock", "Password"})}}},
				{what: "an unlisted value", why: "value not listed", docs: []attrDoc{{url: at, body: less}}},
				{what: "the bound", why: "registry bound passed", docs: []attrDoc{{url: at, body: reg}}, left: 250},
				{what: "copies listing apart", why: "registry copies disagree",
					docs: []attrDoc{{url: at, body: reg}, {url: "/b", body: less}}},
				{what: "copies typing apart", why: "registry copies disagree",
					docs: []attrDoc{{url: "/b", body: typed("String")}, {url: at, body: reg}}},
				{what: "a copy without the attribute", why: "registry copies disagree",
					docs: []attrDoc{{url: at, body: reg}, {url: "/b", body: rvRegistry(id)}}},
				{what: "copies typing alike", why: "registry types it String",
					docs: []attrDoc{{url: "/b", body: typed("String")}, {url: at, body: typed("String")}}},
			} {
				if c.bios == "" {
					c.bios = lock("Locked")
				}
				if got := whyFound(t, c.bios, c.left, c.docs...)["/Attributes/RvSetupPwdLock"]; got != note+c.why {
					t.Errorf("%s: context %q, want %q", c.what, got, note+c.why)
				}
			}
			const bare = "a string of 6 bytes under a credential-like name no rule classes"
			nested := `{"@odata.type": "#Bios.v1_2_0.Bios", "Attributes": {"RvInner": {"RvSetupPwdLock": "Locked"}, ` +
				`"RvListPwd": ["Locked"], "RvBootPwd": 73019428, "RvSetupPwdLock": "Locked"}, ` +
				`"Oem": {"Rv": {"RvSetupPwdLock": "Locked"}}}`
			want := map[string]string{"/Attributes/RvInner/RvSetupPwdLock": bare, "/Attributes/RvListPwd/0": bare,
				"/Attributes/RvBootPwd":      "a number of 8 digits under a credential-like name no rule classes",
				"/Attributes/RvSetupPwdLock": note + "no attribute registry found", "/Oem/Rv/RvSetupPwdLock": bare}
			if got := whyFound(t, nested, 0); !maps.Equal(got, want) {
				t.Errorf("contexts %v, want %v", got, want)
			}
			other := strings.Replace(lock("Locked"), "#Bios.v1_2_0.Bios", "#RvAttributes.v1_0_0.RvAttributes", 1)
			if got := whyFound(t, other, 0, attrDoc{url: at, body: less})["/Attributes/RvSetupPwdLock"]; got != bare {
				t.Errorf("a body of another type: context %q, want %q", got, bare)
			}
		})
		t.Run("a reason gives no attribute's name, value, registry Id or type as read", func(t *testing.T) {
			const name, value, rid, typ = "RvLeakAttrPwd", "vlLeak7Qz", "RvLeakRegId.v1_0_0", "RvLeakTypeWord"
			bios := rvBios(rid, map[string]string{name: value})
			for _, r := range []string{rvRegistry(rid, []string{name, typ, "Other"}),
				rvRegistry(rid, []string{name, "Enumeration", "Other"}),
				rvRegistry(rid, []string{"RvLeakOtherPwd", "Enumeration", value})} {
				got := whyFound(t, bios, 0, attrDoc{url: at, body: r})
				if len(got) == 0 {
					t.Fatalf("no finding of %s", r)
				}
				for p, ctx := range got {
					if strings.Contains(ctx, "RvLeak") || strings.Contains(ctx, value) {
						t.Errorf("%s: context %q holds what was read", p, ctx)
					}
				}
			}
		})
	})
}

// attrKept is what keeping a registry's types and enumerations costs.
func attrKept(r attrRegistry) int {
	n := 0
	for name := range r.types {
		n += len(name) + attrCost
	}
	for _, vs := range r.listed {
		n += attrCost + mapCost
		for v := range vs {
			n += len(v) + attrCost
		}
	}
	return n
}

// FuzzAttributes fuzzes the first pass's reading of a registry, a registry file or a Bios body under a bound: it
// keeps no more than it is charged, nothing past the bound, and a Bios body's scan after it reads.
func FuzzAttributes(f *testing.F) {
	const id = "RvBiosRegistry.v1_0_0"
	reg := rvRegistry(id, []string{"RvSetupPwdLock", "Enumeration", "Unlocked", "Locked"},
		[]string{"RvAdminPwdText", "String"}, []string{"RvSetupPwdLock", "Password"})
	for _, s := range []string{reg, rvRegistry(id), reg[:len(reg)-3], rvBios(id, map[string]string{"RvSetupPwdLock": "Locked"}),
		rvFile(id, "/redfish/v1/Registries/RvBios.json"), strings.Replace(rvFile(id, "/a"), `"/a"`, `7`, 1),
		`{"@odata.type": "#AttributeRegistry.v1_3_8.AttributeRegistry", "RegistryEntries": {"Attributes": {"0": ` +
			`{"AttributeName": "A", "Type": "Enumeration", "Value": [{"ValueName": "x"}]}}}}`, `[]`, ``} {
		f.Add([]byte(s), uint16(0))
		f.Add([]byte(s), uint16(250))
	}
	base := baseRules(f)
	f.Fuzz(func(t *testing.T, data []byte, left uint16) {
		s, err := newScanner(scanOptions{}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if left > 0 {
			s.attrLeft = int(left)
		}
		before := s.attrLeft
		typ, _ := rules.TypeOf(data)
		s.attributes(typ, "bodies/2.json", "/redfish/v1/Registries/RvBios.json", data)
		if s.attrLeft < 0 || s.attrLeft > before {
			t.Fatalf("left %d of %d", s.attrLeft, before)
		}
		if k := len(s.registries); k > 0 && attrKept(s.registries[k-1]) > before-s.attrLeft {
			t.Fatalf("kept %d bytes, charged %d", attrKept(s.registries[k-1]), before-s.attrLeft)
		}
		s.attributes("Bios", "bodies/1.json", "/redfish/v1/Systems/1/Bios", []byte(`{"AttributeRegistry": "`+id+`"}`))
		if s.attrOver && s.unlisted("bodies/1.json", "RvSetupPwdLock", "Locked") != "registry bound passed" {
			t.Fatal("past the bound, a registry still exempts")
		}
		bios := `{"AttributeRegistry": "` + id + `", "Attributes": {"RvSetupPwdLock": "Locked"}}`
		if err := s.scanBody("bodies/1.json", "/redfish/v1/Systems/1/Bios", 200, nil, opened{plain: []byte(bios)}, base,
			true); err != nil {
			t.Fatal(err)
		}
	})
}
