// SPDX-License-Identifier: BSD-3-Clause

package profile_test

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/sineferro/tyto/internal/rules"
	"github.com/sineferro/tyto/platform/profile"
	"github.com/sineferro/tyto/testing/machines"
)

const head = "apiVersion: tyto/v1\nkind: Family\nbaseline: dmtf\n"

// keyedFam is a family whose key names all three parts of a level.
const keyedFam = head + "roles: {fw: /redfish/v1/Fw, sys: /redfish/v1/S, ch: /redfish/v1/C}\n" +
	"key: {image: {role: fw, pointer: /V, pattern: '^(?P<line>g[0-9]*)-(?P<channel>c[0-9]*)-(?P<version>[A-Za-z0-9. ]*)$'}, " +
	"model: {role: sys, pointer: /M}, board: {role: ch, pointer: /M}}\n"

// dirOf is a directory of the files named, each a regular file.
func dirOf(files map[string]string) fstest.MapFS {
	fsys := fstest.MapFS{}
	for name, body := range files {
		fsys[name] = &fstest.MapFile{Data: []byte(body), Mode: 0o644}
	}
	return fsys
}

// famOf is the table of tyto's baselines and the one family fam, whose file is body.
func famOf(body string) (profile.Table, error) {
	return profile.Families(dirOf(map[string]string{"fam.yaml": body}))
}

// vocabulary is every refusal a family file's load may end in, after the words naming the file: no refusal says
// anything of what the file holds.
var vocabulary = []string{
	"cannot be read", "is not a regular file", "is over the byte limit", "takes the files over their byte limit",
	"is not YAML", "holds no document", "holds more than one document", "takes the nodes over their limit",
	"has a mapping or sequence too wide", "is nested too deep", "takes the wide mappings over their limit",
	"has an anchor", "has an alias", "has a merge key", "has a tag outside the core schema", "has an unknown field",
	"has a value of the wrong type", "has an unknown version",
	"is of another kind", "has a key twice",
	"has the name of another family", "names no baseline tyto has", "takes the families over the nodes they may decode",
	"is not a valid family: an image not named by the parts its family's key names, or named twice",
	"is not a valid family: a profile that is not a mapping",
	"is not a valid family: a value without its source", "is not a valid family: a value without its value key",
	"is not a valid family: a key member pattern that is no expression, over 1 KiB or with a group",
	"is not a valid family: a status outside 200 to 599",
	"is not a valid family: an unauthorised answer that is not a client error",
	"is not a valid family: a logout that is not a success",
	"is not a valid family: a session cap or timeout that is not over zero",
	"is not a valid family: a session resource without its type and name",
	"is not a valid family: a session collection that is not one JSON object",
	"is not a valid family: a header that is not a name and a value on one line",
	"is not a valid family: a page or body over 64 KiB",
	"is not a valid family: a duration not over zero and at most a day",
	"is not a valid family: a negative connection cap",
	"is not a valid family: a connection cap or socket guard written as zero",
	"is not a valid family: a token alphabet that is not distinct printable characters",
	"is not a valid family: more relayed controllers or member forms than allowed",
	"is not a valid family: a member form not keyed by a collection type",
	"is not a valid family: a report entry's invalid value that is not printable text of at most 64 bytes",
	"is not a valid family: a report entry's stale mark that is no pointer",
	"is not a valid family: a report entry's stale mark at its value",
	"is not a valid family: a relayed controller not named by an id, or more member forms than allowed",
	"is not a valid family: a token of under 96 or over 256 bits",
	"is not a valid family: an ETag of no hex digits or over 64",
	"is not a valid family: a mark that does not tell the controllers apart",
	"is not a valid family: more than 16 controllers with marks",
	"is not a valid family: a controller id that is no token",
	"is not a valid family: a sensor number that is no JSON Pointer",
	"is not a valid family: a name mark that is no token", "is not a valid family: a generated path over 256 bytes",
	"is not a valid family: a name mark on more than one controller",
	"is not a valid family: more than 256 seeds",
	"is not a valid family: more than 16 rule files",
	"is not a valid family: a rule file name that is none a rule file has, is base, or is given twice",
	"is not a valid family: a seed the crawl would not fetch",
	"is not a valid family: more than 32 roles",
	"is not a valid family: a role or its path that is not a name and a resource path",
	"is not a valid family: a key without its model or its board",
	"is not a valid family: a key member of no role the family names, or at no pointer",
	"is not a valid family: an image pattern with no source, or over 1 KiB",
	"is not a valid family: an image pattern that is not a regular expression",
	"is not a valid family: an image pattern with a group that is no part of an image key, or one named twice",
	"is not a valid family: an image pattern that names no version",
	"is not a valid family: a relay image of the BMC or of a controller no mark names",
	"is not a valid family: an invalid form for the reports, or a status word that is not one",
	"is not a valid family: an error head of over 64 headers, or with one the node frames or that names one resource",
	"is not a valid family: a seeded tag that is kept, or of no hex digits or over 64",
	"is not a valid family: IPMI 1.5 sessions, which tyto does not serve",
	"is not a valid family: device SDRs, which tyto does not serve",
	"is not a valid family: a completion code beside a reading, which it stands in place of",
	"is not a valid family: an item given twice", "is not a valid family: an empty list",
	"is not a valid family: a null within a value",
	"is not a valid family: a cipher suite that tyto does not serve",
	"is not a valid family: a cipher suite without its id",
	"is not a valid family: a level no session has",
	"is not a valid family: a session cap outside 1 to 63",
	"is not a valid family: a command without its netFn, its command or its level",
	"is not a valid family: a network function that no request has",
	"is not a valid family: a boot option that tyto does not serve",
	"is not a valid family: a level for a command asked before there is a session",
	"is not a valid family: a role whose name is not printable text of 1 to 64 bytes",
	"is not a valid family: a null where IPMI needs a value",
	"is not a valid family: a command that its netFn and its number do not name whole",
	"is not a valid family: a refusal of code zero, which says that all is well",
	"is not a valid family: a device revision over 15",
	"is not a valid family: a manufacturer of over 20 bits",
	"is not a valid family: auxiliary bytes that are not four",
	"is not a valid family: a read outside 1 to 246 bytes",
	"is not a valid family: a pattern tyto cannot read, or over 1 KiB",
	"is not a valid family: a pattern whose named groups are not major and minor, each once",
	"is not a valid family: a network function that is neither a vendor's nor of a group",
	"is not a valid family: no code of a defining body, which is one byte",
	"is not a valid family: the body of the commands that give credentials for Redfish, which are never served over LAN",
	"is not a valid family: no manufacturer number, which is three bytes",
	"is not a valid family: a group that the network function has no place for",
	"is not a valid family: no bytes in hexadecimal",
	"is not a valid family: over 255 bytes",
	"is not a valid family: a number that is neither decimal digits nor 0x and hexadecimal digits",
	"is not a valid family: no words",
	"is not a valid family: a pattern of versions there is not: there is device",
	"is not a valid family: a place of the boot settings, which are no command's",
	"is not a valid family: a length under that of the row's startsWith",
	"is not a valid family: not one of a value and a source",
	"is not a valid family: a form for a value, which is bytes already",
	"is not a valid family: not one form of text, integer, version and words",
	"is not a valid family: an integer that is not of 1, 2 or 4 bytes",
	"is not a valid family: a text outside 1 to 247 bytes",
	"is not a valid family: an order of bytes for what has none",
	"is not a valid family: an answer of over 247 bytes",
	"is not a valid family: an act and a write",
	"is not a valid family: a guard of no act",
	"is not a valid family: neither on nor off",
	"is not a valid family: a source in the answer to an act or a write",
	"is not a valid family: no place, which is a path and the pointer of a member",
	"is not a valid family: a version, which its two bytes do not give back",
	"is not a valid family: two words of one byte, which a write cannot tell apart",
	"is not a valid family: a length beside a write, which has that of the row's startsWith and the value",
	"is not a valid family: over 255 bytes with the row's startsWith",
	"is not a valid family: a row that no request gets to, as one before it takes them all",
	"is not a valid family: over 128 rows",
	"is not a valid family: a level for a command of oem, whose rows have their own",
}

