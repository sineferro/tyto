// SPDX-License-Identifier: BSD-3-Clause

package answerer_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/tyto/platform/answerer"
	"github.com/sineferro/tyto/platform/profile"
)

// relayed is the id of the relayed controller the cases name.
const relayed answerer.ID = "satellite"

// fingerprint is the rule the cases read: a 24-hex ETag and a charset for the BMC, a 10-hex ETag and a Pragma for the
// relayed controller, and a generated answer by its path.
var fingerprint = func() profile.Fingerprint {
	yes, no := true, false
	return profile.Fingerprint{Controllers: map[string]profile.Marks{
		"bmc":           {ETag: new(24), Bare: true, Charset: &yes, Pragma: &no},
		string(relayed): {ETag: new(10), Charset: &no, Pragma: &yes}},
		Generated: profile.Generated{PathContains: "/RELAY_"}}
}()

const (
	nativeTag  = `"0123456789abcdef01234567"`
	relayedTag = `"7C41E09B2D"`
	charset    = "application/json; charset=UTF-8"
	bare       = "application/json"
)

// nativeMarks are a native answer's fingerprint: a 24-hex ETag, a charset, no Pragma.
func nativeMarks() []answerer.Header {
	return []answerer.Header{{"ETag", nativeTag}, {"Link", "</redfish/v1/$metadata>; rel=describedby"}, {"Allow", "GET"},
		{"Content-Length", "2"}, {"Content-Type", charset}, {"Cache-Control", "no-store"}, {"OData-Version", "4.0"},
		{"Date", "Thu, 26 Nov 2026 16:33:10 GMT"}}
}

// relayedMarks are an answer of the relayed controller, relayed by the BMC: its 10-hex ETag and Pragma, no charset, with
// the BMC's own cache and security headers after them.
func relayedMarks() []answerer.Header {
	return []answerer.Header{{"Allow", "GET, PATCH"}, {"OData-Version", "4.0"}, {"ETag", relayedTag},
		{"X-Served-By", "relay"}, {"Pragma", "no-cache"}, {"Content-Type", bare},
		{"Date", "Thu, 26 Nov 2026 16:33:10 GMT"}, {"Content-Length", "2"}, {"Cache-Control", "no-store"}}
}

// stubMarks are a BMC-generated stub under a RELAY_ path: no ETag, a charset, no Pragma.
func stubMarks() []answerer.Header {
	return []answerer.Header{{"Link", "</redfish/v1/$metadata>; rel=describedby"}, {"Content-Length", "2"},
		{"Content-Type", charset}, {"Date", "Thu, 26 Nov 2026 16:33:10 GMT"}}
}

func without(h []answerer.Header, name string) []answerer.Header {
	return slices.DeleteFunc(slices.Clone(h), func(x answerer.Header) bool { return strings.EqualFold(x.Name, name) })
}

func set(h []answerer.Header, name, value string) []answerer.Header {
	out := without(h, name)
	return append(out, answerer.Header{Name: name, Value: value})
}

func lowered(h []answerer.Header) []answerer.Header {
	out := slices.Clone(h)
	for i := range out {
		out[i].Name = strings.ToLower(out[i].Name)
	}
	return out
}

