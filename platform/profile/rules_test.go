// SPDX-License-Identifier: BSD-3-Clause

package profile_test

import (
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sineferro/tyto/internal/redfish"
	"github.com/sineferro/tyto/platform/profile"
)

// rolesAndKey is a key rule over two parts, a line and a level, of the roles a family's key reads.
const rolesAndKey = "roles: {fw: /redfish/v1/Fw, sys: /redfish/v1/S, ch: /redfish/v1/C}\n"

func keyOf(image string) string {
	return "key: {image: " + image + ", model: {role: sys, pointer: /M}, board: {role: ch, pointer: /M}}\n"
}

func TestRules(t *testing.T) {
	table := loads(t, levelFam)
	t.Run("a key's parts are the groups its image pattern names, and the baseline holds no rules", func(t *testing.T) {
		if got := table.Rules["fam"].Key.Parts(); !reflect.DeepEqual(got, []string{"line", "channel", "version"}) {
			t.Errorf("the key's parts are %v, want line, channel and version", got)
		}
		if got := table.Rules[profile.DMTF]; !reflect.DeepEqual(got, profile.CaptureRules{}) {
			t.Errorf("the baseline holds rules %+v, want none", got)
		}
	})
	t.Run("an image's name is cut by the family's pattern into the parts it names, each a token", func(t *testing.T) {
		img := table.Rules["fam"].Key.Image
		line, channel, level, ok := img.Cut("IMG-ALPHA-STD-L2.bin")
		if !ok || line != "ALPHA" || channel != "STD" || level != "L2" {
			t.Errorf("Cut = %q %q %q (%v), want ALPHA, STD and L2", line, channel, level, ok)
		}
		for _, name := range []string{"", "IMG-ALPHA-STD.bin", "xIMG-ALPHA-STD-L2.bin",
			"IMG-ALPHA-STD-L2.bin\n"} {
			if l, c, v, ok := img.Cut(name); ok || l+c+v != "" {
				t.Errorf("Cut(%q) = %q %q %q (%v), want no match", name, l, c, v, ok)
			}
		}
		loose := load(t, head+rolesAndKey+keyOf("{role: fw, pointer: /V, pattern: '^(?P<version>.*)$'}")).Rules["fam"].Key.Image
		for _, name := range []string{"has space", "-lead", strings.Repeat("a", 65), ""} {
			if _, _, _, ok := loose.Cut(name); ok {
				t.Errorf("a pattern that lets %q through gives a part: parts are held to a token's shape", name)
			}
		}
		if _, _, version, ok := loose.Cut(strings.Repeat("a", 64)); !ok || len(version) != 64 {
			t.Error("a part of 64 characters, the longest a token may be, is refused")
		}
	})
}

// load is the table the one family fam gives, which must load.
func load(t *testing.T, body string) profile.Table {
	t.Helper()
	return loads(t, body)
}

func TestKeyParts(t *testing.T) {
	two := head + rolesAndKey + keyOf("{role: fw, pointer: /V, pattern: '^(?P<line>[a-z]+)-(?P<version>[0-9.]+)$'}")
	t.Run("a family names the parts its key has, and its images give those and no others", func(t *testing.T) {
		table := loads(t, two+"images: [{line: a, version: '1.0'}, {line: a, version: '2.0'}]\n")
		if got := table.Rules["fam"].Key.Parts(); !reflect.DeepEqual(got, []string{"line", "version"}) {
			t.Errorf("parts = %v, want line and version", got)
		}
		for _, k := range []profile.Key{{Family: "fam", Line: "a", Version: "1.0"},
			{Family: "fam", Line: "a", Version: "2.0"}} {
			if _, ok := table.Select(k); !ok {
				t.Errorf("%+v selects no level", k)
			}
		}
		if _, ok := table.Select(profile.Key{Family: "fam", Line: "a", Channel: "c", Version: "1.0"}); ok {
			t.Error("a key with a part the family's key does not name selects a level")
		}
	})
	said := "is not a valid family: an image not named by the parts its family's key names, or named twice"
	for name, levels := range map[string]string{
		"a part the key does not name":  "images: [{line: a, channel: c, version: '1.0'}]\n",
		"a part the key names, missing": "images: [{line: a}]\n",
		"a level twice":                 "images: [{line: a, version: '1.0'}, {line: a, version: '1.0'}]\n",
		"a part that is no token":       "images: [{line: a, version: 'HUNTER2 x'}]\n",
	} {
		t.Run("refused: "+name, func(t *testing.T) {
			_, err := famOf(two + levels)
			refusedAs(t, err, said)
		})
	}
	t.Run("a family with no image in its key has no images", func(t *testing.T) {
		noImage := head + rolesAndKey + "key: {model: {role: sys, pointer: /M}, board: {role: ch, pointer: /M}}\n"
		if got := loads(t, noImage).Rules["fam"].Key.Parts(); got != nil {
			t.Errorf("parts = %v, want none", got)
		}
		_, err := famOf(noImage + "images: [{line: a, channel: c, version: l}]\n")
		refusedAs(t, err, said)
	})
}