// Every whole number of a family is held as yamlread.Whole has it, where it is written: a leading zero, a sign, an
// underscore and the other bases YAML has are refused at their place, as 010 would read as 8. The same numbers written
// as decimal load.
func TestFamilyNumbers(t *testing.T) {
	for _, c := range []struct{ name, defaults, at string }{
		{"a session cap", "sessions: {cap: {value: %s, from: manual}}", "/defaults/sessions/cap/value"},
		{"a connection cap", "listener: {conns: {value: %s, from: manual}}", "/defaults/listener/conns/value"},
		{"a token length", "sessions: {token: {value: {alphabet: 0123456789abcdef, length: %s}, from: manual}}",
			"/defaults/sessions/token/value/length"},
		{"a page size", "queries: {perPage: {LogEntryCollection: {value: %s, from: manual}}}", "/defaults/queries/perPage/value"},
		{"a count's most", "queries: {select: {value: {support: served, most: %s}, from: provisional}}",
			"/defaults/queries/select/value/most"},
		{"an expand's levels", "queries: {expand: {\"\": {value: {levels: %s}, from: manual}}}",
			"/defaults/queries/expand/value/levels"},
		{"an ETag's digits", "bodies: {etag: {value: {digits: %s}, from: manual}}", "/defaults/bodies/etag/value/digits"},
		{"a relay's ETag digits", "relays: {rly: {bodies: {etag: {value: {digits: %s}, from: manual}}}}",
			"/defaults/relays/bodies/etag/value/digits"},
	} {
		t.Run(c.name, func(t *testing.T) {
			for _, form := range []string{"010", "-1", "1_0", "0o10", "+8"} {
				_, err := famOf(head + "defaults: {" + fmt.Sprintf(c.defaults, form) + "}\n")
				refusedAs(t, err, "is not a valid family: "+c.at+": "+misread)
			}
			loads(t, head+"defaults: {"+fmt.Sprintf(c.defaults, "24")+"}\n")
		})
	}
	t.Run("an image's profile", func(t *testing.T) {
		_, err := famOf(keyedFam + "images:\n  - {line: X, channel: c, version: '1', profile: " +
			"{sessions: {cap: {value: 010, from: manual}}}}\n")
		refusedAs(t, err, "is not a valid family: /images/0/profile/sessions/cap/value: "+misread)
	})
	t.Run("a fingerprint's ETag", func(t *testing.T) {
		_, err := famOf(head + "fingerprint: {controllers: {bmc: {etag: 010}}}\n")
		refusedAs(t, err, "is not a valid family: /fingerprint/controllers/etag: "+misread)
	})
}

// ipmiPlace is the place a refusal names, of IPMI's keys alone: those of the format and indexes, and no key a file chose.
var ipmiPlace = regexp.MustCompile(`^(is not a valid family: )/(?:defaults|images/[0-9]+/profile)/ipmi` +
	`(?:/(?:authentication|cipherSuites|sessions|statuses|codes|commandLevels|roles|hideUsers|users|lockout|` +
	`suiteLimits|badPasswords|device|version|warmReset|bootFlagsExpire|unservedBootOptions|invalidSensor|fruRead|oem)` +
	`(?:/[a-zA-Z]+|/[0-9]+)*)?: `)

// refusedAs fails unless err is fam.yaml refused in exactly the words said, which must be of the vocabulary.
// numberPlace is the place a refusal of a number names, which may be any of the file's.
var numberPlace = regexp.MustCompile(`^(is not a valid family: )/[A-Za-z0-9/]+: (` + misread + `)$`)

func refusedAs(t *testing.T, err error, said string) {
	t.Helper()
	got, ok := strings.CutPrefix(fmt.Sprint(err), "profile: family fam.yaml ")
	switch {
	case err == nil:
		t.Errorf("loaded; want it refused: %s", said)
	case !ok || got != said:
		t.Errorf("refused as %q; want %q", err, said)
	}
	if !contains(vocabulary, said) {
		t.Errorf("%q is not of the vocabulary", said)
	}
}

func contains(words []string, w string) bool {
	w = numberPlace.ReplaceAllString(ipmiPlace.ReplaceAllString(w, "$1"), "$1$2")
	for _, v := range words {
		if v == w {
			return true
		}
	}
	return false
}

func loads(t testing.TB, body string) profile.Table {
	t.Helper()
	table, err := famOf(body)
	if err != nil {
		t.Fatalf("refused: %v", err)
	}
	return table
}

// baselines is the number of baselines tyto embeds, which a table holds before any family is added.
func baselines(t *testing.T) int {
	t.Helper()
	files, err := fs.Glob(os.DirFS("baselines"), "*.yaml")
	if err != nil {
		t.Fatal(err)
	}
	return len(files)
}

// statless is a directory that cannot stat a file without opening it.
type statless struct{ fs fs.FS }

func (s statless) Open(name string) (fs.File, error) { return s.fs.Open(name) }

