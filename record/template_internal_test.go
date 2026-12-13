// SPDX-License-Identifier: BSD-3-Clause

package record

import (
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/sineferro/tyto/internal/format/trace"
)

func TestLocationForms(t *testing.T) {
	const run = "127.0.0.1:8443"
	for value, want := range map[string]string{
		"https://bmc.example/x":            "https://" + run + "/x",
		"http://bmc.example/x":             "https://" + run + "/x",
		"HTTPS://bmc.example/x":            "https://" + run + "/x",
		"https://bmc.example":              "https://" + run,
		"https://bmc.example?x=//e":        "https://" + run + "?x=//e",
		"//bmc.example/x":                  "//" + run + "/x",
		"https://bmc\\evil.example/x":      "https://" + run + "/evil.example/x",
		"https://bmc\\@evil.example/x":     "https://" + run + "/@evil.example/x",
		"https://bmc.example/a\x01b\x7fc":  "https://" + run + "/a%01b%7Fc",
		"http:/evil.example/x":             "https://" + run + "/x",
		"http:evil.example/x":              "https://" + run + "/x",
		"https:\\\\evil.example/x":         "https://" + run + "/x",
		"https:///evil.example/x":          "https://" + run + "/x",
		"/\\evil.example/x":                "//" + run + "/x",
		"\\\\evil.example/x":               "//" + run + "/x",
		"\\/evil.example/x":                "//" + run + "/x",
		"/\t/evil.example/x":               "//" + run + "/x",
		"ht\ttps://evil.example/x":         "https://" + run + "/x",
		"https://bmc.example/a\tb":         "https://" + run + "/ab",
		"https://bmc.example@evil.example": "https://" + run,
	} {
		if got, ok := rewriteLocation(value, run); !ok || got != want {
			t.Errorf("%q: rewritten %v to %q, want %q", value, ok, got, want)
		}
	}
	for _, value := range []string{"/redfish/v1/Systems/1", "redfish/v1", "https:x/y", "ftp://evil.example/x",
		"mailto:a@evil.example", "/", "", "?x=//evil.example", "#//evil.example"} {
		if got, ok := rewriteLocation(value, run); ok || got != value {
			t.Errorf("%q: rewritten %v to %q, want it kept", value, ok, got)
		}
	}
}

var fzToken = regexp.MustCompile(`^\{id[0-9]*\}$`)

func FuzzTemplater(f *testing.F) {
	const uuid = "92384634-2938-2342-8820-489239905423"
	f.Add("/redfish/v1/Systems/"+uuid, `^SN-[0-9]+$`)
	f.Add("/redfish/v1/Managers/aa:bb:cc:dd:ee:ff/SN-1", `(`)
	f.Add("/redfish/v1/SessionService/Sessions/abc/{id1}/%2D", ``)
	f.Add("//a//123456///", `^x$`)
	f.Fuzz(func(t *testing.T, raw, rule string) {
		tm, err := NewTemplater([]string{rule})
		if err != nil {
			if tm, err = NewTemplater(nil); err != nil {
				t.Fatalf("no rules: %v", err)
			}
		}
		out := tm.Path(raw)
		if raw == "/redfish/v1/Systems/"+uuid && out != "/redfish/v1/Systems/{id1}" {
			t.Fatalf("the UUID seed: %q", out)
		}
		in, got := strings.Split(raw, "/"), strings.Split(out, "/")
		if len(in) != len(got) {
			t.Fatalf("%q has %d segments templated, %d raw", out, len(got), len(in))
		}
		for i := range in {
			if got[i] != in[i] && !fzToken.MatchString(got[i]) {
				t.Fatalf("segment %d became %q, neither kept nor a token", i, got[i])
			}
		}
		if again := tm.Path(raw); again != out {
			t.Fatalf("the same path templated %q, then %q", out, again)
		}
	})
}

func FuzzQuery(f *testing.F) {
	f.Add("$top=2&serial=S-PLANTED-0001&only")
	f.Add("$expand=.($levels=2)&&only=&$select=Id,Name&")
	f.Add("%24top=1&a=%ZZ&=x&$skip")
	f.Fuzz(func(t *testing.T, raw string) {
		ps := QueryParams(raw)
		if raw == "$top=2&serial=S-PLANTED-0001&only" {
			two := trace.Text("2")
			want := []trace.Param{{Name: "$top", Value: &two}, {Name: "serial"}, {Name: "only"}}
			if !reflect.DeepEqual(ps, want) {
				t.Fatalf("the seed: %+v", ps)
			}
		}
		if len(ps) > trace.MaxParams {
			t.Fatalf("%d parameters recorded, the most is %d", len(ps), trace.MaxParams)
		}
		for _, p := range ps {
			if p.Value == nil {
				continue
			}
			switch p.Name {
			case "$expand", "$select", "$top", "$skip", "only":
			default:
				t.Fatalf("the value of %q was kept", p.Name)
			}
			if !strings.Contains(raw, string(*p.Value)) {
				t.Fatalf("value %q was not sent", *p.Value)
			}
		}
	})
}

func FuzzLocation(f *testing.F) {
	const proxy = "127.0.0.1:8443"
	f.Add("https://bmc.example/redfish/v1/Systems/1")
	f.Add("/redfish/v1/Systems/1")
	f.Add("//bmc.example/x")
	f.Add("http://bmc.example")
	f.Add("https://bmc.example@evil.example/x?y#z")
	f.Add("HTTPS://[::1]:443/x")
	f.Add("http:/evil.example/x")
	f.Add("https:\\\\evil.example/x")
	f.Add("/\\evil.example/x")
	f.Add("\\/evil.example/x")
	f.Add("ht\ttps://evil.example/x\x01")
	f.Add("https:x/y")
	f.Add("ftp://evil.example/x")
	f.Fuzz(func(t *testing.T, value string) {
		out, ok := rewriteLocation(value, proxy)
		if value == "https://bmc.example/redfish/v1/Systems/1" && out != "https://"+proxy+"/redfish/v1/Systems/1" {
			t.Fatalf("the absolute seed: %q, %v", out, ok)
		}
		if !ok {
			if out != value {
				t.Fatalf("not rewritten, yet changed to %q", out)
			}
			return
		}
		if strings.ContainsFunc(out, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
			t.Fatalf("the rewrite %q holds a control byte", out)
		}
		if !strings.HasPrefix(out, "https://"+proxy) && !strings.HasPrefix(out, "//"+proxy) {
			t.Fatalf("rewritten to %q, not the proxy's authority", out)
		}
		if again, _ := rewriteLocation(out, proxy); again != out {
			t.Fatalf("rewriting %q again gave %q", out, again)
		}
	})
}