func TestRuleRefusals(t *testing.T) {
	image := "{role: fw, pointer: /V, pattern: '^(?P<version>[0-9.]+)$'}"
	valid := func(said string) string { return "is not a valid family: " + said }
	paths := func(n int) string { return "/redfish/" + strings.Repeat("a", n-len("/redfish/")) }
	controllers := func(n int) string {
		var b strings.Builder
		for i := range n {
			fmt.Fprintf(&b, "c%d: {etag: %d},", i, i+1)
		}
		return "{" + b.String() + "}"
	}
	rolePath := func(n int) string { return "/redfish/v1/" + strings.Repeat("a", n-len("/redfish/v1/")) }
	seeds := func(n int) string {
		var b strings.Builder
		for i := range n {
			fmt.Fprintf(&b, "'/redfish/v1/S%d',", i)
		}
		return "seeds: [" + b.String() + "]\n"
	}
	sanitizers := func(n int) string {
		var b strings.Builder
		for i := range n {
			fmt.Fprintf(&b, "r%d,", i)
		}
		return "sanitizerRules: [" + b.String() + "]\n"
	}
	const ruleNames = "a rule file name that is none a rule file has, is base, or is given twice"
	roles := func(n int) string {
		var b strings.Builder
		for i := range n {
			fmt.Fprintf(&b, "r%d: /redfish/v1/R,", i)
		}
		return "roles: {" + b.String() + "}\n"
	}
	for _, c := range []struct {
		name, body, said string
		ok               bool // the same body one step inside the bound loads
	}{
		{"an ETag of a negative number", "fingerprint: {controllers: {bmc: {etag: -1}}}\n",
			valid("/fingerprint/controllers/etag: " + misread), false},
		{"an ETag of zero digits", "fingerprint: {controllers: {bmc: {etag: 0}}}\n",
			valid("an ETag of no hex digits or over 64"), false},
		{"an ETag of 65 digits", "fingerprint: {controllers: {bmc: {etag: 65}}}\n",
			valid("an ETag of no hex digits or over 64"), false},
		{"an ETag of 64 digits", "fingerprint: {controllers: {bmc: {etag: 64}}}\n", "", true},
		{"the same ETag for both", "fingerprint: {controllers: {bmc: {etag: 6}, rly: {etag: 6}}}\n",
			valid("a mark that does not tell the controllers apart"), false},
		{"the same charset for both", "fingerprint: {controllers: {bmc: {charset: true}, rly: {charset: true}}}\n",
			valid("a mark that does not tell the controllers apart"), false},
		{"the same Pragma for both", "fingerprint: {controllers: {bmc: {pragma: false}, rly: {pragma: false}}}\n",
			valid("a mark that does not tell the controllers apart"), false},
		{"a bare answer for both", "fingerprint: {controllers: {bmc: {bare: true}, rly: {bare: true}}}\n",
			valid("a mark that does not tell the controllers apart"), false},
		{"Pragma on two of three controllers",
			"fingerprint: {controllers: {a: {etag: 6, pragma: true}, b: {etag: 4, pragma: false}, c: {etag: 5}}}\n",
			valid("a mark that does not tell the controllers apart"), false},
		{"charset on one of two controllers", "fingerprint: {controllers: {bmc: {etag: 6, charset: true}, rly: {etag: 4}}}\n",
			valid("a mark that does not tell the controllers apart"), false},
		{"both marks on both controllers, each value once",
			"fingerprint: {controllers: {bmc: {etag: 24, charset: false, pragma: true}, " +
				"rly: {etag: 10, charset: true, pragma: false}}}\n", "", true},
		{"a bare controller beside one with both marks",
			"fingerprint: {controllers: {bmc: {etag: 24, charset: false, pragma: true}, " +
				"rly: {bare: true, charset: true, pragma: false}}}\n", "", true},
		{"no mark on any of three controllers", "fingerprint: {controllers: {a: {etag: 6}, b: {etag: 4}, c: {etag: 5}}}\n",
			"", true},
		{"a relay name of 257 bytes", "fingerprint: {controllers: {rly: {nameContains: " + strings.Repeat("a", 257) + "}}}\n",
			valid("a name mark that is no token"), false},
		{"a third controller sharing a tag",
			"fingerprint: {controllers: {a: {etag: 6}, b: {etag: 4}, c: {etag: 6}}}\n",
			valid("a mark that does not tell the controllers apart"), false},
		{"a third controller with a mark of its own",
			"fingerprint: {controllers: {a: {etag: 6}, b: {etag: 4}, c: {etag: 5}}}\n", "", true},
		{"17 controllers", "fingerprint: {controllers: " + controllers(17) + "}\n",
			valid("more than 16 controllers with marks"), false},
		{"16 controllers", "fingerprint: {controllers: " + controllers(16) + "}\n", "", true},
		{"a controller id that is no token", "fingerprint: {controllers: {'-x': {etag: 6}}}\n",
			valid("a controller id that is no token"), false},
		{"a sensor number pointer", "aliases: {sensorNumber: /Oem/X/SensorNumber}\n", "", true},
		{"a sensor number that is no pointer", "aliases: {sensorNumber: Oem/X}\n",
			valid("a sensor number that is no JSON Pointer"), false},
		{"a sensor number with a bad tilde", "aliases: {sensorNumber: /a~2}\n",
			valid("a sensor number that is no JSON Pointer"), false},
		{"a relay name of 64 bytes", "fingerprint: {controllers: {rly: {nameContains: " + strings.Repeat("a", 64) + "}}}\n", "",
			true},
		{"a relay name of 65 bytes", "fingerprint: {controllers: {rly: {nameContains: " + strings.Repeat("a", 65) + "}}}\n",
			valid("a name mark that is no token"), false},
		{"a generated path of 257 bytes", "fingerprint: {generated: {pathContains: " + strings.Repeat("a", 257) + "}}\n",
			valid("a generated path over 256 bytes"), false},
		{"257 seeds", seeds(257), valid("more than 256 seeds"), false},
		{"256 seeds", seeds(256), "", true},
		{"a seed with a query", "seeds: ['/redfish/v1/A?x=1']\n", valid("a seed the crawl would not fetch"), false},
		{"a seed with a fragment", "seeds: ['/redfish/v1/A#x']\n", valid("a seed the crawl would not fetch"), false},
		{"a seed that is not absolute", "seeds: [redfish/v1/A]\n", valid("a seed the crawl would not fetch"), false},
		{"a seed that is an action", "seeds: ['/redfish/v1/A/Actions/B']\n", valid("a seed the crawl would not fetch"), false},
		{"a seed of 513 bytes", "seeds: ['" + paths(513) + "']\n", valid("a seed the crawl would not fetch"), false},
		{"a seed of 512 bytes", "seeds: ['" + paths(512) + "']\n", "", true},
		{"33 roles", roles(33), valid("more than 32 roles"), false},
		{"32 roles", roles(32), "", true},
		{"a role named by no token", "roles: {'-x': /redfish/v1/A}\n",
			valid("a role or its path that is not a name and a resource path"), false},
		{"a role path outside redfish", "roles: {a: /other/A}\n",
			valid("a role or its path that is not a name and a resource path"), false},
		{"a role path with a query", "roles: {a: '/redfish/v1/A?x'}\n",
			valid("a role or its path that is not a name and a resource path"), false},
		{"a role path ending in a slash", "roles: {a: /redfish/v1/A/}\n",
			valid("a role or its path that is not a name and a resource path"), false},
		{"a role path of 513 bytes", "roles: {a: " + rolePath(513) + "}\n",
			valid("a role or its path that is not a name and a resource path"), false},
		{"a role path of 512 bytes", "roles: {a: " + rolePath(512) + "}\n", "", true},
		{"a key with no board", rolesAndKey + "key: {model: {role: sys, pointer: /M}}\n",
			valid("a key without its model or its board"), false},
		{"a key member of no role", rolesAndKey + "key: {model: {role: none, pointer: /M}, board: {role: ch, pointer: /M}}\n",
			valid("a key member of no role the family names, or at no pointer"), false},
		{"a key pointer of 257 bytes", rolesAndKey + "key: {model: {role: sys, pointer: /" + strings.Repeat("a", 256) +
			"}, board: {role: ch, pointer: /M}}\n", valid("a key member of no role the family names, or at no pointer"), false},
		{"a key pointer of 256 bytes", rolesAndKey + "key: {model: {role: sys, pointer: /" + strings.Repeat("a", 255) +
			"}, board: {role: ch, pointer: /M}}\n", "", true},
		{"a key member at no pointer", rolesAndKey + "key: {model: {role: sys, pointer: M}, board: {role: ch, pointer: /M}}\n",
			valid("a key member of no role the family names, or at no pointer"), false},
		{"an image with no pattern", rolesAndKey + keyOf("{role: fw, pointer: /V}"),
			valid("an image pattern that names no version"), false},
		{"a pattern with no image source", rolesAndKey + keyOf("{pattern: '^(?P<version>x)$'}"),
			valid("a key member of no role the family names, or at no pointer"), false},
		{"a pattern of 1025 bytes", rolesAndKey + keyOf("{role: fw, pointer: /V, pattern: '(?P<version>a)"+
			strings.Repeat("a", 1025-len("(?P<version>a)"))+"'}"),
			valid("an image pattern with no source, or over 1 KiB"), false},
		{"a pattern of 1024 bytes", rolesAndKey + keyOf("{role: fw, pointer: /V, pattern: '^(?P<version>a)"+
			strings.Repeat("a", 1024-len("^(?P<version>a)$"))+"$'}"), "", true},
		{"a pattern that is no expression", rolesAndKey + keyOf("{role: fw, pointer: /V, pattern: '(?P<version>a'}"),
			valid("an image pattern that is not a regular expression"), false},
		{"a pattern with a group of another name",
			rolesAndKey + keyOf("{role: fw, pointer: /V, pattern: '(?P<x>a)(?P<version>b)'}"),
			valid("an image pattern with a group that is no part of an image key, or one named twice"), false},
		{"a pattern with no named group", rolesAndKey + keyOf("{role: fw, pointer: /V, pattern: '(a)'}"),
			valid("an image pattern that names no version"), false},
		{"a pattern with a part given twice",
			rolesAndKey + keyOf("{role: fw, pointer: /V, pattern: '(?P<version>a)(?P<version>b)'}"),
			valid("an image pattern with a group that is no part of an image key, or one named twice"), false},
		{"a pattern naming the version alone", rolesAndKey + keyOf(image), "", true},
		{"a pattern naming the line and channel but no version",
			rolesAndKey + keyOf("{role: fw, pointer: /V, pattern: '(?P<line>a)-(?P<channel>b)-c'}"),
			valid("an image pattern that names no version"), false},
		{"16 rule files", sanitizers(16), "", true},
		{"17 rule files", sanitizers(17), valid("more than 16 rule files"), false},
		{"a rule file name of 64 bytes", "sanitizerRules: [" + strings.Repeat("a", 64) + "]\n", "", true},
		{"a rule file name of 65 bytes", "sanitizerRules: [" + strings.Repeat("a", 65) + "]\n", valid(ruleNames), false},
		{"a rule file name in capitals", "sanitizerRules: [Acme]\n", valid(ruleNames), false},
		{"a rule file name with a slash", "sanitizerRules: [a/b]\n", valid(ruleNames), false},
		{"base as a rule file", "sanitizerRules: [base]\n", valid(ruleNames), false},
		{"a rule file twice", "sanitizerRules: [acme, other, acme]\n", valid(ruleNames), false},
		{"a rule file with no name", "sanitizerRules: ['']\n", valid(ruleNames), false},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, err := famOf(head + c.body)
			if c.ok {
				if err != nil {
					t.Errorf("refused: %v", err)
				}
				return
			}
			refusedAs(t, err, c.said)
		})
	}
}