func TestFamilies(t *testing.T) {
	t.Run("a family overlays its baseline: what it names replaces the baseline's, what it does not keeps it", func(t *testing.T) {
		table := loads(t, head+"defaults: {errors: {notFound: {value: page, from: manual}}}\n")
		fam, dmtf := table.Defaults["fam"], table.Defaults[profile.DMTF]
		if fam.Errors.NotFound != (profile.Value[profile.Form]{V: profile.Page, From: profile.Manual}) {
			t.Errorf("the family's not-found form is %+v, want its own manual page", fam.Errors.NotFound)
		}
		if fam.Errors.Code != dmtf.Errors.Code || dmtf.Errors.Code.V == "" || !reflect.DeepEqual(fam.Sessions, dmtf.Sessions) {
			t.Errorf("the family's code %+v and sessions differ from the baseline's %+v, which it does not name",
				fam.Errors.Code, dmtf.Errors.Code)
		}
		if dmtf.Errors.NotFound.V != profile.Redfish {
			t.Errorf("the baseline's not-found form is %v after the family loaded, want its own redfish", dmtf.Errors.NotFound.V)
		}
	})
	t.Run("a family names the message of a method not allowed, and the baseline names one it does not", func(t *testing.T) {
		table := loads(t, head+"defaults: {errors: {notAllowedMessageId: {value: ResourceInUse, from: manual}}}\n")
		want := profile.Value[string]{V: "ResourceInUse", From: profile.Manual}
		if got := table.Defaults["fam"].Errors.NotAllowed; got != want {
			t.Errorf("the family's message for a method not allowed is %+v, want its own", got)
		}
		if got := table.Defaults[profile.DMTF].Errors.NotAllowed; got.V == "" || got.V == "ResourceInUse" {
			t.Errorf("the baseline's message for a method not allowed is %+v, want its own", got)
		}
	})
	t.Run("a family states its report entry forms, a relayed controller its own, and the baseline none", func(t *testing.T) {
		table := loads(t, head+"defaults: {bodies: {report: {value: {bools: words, invalid: nan, stale: /Oem/S/Stale}, "+
			"from: manual}}, relays: {rly: {bodies: {report: {value: {bools: digits}, from: manual}}}}}\n")
		fam := table.Defaults["fam"]
		want := profile.Value[profile.EntryForms]{V: profile.EntryForms{Bools: profile.Words, Invalid: "nan",
			Stale: "/Oem/S/Stale"}, From: profile.Manual}
		if fam.Bodies.Report != want {
			t.Errorf("the family's report entry forms are %+v, want %+v", fam.Bodies.Report, want)
		}
		if got := fam.Relays["rly"].Bodies.Report.V; got != (profile.EntryForms{Bools: profile.Digits}) {
			t.Errorf("the relayed controller's report entry forms are %+v, want booleans as digits alone", got)
		}
		if got := table.Defaults[profile.DMTF].Bodies.Report; got != (profile.Value[profile.EntryForms]{}) {
			t.Errorf("the baseline's report entry forms are %+v, want none stated", got)
		}
	})
	t.Run("an image overlays its family's defaults, and a null there removes what they set", func(t *testing.T) {
		table := loads(t, keyedFam+`defaults:
  queries:
    select: {value: {support: served}, from: manual}
    perPage: {LogEntryCollection: {value: 5, from: manual}}
images:
  - {line: g1, channel: c1, version: "1.0", profile: {queries: {select: null}}}
  - {line: g1, channel: c1, version: "2.0"}
`)
		key := profile.Key{Family: "fam", Line: "g1", Channel: "c1", Version: "1.0"}
		one, ok := table.Select(key)
		if !ok || one.Queries.Select.From != "" || one.Queries.PerPage["LogEntryCollection"].V != 5 {
			t.Errorf("level 1.0 (%v) has select %+v and page %v; want select removed, the page kept", ok,
				one.Queries.Select, one.Queries.PerPage)
		}
		key.Version = "2.0"
		if two, ok := table.Select(key); !ok || !reflect.DeepEqual(two, table.Defaults["fam"]) ||
			two.Queries.Select.V.Support != profile.Served {
			t.Errorf("level 2.0 (%v), which overlays nothing, differs from the family's defaults", ok)
		}
	})
	t.Run("a value an image gives replaces the family's whole, and keeps none of its parts", func(t *testing.T) {
		table := loads(t, keyedFam+`defaults: {queries: {select: {value: {support: served, most: 5}, from: provisional}}}
images:
  - {line: g1, channel: c1, version: "1.0", profile: {queries: {select: {value: {support: served}, from: capture}}}}
  - {line: g1, channel: c1, version: "2.0"}
`)
		for level, want := range map[string]profile.Value[profile.Rule]{
			"1.0": {V: profile.Rule{Support: profile.Served}, From: profile.Capture},
			"2.0": {V: profile.Rule{Support: profile.Served, Most: 5}, From: profile.Provisional},
		} {
			got, ok := table.Select(profile.Key{Family: "fam", Line: "g1", Channel: "c1", Version: level})
			if !ok || got.Queries.Select != want {
				t.Errorf("level %s (%v) has select %+v, want %+v", level, ok, got.Queries.Select, want)
			}
		}
	})
	t.Run("a value the defaults give replaces the baseline's whole", func(t *testing.T) {
		table := loads(t, keyedFam+"defaults: {bodies: {etag: {value: {upper: true}, from: manual}}}\n")
		want := profile.Value[profile.ETag]{V: profile.ETag{Upper: true}, From: profile.Manual}
		if got := table.Defaults["fam"].Bodies.ETag; got != want {
			t.Errorf("etag %+v, want %+v", got, want)
		}
		if got := table.Defaults[profile.DMTF].Bodies.ETag.V; got.Digits == 0 {
			t.Errorf("the baseline's etag %+v gives no digits, so the test shows nothing replaced", got)
		}
	})
	t.Run("a value is known by its place: relayed controllers named value and from merge member by member", func(t *testing.T) {
		table := loads(t, keyedFam+`defaults: {relays: {value: {skew: {value: 1s, from: manual}},
  from: {skew: {value: 2s, from: manual}}}}
images: [{line: g1, channel: c1, version: l, profile: {relays: {value: {notReady: {value: x, from: manual}}}}}]
`)
		p, ok := table.Select(profile.Key{Family: "fam", Line: "g1", Channel: "c1", Version: "l"})
		if !ok || p.Relays["value"].Skew.V != time.Second || p.Relays["value"].NotReady.V != "x" ||
			p.Relays["from"].Skew.V != 2*time.Second {
			t.Errorf("relays %+v (%v), want the value relay's skew kept beside its not-ready form, and from's skew", p.Relays, ok)
		}
	})
	t.Run("an empty mapping where a value belongs is refused", func(t *testing.T) {
		_, err := famOf(keyedFam + "defaults: {queries: {select: {value: {support: served}, from: manual}}}\n" +
			"images: [{line: g1, channel: c1, version: l, profile: {queries: {select: {}}}}]\n")
		refusedAs(t, err, "is not a valid family: a value without its source")
	})
	t.Run("a value given without its value key is refused, over the baseline and over the family's defaults", func(t *testing.T) {
		for _, body := range []string{
			"defaults: {errors: {notFound: {from: capture}}}\n",
			"defaults: {errors: {notFound: {v: page, from: manual}}}\n",
			"defaults: {queries: {select: {value: {support: served}, from: manual}}}\n" +
				"images: [{line: g1, channel: c1, version: l, profile: {queries: {select: {from: capture}}}}]\n",
		} {
			_, err := famOf(keyedFam + body)
			refusedAs(t, err, "is not a valid family: a value without its value key")
		}
	})
	t.Run("each family is named by its file, over every directory; a name held twice is a clash", func(t *testing.T) {
		table, err := profile.Families(dirOf(map[string]string{"a.b-c_1.yaml": head}), dirOf(map[string]string{"z.yaml": head}))
		if err != nil || !table.Has("a.b-c_1") || !table.Has("z") || !table.Has(profile.DMTF) ||
			len(table.Defaults) != baselines(t)+2 {
			t.Errorf("Families = %v, %v; want tyto's own, a.b-c_1 and z", table.Defaults, err)
		}
		dirs := map[string][]fs.FS{
			"a baseline's":        {dirOf(map[string]string{"dmtf.yaml": head})},
			"another directory's": {dirOf(map[string]string{"z.yaml": head}), dirOf(map[string]string{"z.yaml": head})},
		}
		for name, dirs := range dirs {
			if _, err := profile.Families(dirs...); !errors.Is(err, profile.ErrClash) {
				t.Errorf("%s name: %v, want a clash", name, err)
			}
		}
	})
	t.Run("a family overlays a baseline, never another family", func(t *testing.T) {
		_, err := profile.Families(dirOf(map[string]string{"a.yaml": head}),
			dirOf(map[string]string{"fam.yaml": "apiVersion: tyto/v1\nkind: Family\nbaseline: a\n"}))
		refusedAs(t, err, "names no baseline tyto has")
	})
	t.Run("a dotfile is not read; anything else but family files is refused, the name unquoted", func(t *testing.T) {
		table, err := profile.Families(dirOf(map[string]string{".gitkeep": "", ".HUNTER2.yaml": "HUNTER2: [", "a.yaml": head}))
		if err != nil || len(table.Defaults) != baselines(t)+1 {
			t.Errorf("Families beside dotfiles = %v, %v; want a alone added", table.Defaults, err)
		}
		for _, name := range []string{"HUNTER2 x.yaml", "HUNTER2.yml", "HUNTER2/fam.yaml"} {
			_, err := profile.Families(dirOf(map[string]string{name: head}))
			if !errors.Is(err, profile.ErrStray) || strings.Contains(err.Error(), "HUNTER2") ||
				err.Error() != "profile: the families directory holds a file that is not a family's" {
				t.Errorf("%q: %v; want the directory refused for a file name, unquoted", name, err)
			}
		}
	})
	t.Run("a family that is not a regular file is refused, and a directory that cannot stat without opening", func(t *testing.T) {
		fsys := dirOf(map[string]string{"fam.yaml": head})
		fsys["fam.yaml"].Mode = fs.ModeNamedPipe | 0o644
		_, err := profile.Families(fsys)
		refusedAs(t, err, "is not a regular file")
		_, err = profile.Families(statless{dirOf(map[string]string{"fam.yaml": head})})
		refusedAs(t, err, "cannot be read")
	})
	t.Run("every value a family file gives names its source, and a roost's may mark one captured", func(t *testing.T) {
		for _, body := range []string{"defaults: {errors: {notFound: {value: page}}}\n",
			"images: [{line: g, channel: c, version: l, profile: {relays: {rly: {skew: {value: 1s}}}}}]\n"} {
			_, err := famOf(keyedFam + body)
			refusedAs(t, err, "is not a valid family: a value without its source")
		}
		// A family of a roost may mark a value captured: it is characterization from real captures.
		loads(t, keyedFam+"defaults: {errors: {notFound: {value: page, from: capture}}}\n"+
			"images: [{line: g, channel: c, version: l, profile: {relays: {rly: {skew: {value: 1s, from: capture}}}}}]\n")
	})
}