// Each case pairs a fingerprint with its answering controller and a mark changed so the marks disagree, which no
// rule may resolve by guessing.
func TestAnswering(t *testing.T) {
	for _, c := range []struct {
		name      string
		marks     []answerer.Header
		want      answerer.ID
		disagrees []answerer.Header
	}{
		{"native, with a Pragma added", nativeMarks(), answerer.BMC, set(nativeMarks(), "Pragma", "no-cache")},
		{"native, with the relay's ETag", nativeMarks(), answerer.BMC, set(nativeMarks(), "ETag", relayedTag)},
		{"relayed, with a charset", relayedMarks(), relayed, set(relayedMarks(), "Content-Type", charset)},
		{"relayed, with the native ETag", relayedMarks(), relayed, set(relayedMarks(), "ETag", nativeTag)},
		{"relayed, without its Pragma", relayedMarks(), relayed, without(relayedMarks(), "Pragma")},
		{"stub, without its charset", stubMarks(), answerer.BMC, set(stubMarks(), "Content-Type", bare)},
		{"stub, with a Pragma", stubMarks(), answerer.BMC, set(stubMarks(), "Pragma", "no-cache")},
		{"native names lower-cased, Content-Type dropped", lowered(nativeMarks()), answerer.BMC,
			without(nativeMarks(), "Content-Type")},
		{"relayed names lower-cased, lower-hex ETag with a charset", lowered(relayedMarks()), relayed,
			set(set(relayedMarks(), "ETag", `"7c41e09b2d"`), "Content-Type", charset)},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := answerer.Answering(fingerprint, c.marks); got != c.want {
				t.Errorf("the fingerprint answered %q, want %q", got, c.want)
			}
			if got := answerer.Answering(fingerprint, c.disagrees); got != answerer.Unknown {
				t.Errorf("marks that disagree answered %q, want Unknown", got)
			}
		})
	}
}

// Every mark is read strictly: an ETag of any other form, a header given twice, or a charset parameter that is not
// one leaves the fingerprint unmatched or the mark unset; media types are matched without case or padding. An absent
// ETag votes for the BMC only beside a charset, the stub's mark; without one it does not vote.
func TestAnsweringForms(t *testing.T) {
	quotedHex := func(n int) string { return `"` + strings.Repeat("A", n) + `"` }
	twice := func(h []answerer.Header, name, value string) []answerer.Header {
		return append(slices.Clone(h), answerer.Header{Name: name, Value: value})
	}
	for _, c := range []struct {
		name  string
		marks []answerer.Header
		want  answerer.ID
	}{
		{"a weak ETag", set(relayedMarks(), "ETag", `W/"7C41E09B2D"`), answerer.Unknown},
		{"an unquoted ETag", set(relayedMarks(), "ETag", "7C41E09B2D"), answerer.Unknown},
		{"11 hex digits", set(relayedMarks(), "ETag", quotedHex(11)), answerer.Unknown},
		{"25 hex digits", set(nativeMarks(), "ETag", quotedHex(25)), answerer.Unknown},
		{"24 hex digits in capitals", set(nativeMarks(), "ETag", quotedHex(24)), answerer.BMC},
		{"a lower-case relayed ETag", set(relayedMarks(), "ETag", `"7c41e09b2d"`), relayed},
		{"the same ETag twice", twice(relayedMarks(), "ETag", relayedTag), answerer.Unknown},
		{"two Content-Types that differ", twice(relayedMarks(), "Content-Type", charset), answerer.Unknown},
		{"a native ETag with no charset", set(nativeMarks(), "Content-Type", bare), answerer.Unknown},
		{"another ETag form with a charset", set(nativeMarks(), "ETag", `"not-hex"`), answerer.Unknown},
		{"an x-charset is no charset", set(relayedMarks(), "Content-Type", "application/json; x-charset=UTF-8"), relayed},
		{"an empty charset is no charset", set(nativeMarks(), "Content-Type", "application/json; charset="), answerer.Unknown},
		{"a charset on a type that is not JSON", set(relayedMarks(), "Content-Type", "application/jsonx; charset=UTF-8"),
			relayed},
		{"a media type in capitals, padded", set(nativeMarks(), "Content-Type", "  Application/JSON ; Charset=UTF-8 "),
			answerer.BMC},
		{"a JSON suffix type", set(nativeMarks(), "Content-Type", "application/ld+json; charset=UTF-8"), answerer.BMC},
		{"XML with a native ETag", []answerer.Header{{Name: "ETag", Value: nativeTag}, {Name: "Content-Type",
			Value: "application/xml"}}, answerer.BMC},
		{"XML with a 10-hex ETag", []answerer.Header{{Name: "ETag", Value: `"0123456789"`}, {Name: "Content-Type",
			Value: "application/xml"}}, answerer.Unknown},
		{"XML with a native ETag and a Pragma", []answerer.Header{{Name: "ETag", Value: nativeTag}, {Name: "Content-Type",
			Value: "application/xml"}, {Name: "Pragma", Value: "no-cache"}}, answerer.Unknown},
		{"no ETag, so no vote, beside the relay's marks", without(relayedMarks(), "ETag"), relayed},
		{"no ETag, a Pragma on a type that is not JSON", []answerer.Header{{Name: "Pragma", Value: "no-cache"},
			{Name: "Content-Type", Value: "application/xml"}}, relayed},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := answerer.Answering(fingerprint, c.marks); got != c.want {
				t.Errorf("answered %q, want %q", got, c.want)
			}
		})
	}
}