func TestSanitizerRules(t *testing.T) {
	t.Run("a family names the rule files its captures apply, in order; one that names none gives none", func(t *testing.T) {
		table := loads(t, head+"sanitizerRules: [acme, other]\n")
		if got := table.Rules["fam"].Sanitizer; !slices.Equal(got, []string{"acme", "other"}) {
			t.Errorf("rule files = %q, want acme and other in order", got)
		}
		if got := loads(t, head).Rules["fam"].Sanitizer; len(got) != 0 {
			t.Errorf("a family that names none gives %q", got)
		}
	})
}

func TestSeeds(t *testing.T) {
	quoted := func(paths ...string) string {
		var b strings.Builder
		for _, p := range paths {
			b.WriteString(strconv.QuoteToASCII(p) + ",")
		}
		return head + "seeds: [" + b.String() + "]\n"
	}
	t.Run("an absolute path the crawl would fetch is a seed wherever it lies, kept in order", func(t *testing.T) {
		good := []string{"/registries/BiosAttributeRegistry.1.0.0.json", "/a", "/redfishx/y", "/registries/a%20b.json",
			"/registries/a,b$c.json", "/redfish/v1/Oem/One", "/redfish", "/redfish/", "/redfish/v1/Oem/%61ctions",
			"/redfish/v1/SessionService/Sessions/1"}
		if got := loads(t, quoted(good...)).Rules["fam"].Seeds; !slices.Equal(got, good) {
			t.Errorf("seeds = %q, want %q", got, good)
		}
	})
	bad := map[string]string{
		"a query": "/registries/x.json?a=b", "a fragment": "/registries/x.json#x", "a dot segment": "/registries/./x.json",
		"a dot-dot segment": "/registries/../x.json", "an empty segment": "/registries//x.json",
		"an encoded slash": "/registries/a%2Fb.json", "an encoded backslash": "/registries/a%5cb.json",
		"a backslash": "/registries/a\\b.json", "a control byte": "/registries/a\x01b.json", "a tab": "/redfish/v1/a\tb",
		"a space": "/redfish/v1/a b", "a byte beyond ASCII": "/registries/caf\u00e9.json", "a relative path": "registries/x.json",
		"an absolute URL": "https://bmc.example/registries/x.json", "an empty path": "",
		"over the link length":       "/registries/" + strings.Repeat("a", redfish.MaxLink),
		"an Actions segment":         "/registries/Actions/x",
		"an encoded Actions segment": "/registries/%41ctions/x",
		"a dot segment encoded":      "/redfish/v1/%2E/x",
	}
	for name, path := range bad {
		t.Run("refused: "+name, func(t *testing.T) {
			_, err := famOf(quoted("/registries/ok.json", path))
			refusedAs(t, err, "is not a valid family: a seed the crawl would not fetch")
		})
	}
	for name, c := range map[string]struct{ body, said string }{
		"a number":          {"seeds: [7]\n", "is not a valid family: a seed the crawl would not fetch"},
		"a map":             {"seeds: [{path: /redfish/v1/x}]\n", "has a value of the wrong type"},
		"a path for a list": {"seeds: /redfish/v1/x\n", "has a value of the wrong type"},
		"a list in a list":  {"seeds: [[/a]]\n", "has a value of the wrong type"},
		"not YAML":          {"seeds: [/redfish/v1/x\n", "is not YAML"},
	} {
		t.Run("refused: seeds that are "+name, func(t *testing.T) {
			_, err := famOf(head + c.body)
			refusedAs(t, err, c.said)
		})
	}
}