// Every refusal of a family file names the file and says why in fixed words, quoting nothing of it.
func TestFamilyRefusals(t *testing.T) {
	for _, c := range []struct{ name, body, said string }{
		{"another version", "apiVersion: tyto/v2\nkind: Family\nbaseline: dmtf\n", "has an unknown version"},
		{"another kind", "apiVersion: tyto/v1\nkind: HUNTER2\nbaseline: dmtf\n", "is of another kind"},
		{"two documents", head + "---\n" + head, "holds more than one document"},
		{"an anchor", head + "defaults: &HUNTER2 {}\n", "has an anchor"},
		{"an alias", head + "defaults: {errors: &HUNTER2 {}, relays: {rly: {errors: *HUNTER2}}}\n", "has an alias"},
		{"a merge key", head + "defaults: {<<: {errors: {}}}\n", "has a merge key"},
		{"a custom tag", head + "defaults: !HUNTER2 {}\n", "has a tag outside the core schema"},
		{"a key twice", head + "defaults: {errors: {}, errors: {}}\n", "has a key twice"},
		{"not YAML", head + "defaults: [HUNTER2\n", "is not YAML"},
		{"an unknown field", head + "HUNTER2: x\n", "has an unknown field"},
		{"a key a family file no longer has: relayName", head + "relayName: R_\n", "has an unknown field"},
		{"a key a family file no longer has: header", head +
			"defaults: {sessions: {forbidden: {value: {status: 403, header: []}, from: manual}}}\n", "has an unknown field"},
		{"a key a family file no longer has: message", head + "defaults: {errors: {message: {value: B., from: manual}}}\n",
			"has an unknown field"},
		{"a key a family file no longer has: refused", head +
			"defaults: {sessions: {refused: {value: {status: 503}, from: manual}}}\n", "has an unknown field"},
		{"a key a family file no longer has: refusalMessageId", head +
			"defaults: {errors: {refusalMessageId: {value: B, from: manual}}}\n", "has an unknown field"},
		{"a key a family file no longer has: refusal", head + "defaults: {errors: {refusal: {value: B, from: manual}}}\n",
			"has an unknown field"},
		{"a key a family file no longer has: page", head + "defaults: {queries: {page: {T: {value: 1, from: manual}}}}\n",
			"has an unknown field"},
		{"a key a family file no longer has: null", head + "defaults: {bodies: {\"null\": {value: true, from: manual}}}\n",
			"has an unknown field"},
		{"a number form no longer spelled so",
			head + "defaults: {bodies: {numbers: {listed: {value: asCaptured, from: manual}}}}\n",
			"has a value of the wrong type"},
		{"an unknown field within a value", head +
			"defaults: {sessions: {forbidden: {value: {status: 403, HUNTER2: 1}, from: manual}}}\n", "has an unknown field"},
		{"an unknown name of a value", head + "defaults: {errors: {notFound: {value: HUNTER2, from: manual}}}\n",
			"has a value of the wrong type"},
		{"a boolean spelling tyto has none of", head + "defaults: {bodies: {report: {value: {bools: HUNTER2}, from: manual}}}\n",
			"has a value of the wrong type"},
		{"an unknown source", head + "defaults: {errors: {notFound: {value: page, from: HUNTER2}}}\n",
			"has a value of the wrong type"},
		{"a value of the wrong type", head + "defaults: {sessions: {cap: {value: HUNTER2, from: manual}}}\n",
			"has a value of the wrong type"},
		{"no baseline", "apiVersion: tyto/v1\nkind: Family\n", "names no baseline tyto has"},
		{"a baseline tyto has none of", "apiVersion: tyto/v1\nkind: Family\nbaseline: HUNTER2\n",
			"names no baseline tyto has"},
		{"defaults that are no mapping", head + "defaults: [HUNTER2]\n",
			"is not a valid family: a profile that is not a mapping"},
		{"an image's profile that is no mapping", keyedFam + "images: [{line: g, channel: c, version: l, profile: HUNTER2}]\n",
			"is not a valid family: a profile that is not a mapping"},
		{"an image twice", keyedFam + "images: [{line: g, channel: c, version: l}, {line: g, channel: c, version: l}]\n",
			"is not a valid family: an image not named by the parts its family's key names, or named twice"},
		{"an image lacking a name", keyedFam + "images: [{line: g, version: l}]\n",
			"is not a valid family: an image not named by the parts its family's key names, or named twice"},
		{"an image named by what is no name", keyedFam + "images: [{line: g, channel: c, version: HUNTER2 x}]\n",
			"is not a valid family: an image not named by the parts its family's key names, or named twice"},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, err := famOf(c.body)
			refusedAs(t, err, c.said)
		})
	}
}

// A relay names its not-ready answer by MessageId unless its family says status.
func TestRelayNotReadyMatch(t *testing.T) {
	matchOf := func(t *testing.T, defaults string) profile.Match {
		t.Helper()
		p, _ := loads(t, head+"defaults: "+defaults+"\n").Select(profile.Key{Family: "fam"})
		return p.Relays["rly"].NotReadyMatch.V
	}
	for _, c := range []struct {
		name, defaults string
		want           profile.Match
	}{
		{"none given", "{relays: {rly: {notReady: {value: x, from: manual}}}}", profile.ByMessageID},
		{"message-id", "{relays: {rly: {notReadyMatch: {value: message-id, from: manual}}}}", profile.ByMessageID},
		{"status", "{relays: {rly: {notReadyMatch: {value: status, from: manual}}}}", profile.ByStatus},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := matchOf(t, c.defaults); got != c.want {
				t.Errorf("the relay matches by %d, want %d", got, c.want)
			}
		})
	}
	t.Run("another word is refused", func(t *testing.T) {
		_, err := famOf(head + "defaults: {relays: {rly: {notReadyMatch: {value: HUNTER2, from: manual}}}}\n")
		refusedAs(t, err, "has a value of the wrong type")
	})
}

// pad is body grown to exactly n bytes with a comment, which says nothing.
func pad(body string, n int) string {
	return body + "#" + strings.Repeat("x", n-len(body)-2) + "\n"
}

// entries is a mapping of n entries indented by indent, each a count from tyto, written one node to a line, where the
// count of nodes made before a file is parsed is exact.
func entries(n int, indent string) string {
	var b strings.Builder
	for i := range n {
		fmt.Fprintf(&b, "%sT%d:\n%[1]s  value: 1\n%[1]s  from: manual\n", indent, i)
	}
	return b.String()
}

// shape is the nodes of a document, counted as the reader counts them, and its deepest node's depth.
func shape(t *testing.T, body string) (nodes, depth int) {
	t.Helper()
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(body), &doc); err != nil {
		t.Fatal(err)
	}
	var walk func(n *yaml.Node, d int)
	walk = func(n *yaml.Node, d int) {
		nodes, depth = nodes+1, max(depth, d)
		for _, c := range n.Content {
			walk(c, d+1)
		}
	}
	walk(&doc, 0)
	return nodes, depth
}