// The rule is the family's: a fingerprint that holds no marks, or other marks, does not read these answers.
func TestAnsweringFamily(t *testing.T) {
	if got := answerer.Answering(fingerprint, nativeMarks()); got != answerer.BMC {
		t.Fatalf("the family answered %q, want %q", got, answerer.BMC)
	}
	other := fingerprint
	other.Controllers = map[string]profile.Marks{"bmc": {ETag: new(31)}, string(relayed): {ETag: new(7)}}
	for name, fp := range map[string]profile.Fingerprint{"none": {}, "other digits": other,
		"the baseline's": {}} {
		if got := answerer.Answering(fp, nativeMarks()); got != answerer.Unknown {
			t.Errorf("%s answered %q, want Unknown", name, got)
		}
	}
}

// A mark a controller does not declare is not read of it: a tag of no digits is no tag of a controller that names none,
// and an answer with a charset and no ETag is a bare one only for the controller that takes it, whose vote the Pragma
// then overrules.
func TestAnsweringDeclared(t *testing.T) {
	no, yes := false, true
	headers := func(tag string, extra ...answerer.Header) []answerer.Header {
		h := []answerer.Header{{Name: "Content-Type", Value: charset}}
		if tag != "" {
			h = append(h, answerer.Header{Name: "ETag", Value: tag})
		}
		return append(h, extra...)
	}
	pragma := answerer.Header{Name: "Pragma", Value: "no-cache"}
	relayOnly := profile.Fingerprint{Controllers: map[string]profile.Marks{string(relayed): {ETag: new(10)}}}
	if got := answerer.Answering(relayOnly, headers(`""`)); got != answerer.Unknown {
		t.Errorf("an empty tag answered %q by a family naming no digits for the BMC, want Unknown", got)
	}
	if got := answerer.Answering(relayOnly, headers(relayedTag)); got != relayed {
		t.Errorf("the relay's tag answered %q, want %q", got, relayed)
	}
	bare := profile.Fingerprint{Controllers: map[string]profile.Marks{"bmc": {Bare: true, Pragma: &no},
		string(relayed): {Pragma: &yes}}}
	for name, c := range map[string]struct {
		marks []answerer.Header
		want  answerer.ID
	}{
		"no tag, a charset, no Pragma": {headers(""), answerer.BMC},
		"no tag, a charset, a Pragma":  {headers("", pragma), answerer.Unknown},
		"no tag, no charset, a Pragma": {[]answerer.Header{{Name: "Content-Type", Value: "application/json"}, pragma},
			relayed},
		"a tag no controller names": {headers(nativeTag), answerer.Unknown},
	} {
		if got := answerer.Answering(bare, c.marks); got != c.want {
			t.Errorf("%s: answered %q, want %q", name, got, c.want)
		}
	}
}