// FuzzCut holds a family's pattern to the token shape: whatever the pattern lets through, a part that is given is a
// token of at most 64 characters, one that is not named is empty, and the cut is the same each time.
func FuzzCut(f *testing.F) {
	for _, image := range []string{"", "a", "has space", "-lead", strings.Repeat("a", 65), "v-a-b-1", "v-a-b-1\n",
		"caf\u00e9", "Alpha SYN100", "Beta SYN200 V3", "Gamma SYN300 Mk11", "Delta SYN400", " lead", "a;b", "a\u0001"} {
		f.Add(image)
	}
	f.Fuzz(func(t *testing.T, image string) {
		table, err := famOf(head + rolesAndKey +
			"key: {image: {role: fw, pointer: /V, pattern: '^v-(?P<line>.*)-(?P<version>.*)$'}, " +
			"model: {role: sys, pointer: /M, pattern: '.*'}, board: {role: ch, pointer: /M, pattern: '[A-Za-z0-9 ]*'}}\n")
		if err != nil {
			t.Fatal(err)
		}
		// A member's pattern lets anything through, and what matches is still a name that shows safely.
		for _, m := range []profile.Source{table.Rules["fam"].Key.Model, table.Rules["fam"].Key.Board} {
			if m.Matches(image) && (len(image) > 64 || image[0] == ' ' || strings.ContainsFunc(image,
				func(r rune) bool { return r < ' ' || r > '~' || strings.ContainsRune(";<>\"'`\\", r) })) {
				t.Fatalf("%q matched a member pattern but would not show safely", image)
			}
		}
		img := table.Rules["fam"].Key.Image
		line, channel, level, ok := img.Cut(image)
		if again, _, level2, ok2 := img.Cut(image); again != line || level2 != level || ok2 != ok {
			t.Fatalf("the same name was cut two ways")
		}
		if !ok {
			if line+channel+level != "" {
				t.Fatalf("parts %q %q %q beside no match", line, channel, level)
			}
			return
		}
		if channel != "" || len(line) > 64 || len(level) > 64 || line == "" || level == "" ||
			strings.ContainsAny(line+level, " \t\r\n\x00") || line[0] == '-' || level[0] == '-' {
			t.Fatalf("parts %q %q %q are not tokens of the named parts alone", line, channel, level)
		}
	})
}