// Each bound is met by a family at it, and refuses one past it.
func TestFamilyBounds(t *testing.T) {
	t.Run("a file of 384 KiB loads; one a byte longer is refused", func(t *testing.T) {
		loads(t, pad(head, 384<<10))
		_, err := famOf(pad(head, 384<<10+1))
		refusedAs(t, err, "is over the byte limit")
	})
	t.Run("256 files load; 257 are refused", func(t *testing.T) {
		files := map[string]string{}
		for i := range 257 {
			files[fmt.Sprintf("f%03d.yaml", i)] = head
		}
		if table, err := profile.Families(dirOf(files)); err == nil {
			t.Errorf("257 families loaded: %d", len(table.Defaults))
		} else if err.Error() != "profile: the families directory holds more files than allowed" {
			t.Errorf("257 families: %v, want the directory refused for its files", err)
		}
		delete(files, "f256.yaml")
		if table, err := profile.Families(dirOf(files)); err != nil || !table.Has("f255") {
			t.Errorf("256 families: %v", err)
		}
	})
	t.Run("files of 16 MiB in all load; a byte more is refused", func(t *testing.T) {
		files := map[string]string{}
		for i := range 42 {
			files[fmt.Sprintf("f%02d.yaml", i)] = pad(head, 384<<10)
		}
		files["fam.yaml"] = pad(head, 16<<20-42*384<<10)
		if _, err := profile.Families(dirOf(files)); err != nil {
			t.Errorf("16 MiB of families: %v", err)
		}
		files["fam.yaml"] = pad(head, 16<<20-42*384<<10+1)
		_, err := profile.Families(dirOf(files))
		refusedAs(t, err, "takes the files over their byte limit")
	})
	t.Run("a mapping of 4096 entries loads; one of 4097 is refused", func(t *testing.T) {
		const at = head + "defaults:\n  queries:\n    perPage:\n"
		table := loads(t, at+entries(4096, "      "))
		if len(table.Defaults["fam"].Queries.PerPage) != 4096 {
			t.Errorf("the page sizes hold %d entries, want 4096", len(table.Defaults["fam"].Queries.PerPage))
		}
		_, err := famOf(at + entries(4097, "      "))
		refusedAs(t, err, "has a mapping or sequence too wide")
	})
	t.Run("two mappings of 4096 entries load; a third past 256 is refused for the work of its keys", func(t *testing.T) {
		defer profile.SetFile(1 << 20)() // room for the entries one node to a line
		page := head + "defaults:\n  queries:\n    perPage:\n" + entries(4096, "      ")
		relay := "  relays:\n    rly:\n      queries:\n        perPage:\n" +
			entries(4096, "          ")
		loads(t, page+relay)
		expand := "    expand:\n" + strings.ReplaceAll(entries(257, "      "), "value: 1", "value: {levels: 1}")
		_, err := famOf(page + expand + relay)
		refusedAs(t, err, "takes the wide mappings over their limit")
	})
	t.Run("a file of 65536 nodes loads; one of 65537 is refused", func(t *testing.T) {
		// Pages of six nodes an entry, headers of three and up to two cleared pages of two make any count; a full page
		// map and header list beside them reach the count. It is written one node to a line, where the count of nodes
		// made before a file is parsed is exact, and so past the file's bytes, which are raised for it.
		defer profile.SetFile(4 << 20)()
		list := func(n int, item func(int) string) string {
			var b strings.Builder
			for i := range n {
				b.WriteString(item(i))
			}
			return b.String()
		}
		page := func(in string) func(int) string {
			return func(i int) string { return fmt.Sprintf("%sT%d:\n%[1]s  value: 1\n%[1]s  from: manual\n", in, i) }
		}
		header := func(in string) func(int) string {
			return func(int) string { return in + "- - X\n" + in + "  - y\n" }
		}
		sessions := func(status, headers int) string {
			return fmt.Sprintf("      value:\n        status: %d\n        headers:\n", status) +
				list(headers, header("          ")) + "      from: manual\n"
		}
		sized := func(pages, headers, cleared int) string {
			clear := list(cleared, func(i int) string { return fmt.Sprintf("      C%d: null\n", i) })
			return head + "defaults:\n  relays:\n    rly:\n      queries:\n        perPage:\n" +
				list(4096, page("          ")) + "  queries:\n    perPage:\n" + clear + list(pages, page("      ")) +
				"  sessions:\n    full:\n" + sessions(503, 4096) + "    forbidden:\n" + sessions(403, headers)
		}
		base, _ := shape(t, sized(0, 0, 0))
		of := func(n int) string {
			for headers := 1; headers <= 4096; headers++ {
				for cleared := 0; cleared < 3; cleared++ {
					if left := n - base - 3*headers - 2*cleared; left >= 6 && left%6 == 0 && left/6 <= 4000 {
						body := sized(left/6, headers, cleared)
						if got, _ := shape(t, body); got != n {
							t.Fatalf("the file holds %d nodes, want %d", got, n)
						}
						return body
					}
				}
			}
			t.Fatalf("no file of %d nodes", n)
			return ""
		}
		loads(t, of(64<<10))
		_, err := famOf(of(64<<10 + 1))
		refusedAs(t, err, "takes the nodes over their limit")
	})
	t.Run("a file nested 64 deep is read past its depth; one 65 deep is refused for it", func(t *testing.T) {
		nested := func(k int) string { return head + "x: " + strings.Repeat("[", k) + strings.Repeat("]", k) + "\n" }
		if _, d := shape(t, nested(63)); d != 64 {
			t.Fatalf("the file is %d deep, want 64", d)
		}
		_, err := famOf(nested(63))
		refusedAs(t, err, "has an unknown field")
		_, err = famOf(nested(64))
		refusedAs(t, err, "is nested too deep")
	})
	t.Run("the families given decode as many nodes as allowed in all; one level more is refused", func(t *testing.T) {
		data, err := os.ReadFile("baselines/dmtf.yaml")
		if err != nil {
			t.Fatal(err)
		}
		var doc struct{ Defaults yaml.Node }
		if err := yaml.Unmarshal(data, &doc); err != nil {
			t.Fatal(err)
		}
		out, err := yaml.Marshal(&doc.Defaults)
		if err != nil {
			t.Fatal(err)
		}
		// A family overlaying nothing decodes the baseline's defaults, and each of its images decodes them again; the
		// document node is not decoded.
		each, _ := shape(t, string(out))
		defer profile.SetDecoded(3 * (each - 1))()
		level := func(n int) string { return fmt.Sprintf("  - {line: g, channel: c, version: \"%d\"}\n", n) }
		other := dirOf(map[string]string{"a.yaml": head})
		one := dirOf(map[string]string{"fam.yaml": keyedFam + "images:\n" + level(1)})
		if _, err := profile.Families(other, one); err != nil {
			t.Errorf("two families decoding the allowed nodes between them: %v", err)
		}
		_, err = profile.Families(other, dirOf(map[string]string{"fam.yaml": keyedFam + "images:\n" + level(1) + level(2)}))
		refusedAs(t, err, "takes the families over the nodes they may decode")
	})
}

// A family that says nothing of deleting one's own account refuses it, and one that says so allows it, at a level as at
// the defaults.
func TestDeleteOwnAccount(t *testing.T) {
	const lvl = "images: [{line: g, channel: c, version: l, profile: {sessions: {deleteOwnAccount: " +
		"{value: true, from: manual}}}}]\n"
	key := profile.Key{Family: "fam", Line: "g", Channel: "c", Version: "l"}
	none := loads(t, keyedFam)
	if p, _ := none.Select(key); p.Sessions.DeleteOwnAccount.V {
		t.Error("a family that is silent allows an account to delete itself")
	}
	set := loads(t, keyedFam+"defaults: {sessions: {deleteOwnAccount: {value: true, from: manual}}}\n")
	if p, _ := set.Select(key); !p.Sessions.DeleteOwnAccount.V || p.Sessions.DeleteOwnAccount.From != profile.Manual {
		t.Errorf("the defaults' deleteOwnAccount reads %+v, want true from manual", p.Sessions.DeleteOwnAccount)
	}
	if p, ok := loads(t, keyedFam+lvl).Select(key); !ok || !p.Sessions.DeleteOwnAccount.V {
		t.Errorf("a level's deleteOwnAccount reads %+v (%v), want true", p.Sessions.DeleteOwnAccount, ok)
	}
}