// Controllers are the family's, by id, and any number: a third is told by its own marks, which the others do not share.
func TestAnsweringControllers(t *testing.T) {
	yes := true
	fp := profile.Fingerprint{Controllers: map[string]profile.Marks{
		"edge": {ETag: new(12), Charset: &yes}, "core": {ETag: new(10), Pragma: &yes}, "far": {ETag: new(4)}}}
	answer := func(tag, contentType string, extra ...answerer.Header) []answerer.Header {
		return append([]answerer.Header{{Name: "ETag", Value: tag}, {Name: "Content-Type", Value: contentType}}, extra...)
	}
	pragma := answerer.Header{Name: "Pragma", Value: "no-cache"}
	for name, c := range map[string]struct {
		marks []answerer.Header
		want  answerer.ID
	}{
		"the first":                            {answer(`"0123456789ab"`, charset), "edge"},
		"the second":                           {answer(`"0123456789"`, bare, pragma), "core"},
		"the third":                            {answer(`"0123"`, bare), "far"},
		"the first's tag, the second's pragma": {answer(`"0123456789ab"`, charset, pragma), answerer.Unknown},
		"the third's tag with a charset":       {answer(`"0123"`, charset), answerer.Unknown},
		"a tag none holds":                     {answer(`"01"`, bare), answerer.Unknown},
	} {
		if got := answerer.Answering(fp, c.marks); got != c.want {
			t.Errorf("%s: answered %q, want %q", name, got, c.want)
		}
	}
}

// A generated answer is the BMC's own stub for a relay tree: the BMC's marks with no ETag, a pretty body, a RELAY_ path.
func TestGenerated(t *testing.T) {
	const fw, pretty = "/redfish/v1/UpdateService/FirmwareInventory/RELAY_FW_ACC_1", "{\n  \"Id\": \"RELAY_FW_ACC_1\"\n}"
	for _, c := range []struct {
		name, path string
		marks      []answerer.Header
		body       string
		fp         profile.Fingerprint
		want       bool
	}{
		{"the stub", fw, stubMarks(), pretty, fingerprint, true},
		{"a compact body", fw, stubMarks(), `{"Id":"RELAY_FW_ACC_1"}`, fingerprint, false},
		{"off the relay tree", "/redfish/v1/odata", stubMarks(), pretty, fingerprint, false},
		{"with the BMC's ETag", fw, nativeMarks(), pretty, fingerprint, false},
		{"relayed", fw, without(relayedMarks(), "ETag"), pretty, fingerprint, false},
		{"a fingerprint that names no path", fw, stubMarks(), pretty, profile.Fingerprint{
			Controllers: fingerprint.Controllers}, false},
		{"a fingerprint with no marks", fw, stubMarks(), pretty, profile.Fingerprint{
			Generated: fingerprint.Generated}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := answerer.Generated(c.fp, c.path, c.marks, []byte(c.body)); got != c.want {
				t.Errorf("generated %v, want %v", got, c.want)
			}
		})
	}
}

// A relayed controller is known by whatever id the fingerprint gives it, wherever the id sorts among the BMC's.
func TestAnsweringRelayedID(t *testing.T) {
	yes, no := true, false
	for _, id := range []string{"aa1", "zz1", "bmc2"} {
		fp := profile.Fingerprint{Controllers: map[string]profile.Marks{
			"bmc": {ETag: new(24), Bare: true, Charset: &yes, Pragma: &no}, id: {ETag: new(10), Charset: &no, Pragma: &yes}}}
		if got := answerer.Answering(fp, relayedMarks()); got != answerer.ID(id) {
			t.Errorf("a family relaying %s: the relay's marks answered %q", id, got)
		}
		if got := answerer.Answering(fp, nativeMarks()); got != answerer.BMC {
			t.Errorf("a family relaying %s: the BMC's marks answered %q", id, got)
		}
		if got := answerer.Answering(fingerprint, relayedMarks()); got != relayed || got == answerer.ID(id) {
			t.Errorf("the relay's marks answered %q for another family's id, want %q", got, relayed)
		}
	}
}