// The names the key's model and board are held to are the family's patterns, matched whole, in a shape that shows safely.
func TestKeyMembers(t *testing.T) {
	const oneLevel = "^v(?P<version>[0-9]+)$"
	keyWith := func(model, board string) string {
		return head + rolesAndKey + "key: {image: {role: fw, pointer: /V, pattern: '" + oneLevel +
			"'}, model: {role: sys, pointer: /M" + model +
			"}, board: {role: ch, pointer: /M" + board + "}}\n"
	}
	t.Run("a pattern admits the names of its family, with spaces, and nothing else", func(t *testing.T) {
		table := loads(t, keyWith(", pattern: '[A-Z][A-Za-z]+ [A-Z0-9]+( V[0-9]| Mk[0-9]+)?'", ", pattern: '[A-Za-z0-9 ]+'"))
		model := table.Rules["fam"].Key.Model
		for _, name := range []string{"Alpha SYN100", "Beta SYN200 V3", "Gamma SYN300 Mk11", "Delta SYN400"} {
			if !model.Matches(name) {
				t.Errorf("%q does not match its family's model pattern", name)
			}
		}
		for _, name := range []string{"", "alpha SYN100", "Alpha SYN100 extra words", "Alpha SYN100\n", "x Alpha SYN100",
			strings.Repeat("A", 65)} {
			if model.Matches(name) {
				t.Errorf("%q matches the model pattern, which matches whole names only, and shows safely", name)
			}
		}
		if !table.Rules["fam"].Key.Board.Matches("Board 7") || table.Rules["fam"].Key.Board.Matches("Board;7") {
			t.Error("the board pattern is not held to the safe shape")
		}
	})
	t.Run("a member with no pattern matches nothing: the importer's own shapes then apply", func(t *testing.T) {
		if loads(t, keyWith("", "")).Rules["fam"].Key.Model.Matches("ABC") {
			t.Error("a model with no pattern matched")
		}
	})
	t.Run("refused: a member's pattern that is no expression, or over 1 KiB, or names a group", func(t *testing.T) {
		long := ", pattern: '" + strings.Repeat("a", 1025) + "'"
		for _, p := range []string{", pattern: '('", ", pattern: '(?P<line>a)'", long} {
			_, err := famOf(keyWith(p, ""))
			if err == nil || !strings.Contains(err.Error(), "is not a valid family: a key member pattern") {
				t.Errorf("%q: %v, want a key member pattern refused", p, err)
			}
		}
	})
}