// valid is the vocabulary's words for a value refused.
func valid(says string) string { return "is not a valid family: " + says }

// Each value the node serves is held within what HTTP, its clients and the controller take: at each bound the family
// loads, and one past it, it is refused.
func TestFamilyValues(t *testing.T) {
	body := strings.Repeat("x", 64<<10)
	const status, line = "a status outside 200 to 599", "a header that is not a name and a value on one line"
	// keyed is a mapping of n entries, each key made of prefix and its index, holding v.
	keyed := func(n int, prefix, v string) string {
		var b strings.Builder
		for i := range n {
			fmt.Fprintf(&b, "%s%d: %s, ", prefix, i, v)
		}
		return "{" + b.String() + "}"
	}
	member := "{value: page, from: manual}"
	const invalidEntry, staleMark = "a report entry's invalid value that is not printable text of at most 64 bytes",
		"a report entry's stale mark that is no pointer"
	const atEntry = "a report entry's stale mark at its value"
	const relays, relayID = "more relayed controllers or member forms than allowed",
		"a relayed controller not named by an id, or more member forms than allowed"
	for _, c := range []struct {
		name, defaults string
		said           string // empty when the family loads
	}{
		{"16 relayed controllers", "relays: " + keyed(16, "c", "{}"), ""},
		{"17 relayed controllers", "relays: " + keyed(17, "c", "{}"), relays},
		{"256 member forms", "errors: {members: " + keyed(256, "T", member) + "}", ""},
		{"257 member forms", "errors: {members: " + keyed(257, "T", member) + "}", relays},
		{"256 member forms of a relayed controller", "relays: {c: {errors: {members: " + keyed(256, "T", member) + "}}}", ""},
		{"257 member forms of a relayed controller", "relays: {c: {errors: {members: " + keyed(257, "T", member) + "}}}",
			relayID},
		{"a relayed controller not named by an id", "relays: {'-c': {}}", relayID},
		{"a member form keyed by a type", "errors: {members: {ChassisCollection: " + member + "}}", ""},
		{"a member form keyed by no type", "errors: {members: {'Chassis Collection': " + member + "}}",
			"a member form not keyed by a collection type"},
		{"a relayed member form keyed by no type", "relays: {c: {errors: {members: {'/x': " + member + "}}}}",
			"a member form not keyed by a collection type"},
		{"a refusal of status 200", "writes: {done: {value: {status: 200}, from: manual}}", ""},
		{"a refusal of status 199", "writes: {done: {value: {status: 199}, from: manual}}", status},
		{"a refusal of status 599", "queries: {all: {value: {status: 599}, from: manual}}", ""},
		{"a refusal of status 600", "queries: {all: {value: {status: 600}, from: manual}}", status},
		{"an answer of status 200", "sessions: {forbidden: {value: {status: 200}, from: manual}}", ""},
		{"an answer of status 199", "sessions: {forbidden: {value: {status: 199}, from: manual}}", status},
		{"an answer of status 599", "sessions: {full: {value: {status: 599}, from: manual}}", ""},
		{"an answer of status 600", "sessions: {full: {value: {status: 600}, from: manual}}", status},
		{"a switch of deleting one's own account", "sessions: {deleteOwnAccount: {value: true, from: manual}}", ""},
		{"no session not-found answer", "sessions: {notFound: null}", ""},
		{"a session not-found answer of a body and no status", "sessions: {notFound: {value: {body: x}, from: manual}}", status},
		{"no login refusal", "sessions: {loginRefused: null}", status},
		{"no full-table refusal", "sessions: {full: null}", status},
		{"no malformed-body answer", "sessions: {malformed: null}", status},
		{"no forbidden answer", "sessions: {forbidden: null}", status},
		{"an unauthorised answer of 400", "sessions: {unauthorized: {value: {status: 400}, from: manual}}", ""},
		{"an unauthorised answer of 399", "sessions: {unauthorized: {value: {status: 399}, from: manual}}",
			"an unauthorised answer that is not a client error"},
		{"an unauthorised answer of 499", "sessions: {unauthorized: {value: {status: 499}, from: manual}}", ""},
		{"an unauthorised answer of 500", "sessions: {unauthorized: {value: {status: 500}, from: manual}}",
			"an unauthorised answer that is not a client error"},
		{"no unauthorised answer", "sessions: {unauthorized: null}", "an unauthorised answer that is not a client error"},
		{"a logout of 299", "sessions: {logout: {value: {status: 299}, from: manual}}", ""},
		{"a logout of 300", "sessions: {logout: {value: {status: 300}, from: manual}}", "a logout that is not a success"},
		{"no logout", "sessions: {logout: null}", "a logout that is not a success"},
		{"a session cap of 1", "sessions: {cap: {value: 1, from: manual}}", ""},
		{"a session cap of 0", "sessions: {cap: {value: 0, from: manual}}", "a session cap or timeout that is not over zero"},
		{"no session cap", "sessions: {cap: null}", "a session cap or timeout that is not over zero"},
		{"no session timeout", "sessions: {timeout: null}", "a session cap or timeout that is not over zero"},
		{"no session resource", "sessions: {session: null}", "a session resource without its type and name"},
		{"a session resource without its name", "sessions: {session: {value: {name: null}, from: manual}}",
			"a session resource without its type and name"},
		{"a session collection of an object", `sessions: {collection: {value: '{"a":1}', from: manual}}`, ""},
		{"a session collection of an array", `sessions: {collection: {value: '[1]', from: manual}}`,
			"a session collection that is not one JSON object"},
		{"no session collection", "sessions: {collection: null}", "a session collection that is not one JSON object"},
		{"a header of a token name", "sessions: {logout: {value: {status: 200, headers: [[X-a_1, b c]]}, from: manual}}",
			""},
		{"a header name of a space", "sessions: {logout: {value: {status: 200, headers: [[X a, b]]}, from: manual}}",
			line},
		{"a header value of a CR", `sessions: {logout: {value: {status: 200, headers: [[X, "a\rb"]]}, from: manual}}`,
			line},
		{"a header value of a LF", `sessions: {logout: {value: {status: 200, headers: [[X, "a\nb"]]}, from: manual}}`,
			line},
		{"a header value of a NUL", `sessions: {logout: {value: {status: 200, headers: [[X, "a\0b"]]}, from: manual}}`,
			line},
		{"a header of one member", `sessions: {logout: {value: {status: 200, headers: [[X]]}, from: manual}}`, line},
		{"a header of three members",
			`sessions: {logout: {value: {status: 200, headers: [[X, a, "X: a"]]}, from: manual}}`, line},
		{"a redirect of a line break", `queries: {all: {value: {status: 301, location: "https://\nX: a"}, from: manual}}`, line},
		{"a body of 64 KiB", "sessions: {logout: {value: {status: 200, body: " + body + "}, from: manual}}", ""},
		{"a body over 64 KiB", "sessions: {logout: {value: {status: 200, body: x" + body + "}, from: manual}}",
			"a page or body over 64 KiB"},
		{"a page over 64 KiB", "relays: {rly: {errors: {page: {value: x" + body + ", from: manual}}}}",
			"a page or body over 64 KiB"},
		{"a duration of a day", "relays: {rly: {skew: {value: 24h, from: manual}}}", ""},
		{"a duration past a day", "relays: {rly: {skew: {value: 24h0m0.000000001s, from: manual}}}",
			"a duration not over zero and at most a day"},
		{"a duration of a nanosecond", "sessions: {timeout: {value: 1ns, from: manual}}", ""},
		{"a duration of zero", "relays: {rly: {skew: {value: 0s, from: manual}}}", "a duration not over zero and at most a day"},
		{"a connection cap of 1", "listener: {conns: {value: 1, from: manual}}", ""},
		{"a connection cap of 0", "listener: {conns: {value: 0, from: manual}}",
			"a connection cap or socket guard written as zero"},
		{"a socket guard of 0", "listener: {guard: {value: 0s, from: manual}}",
			"a connection cap or socket guard written as zero"},
		{"a socket guard of a nanosecond", "listener: {guard: {value: 1ns, from: manual}}", ""},
		{"a negative duration", "queries: {allAfter: {value: -1s, from: manual}}", "a duration not over zero and at most a day"},
		{"a token of 96 bits", "sessions: {token: {value: {alphabet: 0123456789abcdef, length: 24}, from: manual}}", ""},
		{"a token of 92 bits", "sessions: {token: {value: {alphabet: 0123456789abcdef, length: 23}, from: manual}}",
			"a token of under 96 or over 256 bits"},
		{"a token of 256 bits", "sessions: {token: {value: {alphabet: 0123456789abcdef, length: 64}, from: manual}}", ""},
		{"a token of 260 bits", "sessions: {token: {value: {alphabet: 0123456789abcdef, length: 65}, from: manual}}",
			"a token of under 96 or over 256 bits"},
		{"no token", "sessions: {token: null}", "a token of under 96 or over 256 bits"},
		{"a token of one character", "sessions: {token: {value: {alphabet: a, length: 256}, from: manual}}",
			"a token of under 96 or over 256 bits"},
		{"a token alphabet of a character twice",
			"sessions: {token: {value: {alphabet: 0123456789abcdee, length: 32}, from: manual}}",
			"a token alphabet that is not distinct printable characters"},
		{"a token alphabet of a space", "sessions: {token: {value: {alphabet: '0123456789abcde ', length: 32}, from: manual}}",
			"a token alphabet that is not distinct printable characters"},
		{"a token alphabet outside ASCII",
			"sessions: {token: {value: {alphabet: 0123456789abcde\u00e9, length: 32}, from: manual}}",
			"a token alphabet that is not distinct printable characters"},
		{"report entry forms", "bodies: {report: {value: {bools: digits, invalid: nan, stale: /Oem/S/Stale}, from: manual}}",
			""},
		{"an invalid entry value of 64 bytes", "bodies: {report: {value: {invalid: " + strings.Repeat("n", 64) +
			"}, from: manual}}", ""},
		{"an invalid entry value over 64 bytes", "bodies: {report: {value: {invalid: " + strings.Repeat("n", 65) +
			"}, from: manual}}", invalidEntry},
		{"an invalid entry value of a control character", `bodies: {report: {value: {invalid: "n\ta"}, from: manual}}`,
			invalidEntry},
		{"an invalid entry value outside ASCII", "bodies: {report: {value: {invalid: n\u00e9}, from: manual}}", invalidEntry},
		{"a relayed invalid entry value over 64 bytes", "relays: {rly: {bodies: {report: {value: {invalid: " +
			strings.Repeat("n", 65) + "}, from: manual}}}}", invalidEntry},
		{"a stale mark that is no pointer", "bodies: {report: {value: {stale: Oem/S}, from: manual}}", staleMark},
		{"a relayed stale mark that is no pointer", "relays: {rly: {bodies: {report: {value: {stale: /a~2}, from: manual}}}}",
			staleMark},
		{"a stale mark at the empty key", "bodies: {report: {value: {stale: /}, from: manual}}", ""},
		{"a stale mark at the entry's value", "bodies: {report: {value: {stale: /MetricValue}, from: manual}}", atEntry},
		{"a relayed stale mark at the entry's value",
			"relays: {rly: {bodies: {report: {value: {stale: /MetricValue}, from: manual}}}}", atEntry},
		{"a stale mark beside the entry's value", "bodies: {report: {value: {stale: /MetricValueStale}, from: manual}}", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := head + "defaults: {" + c.defaults + "}\n"
			if c.said == "" {
				loads(t, b)
				return
			}
			_, err := famOf(b)
			refusedAs(t, err, valid(c.said))
		})
	}
	t.Run("a level's values are held as its family's defaults are", func(t *testing.T) {
		_, err := famOf(keyedFam + "images: [{line: g, channel: c, version: l, profile: {relays: {rly: {skew: {value: 25h, " +
			"from: manual}}}}}]\n")
		refusedAs(t, err, valid("a duration not over zero and at most a day"))
	})
}

// served reports whether the session rules of p are ones the node takes.
func served(p profile.Profile) bool {
	s := p.Sessions
	bits := float64(s.Token.V.Length) * math.Log2(float64(len(s.Token.V.Alphabet)))
	ok := s.Unauthorized.V.Status/100 == 4 && s.Logout.V.Status/100 == 2 && s.Cap.V > 0 && s.Timeout.V > 0 &&
		s.Timeout.V <= 24*time.Hour && s.Session.V.Type != "" && s.Session.V.Name != "" && bits >= 96 && bits <= 256
	for _, a := range []profile.Answer{s.LoginRefused.V, s.Full.V, s.Malformed.V, s.Forbidden.V} {
		ok = ok && a.Status >= 200 && a.Status <= 599
	}
	return ok
}

// mark is the shape of a stale mark a family may state: a JSON Pointer in printable ASCII, a tilde only escaping.
var mark = regexp.MustCompile(`^/([ -}]|~[01])*$`)

// FuzzFamily holds the loader to its word: whatever a family file holds, it loads as the family named by its file,
// with session rules the node takes, or is refused in the vocabulary's words.
func FuzzFamily(f *testing.F) {
	for _, seed := range []string{
		head, head + "defaults: {errors: {notFound: {value: page, from: manual}}}\n",
		keyedFam + "images: [{line: g, channel: c, version: l, profile: {queries: {select: null}}}]\n",
		head + "defaults: &a {}\n", head + "defaults: {errors: &e {}, relays: {rly: {errors: *e}}}\n",
		head + "defaults: {<<: {}}\n",
		head + "defaults: !x {}\n", head + "---\n" + head, "apiVersion: tyto/v1\nkind: Family\nbaseline: x\n",
		head + "defaults: {sessions: {unauthorized: {value: {status: 500}, from: manual}}}\n",
		head + "defaults: {sessions: {token: {value: {alphabet: ab, length: 2}, from: manual}}}\n",
		head + "defaults: {relays: {rly: {skew: {value: 25h, from: manual}}}}\n",
		head + "defaults: {listener: {conns: {value: -1, from: manual}}}\n",
		head + "defaults: {sessions: {deleteOwnAccount: {value: true, from: manual}}}\n",
		head + "defaults: {sessions: {deleteOwnAccount: {value: ~, from: manual}}}\n",
		head + "defaults: {listener: {conns: {value: 1, from: manual}}}\n",
		head + "defaults: {queries: {all: {value: {status: 600}, from: manual}}}\n",
		head + "defaults: {sessions: {cap: null, logout: null, session: null, forbidden: null}}\n",
		head + "defaults: {errors: {notFound: {value: page, from: capture}}}\n",
		head + `defaults: {sessions: {logout: {value: {status: 200, headers: [[X, "a\nb"]]}, from: manual}}}` + "\n",
		head + rolesAndKey + keyOf("{role: fw, pointer: /V, pattern: '^(?P<line>.*)$'}"),
		head + "fingerprint: {controllers: {bmc: {etag: 24, pragma: true}, rly: {etag: 10, pragma: false, nameContains: R_}}}\n" +
			"roles: {sys: /redfish/v1/S, ch: /redfish/v1/C, rm: /redfish/v1/Managers/R}\nkey: {model: {role: sys, " +
			"pointer: /M}, board: {role: ch, pointer: /M}, relays: {rly: {role: rm, pointer: /V, " +
			"pattern: '^(?P<version>L[0-9]+)$'}}}\n",
		head + "roles: {sys: /redfish/v1/S, ch: /redfish/v1/C}\nkey: {model: {role: sys, pointer: /M}, board: {role: ch, " +
			"pointer: /M}, relays: {bmc: {role: sys, pointer: /V, pattern: '(?P<version>x)'}}}\n",
		head + rolesAndKey + keyOf("{role: fw, pointer: /V, pattern: '(?P<x>a)'}"),
		head + rolesAndKey + "key: {model: {role: sys, pointer: /M, pattern: 'Alpha [A-Z0-9]+'}, " +
			"board: {role: ch, pointer: /M, pattern: '('}}\n",
		head + rolesAndKey + "key: {model: {role: sys, pointer: /M, pattern: '(?P<line>a)'}, " +
			"board: {role: ch, pointer: /M}}\n",
		head + "roles: {a: /redfish/../../etc/passwd}\n",
		head + "roles: {a: /redfish/v1/x}\nkey: {model: {role: a, pointer: /a~2}}\n",
		head + "fingerprint: {controllers: {rly: {nameContains: 'has space'}}}\n",
		head + "fingerprint: {controllers: {bmc: {etag: 6, pragma: true}, rly: {etag: 6, nameContains: x}}}\n" +
			"seeds: ['/a?b', /c]\n",
		head + "roles: {a: /redfish/v1/A}\nkey: {model: {role: a, pointer: /M}}\n",
		head + "fingerprint: {controllers: {a: {etag: 6, pragma: true}, b: {etag: 4, pragma: false}, c: {etag: 5}}}\n",
		head + "fingerprint: {controllers: {bmc: {etag: 6, charset: true}, rly: {etag: 4}}}\n",
		head + "fingerprint: {controllers: {bmc: {etag: 24, charset: false, pragma: true}, " +
			"rly: {bare: true, charset: true, pragma: false}}}\n",
		head + "sanitizerRules: [acme, base, Acme, acme]\n",
		head + "defaults: {bodies: {report: {value: {bools: words, invalid: nan, stale: /Oem/S/Stale}, from: manual}}}\n",
		head + "defaults: {relays: {rly: {bodies: {report: {value: {invalid: \"a\\x7f\", stale: x}, from: manual}}}}}\n",
		head + "defaults: {bodies: {report: {value: {stale: /MetricValue}, from: manual}}}\n",
		head + "defaults: {bodies: {report: {value: {stale: /a~0b~1c}, from: manual}}}\n",
		head + invalidForms,
		head + "defaults: {bodies: {invalid: {report: {value: {reading: null}, from: manual}}}}\n",
		head + "defaults: {relays: {rly: {bodies: {invalid: {legacy: {value: {state: 'a b'}, from: manual}}}}}}\n",
		head + "defaults: {bodies: {invalid: {sensor-reading: {value: {resource: dropped}, from: manual}}}}\n",
		head + "defaults: {bodies: {invalid: {listed: {value: {resource: unlisted}, from: provisional}}}}\n",
		head + "defaults: {bodies: {invalid: {listed: {value: {resource: gone}, from: manual}}}}\n",
	} {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		table, err := profile.Families(fstest.MapFS{"fam.yaml": {Data: data, Mode: 0o644}})
		if err != nil {
			said, ok := strings.CutPrefix(err.Error(), "profile: family fam.yaml ")
			if !ok || !contains(vocabulary, said) {
				t.Fatalf("refused as %q, which is not of the vocabulary", err)
			}
			return
		}
		names := table.Rules["fam"].Sanitizer
		for i, n := range names {
			if len(names) > 16 || !rules.ValidName(n) || n == "base" || slices.Contains(names[:i], n) {
				t.Fatalf("loaded the rule file names %q", names)
			}
		}
		if !table.Has("fam") || !table.Has(profile.DMTF) || !served(table.Defaults["fam"]) {
			t.Fatalf("loaded without the family or its baseline, or with session rules the node refuses")
		}
		for k, p := range table.Images {
			if k.Family == "fam" && !served(p) {
				t.Fatalf("loaded a level with session rules the node refuses")
			}
		}
		loaded := []profile.Profile{table.Defaults["fam"]}
		for k, p := range table.Images {
			if k.Family == "fam" {
				loaded = append(loaded, p)
			}
		}
		var forms []profile.EntryForms
		for _, p := range loaded {
			forms = append(forms, p.Bodies.Report.V)
			for _, r := range p.Relays {
				forms = append(forms, r.Bodies.Report.V)
			}
		}
		for _, f := range forms {
			unmarkable := len(f.Stale) > 256 || !mark.MatchString(f.Stale) || f.Stale == "/MetricValue"
			if len(f.Invalid) > 64 || strings.ContainsFunc(f.Invalid, func(r rune) bool { return r < ' ' || r > '~' }) ||
				f.Stale != "" && unmarkable {
				t.Fatalf("loaded report entry forms a controller cannot write")
			}
		}
		marks := table.Rules["fam"].Fingerprint.Controllers
		var charsets, pragmas int
		for _, m := range marks {
			if m.Charset != nil {
				charsets++
			}
			if m.Pragma != nil {
				pragmas++
			}
		}
		if charsets != 0 && charsets != len(marks) || pragmas != 0 && pragmas != len(marks) {
			t.Fatalf("loaded a charset on %d and a pragma on %d of %d controllers", charsets, pragmas, len(marks))
		}
	})
}