// Every pattern matches the whole value, however its alternatives are written.
func TestPatternsMatchWhole(t *testing.T) {
	model := loads(t, head+rolesAndKey+"key: {image: {role: fw, pointer: /V, pattern: '^(?P<version>[0-9]+)$'}, "+
		"model: {role: sys, pointer: /M, pattern: 'abc|def'}, board: {role: ch, pointer: /M}}\n").Rules["fam"].Key.Model
	for name, want := range map[string]bool{"abc": true, "def": true, "abcx": false, "xdef": false, "abc|def": false} {
		if got := model.Matches(name); got != want {
			t.Errorf("Matches(%q) = %v, want %v", name, got, want)
		}
	}
	// A pattern that anchors itself is anchored once more, harmlessly.
	img := loads(t, head+rolesAndKey+keyOf("{role: fw, pointer: /V, pattern: '^v(?P<version>[0-9]+)$'}")).Rules["fam"].Key.Image
	if _, _, level, ok := img.Cut("v12"); !ok || level != "12" {
		t.Error("an anchored pattern no longer matches")
	}
}

func TestCutCapsTheName(t *testing.T) {
	img := loads(t, head+rolesAndKey+keyOf("{role: fw, pointer: /V, pattern: '.*(?P<version>b)'}")).Rules["fam"].Key.Image
	if _, _, _, ok := img.Cut(strings.Repeat("a", 254) + "b"); !ok {
		t.Error("a name of 255 bytes was refused")
	}
	if _, _, _, ok := img.Cut(strings.Repeat("a", 255) + "b"); ok {
		t.Error("a name of 256 bytes was cut")
	}
}