// ownFamilies is the test roost's families, each file with tail added.
func ownFamilies(t *testing.T, tail string) fstest.MapFS {
	t.Helper()
	dir := filepath.Join(machines.Own(t), "families")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	out := fstest.MapFS{}
	for _, e := range entries {
		data, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		out[e.Name()] = &fstest.MapFile{Data: append(data, tail...), Mode: 0o600}
	}
	return out
}

// Families read again are read as their files are now, and each reading is the caller's own.
func TestFamiliesReadAgain(t *testing.T) {
	t.Parallel()
	fsys := ownFamilies(t, "\n# read first by "+t.Name()+"\n") // so that this reading decodes them
	first, err := profile.Families(fsys)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range first.Defaults {
		clear(p.Relays)
	}
	clear(first.Defaults)
	again, err := profile.Families(fsys)
	if want, werr := profile.Families(ownFamilies(t, "\n# read apart\n")); err != nil || werr != nil ||
		!reflect.DeepEqual(again, want) {
		t.Errorf("families read again (%v) differ from a reading of their own (%v), after another reading was changed",
			err, werr)
	}
	name := slices.Sorted(maps.Keys(fsys))[0]
	fsys[name].Data = append([]byte("["), fsys[name].Data[1:]...)
	if _, err := profile.Families(fsys); err == nil {
		t.Errorf("families read again after %s broke, as long as it was, are read as before", name)
	}
	delete(fsys, name)
	if again, err := profile.Families(fsys); err != nil || again.Has(strings.TrimSuffix(name, ".yaml")) {
		t.Errorf("families read again after %s went (%v) still hold it", name, err)
	}
}

// Families read before are decoded within the bounds as they are now.
func TestFamiliesReadAgainWithinBounds(t *testing.T) {
	fsys := ownFamilies(t, "")
	if _, err := profile.Families(fsys); err != nil {
		t.Fatal(err)
	}
	defer profile.SetDecoded(1)()
	if _, err := profile.Families(fsys); !errors.Is(err, profile.ErrDecoded) {
		t.Errorf("families read before, over the decoded bound = %v, want %v", err, profile.ErrDecoded)
	}
}