func TestRoleAndPointerRules(t *testing.T) {
	said := "is not a valid family: a role or its path that is not a name and a resource path"
	for name, p := range map[string]string{"dot-dot out of redfish": "/redfish/../../etc/passwd",
		"dot-dot inside": "/redfish/v1/../x",
		"a dot segment":  "/redfish/v1/./x", "an empty segment": "/redfish/v1//x", "another version": "/redfish/v2/x",
		"not under v1": "/redfish/x", "non-ASCII": "/redfish/v1/caf\u00e9", "encoded dots": "/redfish/v1/%2E%2E/x",
		"a space": "/redfish/v1/a b", "prefix alone": "/redfish/v10/x"} {
		t.Run("refused: "+name, func(t *testing.T) {
			_, err := famOf(head + "roles: {a: " + strconv.QuoteToASCII(p) + "}\n")
			refusedAs(t, err, said)
		})
	}
	loads(t, head+"roles: {a: /redfish/v1, b: /redfish/v1/Systems/Self}\n")
	pointer := "is not a valid family: a key member of no role the family names, or at no pointer"
	for name, p := range map[string]string{"a bare tilde": "/a~", "tilde two": "/a~2", "a control byte": "/a\u0001",
		"no slash": "a"} {
		t.Run("refused pointer: "+name, func(t *testing.T) {
			_, err := famOf(head + rolesAndKey + "key: {model: {role: sys, pointer: " + strconv.QuoteToASCII(p) +
				"}, board: {role: ch, pointer: /M}}\n")
			refusedAs(t, err, pointer)
		})
	}
	loads(t, head+rolesAndKey+"key: {model: {role: sys, pointer: /a~0b~1c}, board: {role: ch, pointer: /M}}\n")
}

func TestRelayNameIsAToken(t *testing.T) {
	for _, bad := range []string{"has space", "-lead", "a\u0001", strings.Repeat("a", 65)} {
		_, err := famOf(head + "fingerprint: {controllers: {rly: {nameContains: " + strconv.QuoteToASCII(bad) + "}}}\n")
		refusedAs(t, err, "is not a valid family: a name mark that is no token")
	}
	got := loads(t, head+"fingerprint: {controllers: {rly: {nameContains: RELAY_}}}\n").Rules["fam"].RelayName()
	if got != "RELAY_" {
		t.Errorf("relay name %q", got)
	}
}

func TestOrigins(t *testing.T) {
	table := loads(t, head)
	if table.Origins["fam"] != profile.Roost || table.Origins[profile.DMTF] != profile.Embedded ||
		len(table.Origins) != baselines(t)+1 {
		t.Errorf("origins %v, want the given family a roost's and the baseline embedded", table.Origins)
	}
}

// A family of one roost, values marked captured and all, loads as the roost's, with its rules, beside a copy of it.
func TestCopiedFamilyLoads(t *testing.T) {
	table, err := profile.Families(dirOf(map[string]string{"first.yaml": levelFam, "copy.yaml": levelFam}))
	if err != nil {
		t.Fatalf("a family copied under another name was refused: %v", err)
	}
	if !reflect.DeepEqual(table.Rules["copy"].Key.Parts(), table.Rules["first"].Key.Parts()) ||
		table.Origins["copy"] != profile.Roost || table.Defaults["copy"].Errors.Code.From != profile.Provisional {
		t.Error("the copy differs from its original in its rules or its origin")
	}
}
