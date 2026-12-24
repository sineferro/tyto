// SPDX-License-Identifier: BSD-3-Clause

package author

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"

	"github.com/sineferro/roost/format/machinefile"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/roost/sanitize"
	"github.com/sineferro/tyto/author/authortest"
	"github.com/sineferro/tyto/ingest/importer"
)

// What the captures of a family show of a not-found answer or of tags that the family cannot state as they show it is
// judged, and what one image shows is stated of that image alone.
func TestFamilyApart(t *testing.T) {
	dir := authortest.Roost(t, "levels", "cap")
	o, err := open(Request{Roost: dir, Capture: "cap"}, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer o.close()
	const notFound, etag = "/defaults/errors/notFound", "/defaults/bodies/etag"
	const farNotFound, farETag = "/defaults/relays/far/errors/notFound", "/defaults/relays/far/bodies/etag"
	head := func(name string) []headShape { return []headShape{{name: name, value: "1", whole: true, redacted: -1}} }
	// seen is a capture of the image of the version given.
	seen := func(version string) shapes {
		return shapes{image: importer.Image{Line: "ALPHA", Channel: "STD", Version: version}, imaged: true}
	}
	missed := func(version string, a answerShape) shapes {
		s := seen(version)
		a.status = http.StatusNotFound
		s.missed = map[string]*answerShape{"bmc": &a, "far": &a}
		return s
	}
	// tagged is a capture of one answer of the tag, its body repeating the tag in, where one is given.
	tagged := func(version, tag string, in ...string) shapes {
		s, tally := seen(version), newTally()
		r := importer.Resource{Path: "/r", Headers: []importer.Header{{Name: "ETag", Value: tag}}}
		for _, t := range in {
			r.Body = fmt.Appendf(nil, `{"@odata.etag":%q}`, t)
		}
		tally.add(r, tag)
		s.tags = map[string]*tagTally{"bmc": tally, "far": tally}
		return s
	}
	// digested is a capture of the count of answers given, each tagged with the digest of its body, or of its path and body.
	digested := func(version string, count int, withPath bool) shapes {
		s, tally := seen(version), newTally()
		for i := range count {
			r := importer.Resource{Path: fmt.Sprintf("/r%d", i), Body: fmt.Appendf(nil, `{"Name":"%d"}`, i)}
			tally.add(r, `"`+(&machinefile.ETag{Digits: 16, WithPath: withPath}).Digest(r.Path, r.Body)+`"`)
		}
		s.tags = map[string]*tagTally{"bmc": tally}
		return s
	}
	// counted is a capture of answers tagged in 16 digits, so many of them with a body to test the tag by, so many of those
	// a digest of it, and the letters of the tags of one case or the other.
	counted := func(version string, tags, tested, bodies int, letters string) shapes {
		s, tally := seen(version), newTally()
		tally.digits[16], tally.tested[16], tally.bodies[16] = tags, tested, bodies
		tally.lower, tally.upper = letters == "a", letters == "A"
		s.tags = map[string]*tagTally{"bmc": tally, "far": tally}
		return s
	}
	repeating := func(s shapes) shapes {
		s.tags["bmc"].repeats, s.tags["bmc"].asHead = 3, 3
		return s
	}
	// apart is the new entry that states the tags of the image of the version given.
	apart := func(version, form string) string {
		return "/images [{line: ALPHA, channel: STD, version: " + version + ", profile: {bodies: {etag: {value: {" + form +
			"}, from: capture}}}}]"
	}
	// owned is that entry for tags the characteriser has to own.
	owned := func(version, form string) string {
		return strings.Replace(apart(version, form), "from: capture", "from: manual", 1)
	}
	const digits16 = etag + " {value: {digits: 16}, from: capture}"
	t.Run("T-ROOST-141", func(t *testing.T) {
		t.Run("not-found answers that differ in their length alone are of one form", func(t *testing.T) {
			key := func(length string) string {
				return missedShapeOf(importer.Resource{Status: 404, Form: importer.FormHTML, Headers: []importer.Header{
					{Name: "Content-Type", Value: "text/html"}, {Name: "Content-Length", Value: length}}}, nil).key()
			}
			if key("120") != key("98") {
				t.Errorf("keys %q and %q, want one", key("120"), key("98"))
			}
		})
		t.Run("an answer to the unknown path that finds something shows no not-found answer", func(t *testing.T) {
			missed := func(dir string) int {
				o, err := open(Request{Roost: dir, Capture: "cap"}, false, nil)
				if err != nil {
					t.Fatal(err)
				}
				defer o.close()
				return len(shapesOf(o.store).missed)
			}
			dir := authortest.Empty(t)
			authortest.Probed(t, dir, "", "levels", "cap")
			if missed(dir) != 1 {
				t.Fatal("the capture shows no not-found answer, so the test shows nothing")
			}
			was := verifyReport
			t.Cleanup(func() { verifyReport = was })
			verifyReport = func(sanitize.Output) error { return nil }
			answered(t, filepath.Join(dir, "captures/sanitized/cap"), "/redfish/v1/TytoProbeAbsent", `{"Name":"here"}`)
			if n := missed(dir); n != 0 {
				t.Errorf("%d not-found answers of a path that answers 200, want none", n)
			}
		})
		t.Run("tags with no body to test them by are as other captures show, or else the characteriser's to own",
			func(t *testing.T) {
				digits, seeded := Map{{"digits", 16}}, Map{{"digits", 16}, {"seeded", true}}
				for _, c := range []struct {
					digest string
					want   Map
					from   profile.From
					ends   string
				}{
					{ofBody, digits, profile.Capture, "as the tags of the family's other captures are"},
					{noDigest, seeded, profile.Capture, "as the tags of the family's other captures are"},
					{"", seeded, profile.Manual, "which is yours to own"},
				} {
					v, from, judged, _ := counted("L5", 12, 0, 0, "a").tags["bmc"].form(tagForm{digits: 16, digest: c.digest})
					if fmt.Sprint(v) != fmt.Sprint(c.want) || from != c.from || len(judged) != 1 ||
						!strings.HasPrefix(judged[0], "no tag of 16 digits has a body to test it by") ||
						!strings.HasSuffix(judged[0], c.ends) {
						t.Errorf("digest %q: %v from %s, %q; want %v from %s, judged %q", c.digest, v, from, judged, c.want,
							c.from, c.ends)
					}
				}
			})
		t.Run("a relay's not-found answer is held to its own head, not the BMC's", func(t *testing.T) {
			dir := authortest.Empty(t)
			authortest.Probed(t, dir, "", "relay", "cap")
			const probe, missing = "/redfish/v1/TytoProbeAbsent", `{"error":{"code":"Base.1.5.0.GeneralError","message":"x"}}`
			at := filepath.Join(dir, "captures/sanitized/cap")
			answered(t, at, probe, missing)
			rewritten(t, at, probe, func(rec map[string]any) {
				rec["status"], rec["reason"] = http.StatusNotFound, "Not Found"
				rec["respHeaders"] = [][]string{{"ETag", `"0123456789"`}, {"Content-Type", "application/json"},
					{"Pragma", "no-cache"}, {"Content-Length", strconv.Itoa(len(missing))}, {"Date", "x"}}
			})
			was := verifyReport
			t.Cleanup(func() { verifyReport = was })
			verifyReport = func(sanitize.Output) error { return nil }
			o, err := open(Request{Roost: dir, Capture: "cap"}, false, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer o.close()
			if sh := shapesOf(o.store).missed["satellite"]; sh == nil || len(sh.heads) != 0 || len(sh.own) == 0 {
				t.Errorf("not-found answer %+v, want it headed as the relay heads its own", sh)
			}
		})
		for _, c := range []struct {
			name, at string
			family   string // what the family states
			captures []shapes
			want     []string // each fragment with a value, by place and flow YAML
			judged   string   // in the judgements of the first fragment
			needs    []string // of the last fragment
			left     int      // the captures that could not be read
		}{
			{"a relayed controller's forms differ", farNotFound, "", []shapes{missed("L3", answerShape{body: "empty"}),
				missed("L4", answerShape{body: "page"}), missed("L5", answerShape{body: "page"})}, nil,
				"2 forms of the not-found answer, and a family states a relayed controller's by the BMC's image", nil, 0},
			{"a relayed controller's agree", farNotFound, "", []shapes{missed("L3", answerShape{body: "page"}),
				missed("L4", answerShape{body: "page"})}, []string{farNotFound + " {value: page, from: capture}"}, "", nil, 0},
			{"a relayed controller's tags differ", farETag, "", []shapes{tagged("L3", `"abcd"`), tagged("L4", `"abcdef"`),
				tagged("L5", `"abcd"`)}, nil, "2 forms of the tags, and a family states a relayed controller's", nil, 0},
			{"no form a family states, of most images", notFound, "", []shapes{missed("L3", answerShape{unformed: true}),
				missed("L4", answerShape{unformed: true}), missed("L5", answerShape{body: "page"})}, nil,
				"in no form a family states: say what", nil, 0},
			{"no form a family states, of one image", notFound, "", []shapes{missed("L3", answerShape{body: "page"}),
				missed("L4", answerShape{unformed: true}), missed("L5", answerShape{body: "page"})},
				[]string{notFound + " {value: page, from: capture}"}, "an image shows it in no form a family states", nil, 0},
			{"answers of other forms, over the captures of the form", notFound, "",
				[]shapes{missed("L3", answerShape{body: "page", others: 2}), missed("L3", answerShape{body: "page", others: 3})},
				[]string{notFound + " {value: page, from: capture}"}, "5 not-found answers of the controller show another form",
				[]string{"not-found-by-prefix"}, 0},
			{"an own head of one image, which its captures differ in", notFound, "",
				[]shapes{missed("L3", answerShape{body: "page", heads: head("X-A")}),
					missed("L4", answerShape{body: "page", heads: head("X-A")}), missed("L5", answerShape{body: "page",
						own: head("X-B")}), missed("L5", answerShape{body: "page", own: head("X-C")})},
				[]string{notFound + " {value: page, from: capture}",
					"/defaults/errors/heads/page {value: [[X-A, \"1\"]], from: capture}"},
				"an image shows its controller's own head, which its captures differ in", nil, 0},
			{"an own head of another form than the default's, whose head the defaults state", notFound,
				"defaults: {errors: {heads: {page: {value: [[X-Z, \"1\"]], from: manual}}}}",
				[]shapes{missed("L3", answerShape{body: "empty"}), missed("L4", answerShape{body: "empty"}),
					missed("L5", answerShape{body: "page", own: head("X-B")})},
				[]string{notFound + " {value: empty, from: capture}", "/images [{line: ALPHA, channel: STD, version: L5, " +
					"profile: {errors: {notFound: {value: page, from: capture}, heads: {page: {value: [[X-B, \"1\"]], " +
					"from: capture}}}}}]"}, "", nil, 0},
			{"tags of one image a family cannot state whole", etag, "", []shapes{tagged("L3", `"abcd"`), tagged("L4", `"abcd"`),
				tagged("L5", `W/"abcdef"`)}, []string{etag + " {value: {digits: 4, seeded: true}, from: manual}",
				"/images [{line: ALPHA, channel: STD, version: L5, profile: {bodies: {etag: {value: {digits: 6, " +
					"seeded: true}, from: manual}}}}]"}, "no tag of 4 digits has a body", []string{"etag-weak"}, 0},
			{"an image whose captures tag differently", etag, "", []shapes{tagged("L3", `"abcd"`), tagged("L4", `"abcd"`),
				tagged("L4", `"abcdef"`)}, []string{etag + " {value: {digits: 4, seeded: true}, from: manual}"},
				"the captures of 1 images show more than one form each", nil, 0},
			{"an own head of another form than the default's, whose head nothing states", notFound, "",
				[]shapes{missed("L3", answerShape{body: "empty"}), missed("L4", answerShape{body: "empty"}),
					missed("L5", answerShape{body: "page", own: head("X-B")})},
				[]string{notFound + " {value: empty, from: capture}", "/images [{line: ALPHA, channel: STD, version: L5, " +
					"profile: {errors: {notFound: {value: page, from: capture}}}}]"}, "", nil, 0},
			{"a form stated by hand, whose head goes with it", notFound,
				"defaults: {errors: {notFound: {value: empty, from: manual}}}",
				[]shapes{missed("L3", answerShape{body: "page", heads: head("X-A")})}, nil, "not proposed again", nil, 0},
			{"an own head, where the defaults state a guess of the form's", notFound,
				"defaults: {errors: {heads: {page: {value: [[X-Z, \"1\"]], from: provisional}}}}",
				[]shapes{missed("L3", answerShape{body: "page", own: head("X-B")}),
					missed("L4", answerShape{body: "page", own: head("X-B")})},
				[]string{notFound + " {value: page, from: capture}",
					"/defaults/errors/heads/page {value: [[X-B, \"1\"]], from: capture}"}, "", nil, 0},
			{"an own head the captures differ in, where the defaults state a guess", notFound,
				"defaults: {errors: {heads: {page: {value: [[X-Z, \"1\"]], from: provisional}}}}",
				[]shapes{missed("L3", answerShape{body: "page", own: head("X-B")}),
					missed("L4", answerShape{body: "page", own: head("X-C")})},
				[]string{notFound + " {value: page, from: capture}"}, "the controller's own head, which they differ in", nil, 0},
			{"an own head, where the defaults state the form's by hand", notFound,
				"defaults: {errors: {heads: {page: {value: [[X-Z, \"1\"]], from: manual}}}}",
				[]shapes{missed("L3", answerShape{body: "page", own: head("X-B")})},
				[]string{notFound + " {value: page, from: capture}"}, "", nil, 0},
			{"an own head the captures differ in, where the defaults state the form's by hand", notFound,
				"defaults: {errors: {heads: {page: {value: [[X-Z, \"1\"]], from: manual}}}}",
				[]shapes{missed("L3", answerShape{body: "page", own: head("X-B")}),
					missed("L4", answerShape{body: "page", own: head("X-C")})},
				[]string{notFound + " {value: page, from: capture}"}, "", nil, 0},
			{"an own head an image's captures differ in, where its entry states the form's by hand", notFound,
				"defaults: {errors: {heads: {page: {value: [[X-Z, \"1\"]], from: manual}}}}\nimages: [{line: ALPHA, " +
					"channel: STD, version: L1, profile: {errors: {heads: {page: {value: [[X-Y, \"1\"]], from: manual}}}}}]",
				[]shapes{missed("L1", answerShape{body: "page", own: head("X-B")}), missed("L1", answerShape{body: "page",
					own: head("X-C")}), missed("L3", answerShape{body: "empty"}), missed("L4", answerShape{body: "empty"})},
				[]string{notFound + " {value: empty, from: capture}",
					"/images/0/profile/errors/notFound {value: page, from: capture}"}, "", nil, 0},
			{"an own head of an image's own entry, where the defaults state the form's", notFound, "defaults: {errors: " +
				"{heads: {page: {value: [[X-Z, \"1\"]], from: manual}}}}\nimages: [{line: ALPHA, channel: STD, version: L1, " +
				"profile: {errors: {notFound: {value: empty, from: provisional}}}}]",
				[]shapes{missed("L1", answerShape{body: "page", own: head("X-B")})},
				[]string{"/images/0/profile/errors/notFound {value: page, from: capture}",
					"/images/0/profile/errors/heads/page {value: [[X-B, \"1\"]], from: capture}"},
				"replaces the value the family states as provisional", nil, 0},
			{"an image whose entry states the form's head by hand and no form", notFound, "images: [{line: ALPHA, " +
				"channel: STD, version: L1, profile: {errors: {heads: {page: {value: [[X-Z, \"1\"]], from: manual}}}}}]",
				[]shapes{missed("L1", answerShape{body: "page", heads: head("X-A")}), missed("L3", answerShape{body: "empty"}),
					missed("L4", answerShape{body: "empty"})}, []string{notFound + " {value: empty, from: capture}",
					"/images/0/profile/errors/notFound {value: page, from: capture}"},
				"an image's entry states its head from a capture or by hand", nil, 0},
			{"an image of the default's form whose entry states the form's head by hand", notFound, "images: [{line: ALPHA, " +
				"channel: STD, version: L1, profile: {errors: {heads: {page: {value: [[X-Z, \"1\"]], from: manual}}}}}]",
				[]shapes{missed("L1", answerShape{body: "page", heads: head("X-A")}), missed("L3", answerShape{body: "page",
					heads: head("X-B")}), missed("L4", answerShape{body: "page", heads: head("X-B")})},
				[]string{notFound + " {value: page, from: capture}",
					"/defaults/errors/heads/page {value: [[X-B, \"1\"]], from: capture}"},
				"an image's entry states its head from a capture or by hand", nil, 0},
			{"one form, and a capture left out", notFound, "", []shapes{missed("L3", answerShape{body: "page"})},
				[]string{notFound + " {value: page, from: capture}"}, "1 captures of the roost do not verify alone", nil, 1},
			{"a guess of the image's own entry", notFound, "images: [{line: ALPHA, channel: STD, version: L1, profile: " +
				"{errors: {notFound: {value: empty, from: provisional}}}}]",
				[]shapes{missed("L1", answerShape{body: "page", heads: head("X-A")}), missed("L3", answerShape{body: "empty"})},
				[]string{"/images/0/profile/errors/notFound {value: page, from: capture}",
					"/images/0/profile/errors/heads/page {value: [[X-A, \"1\"]], from: capture}"},
				"replaces the value the family states as provisional", nil, 0},
			{"tags of a digest of the body, and of another image of the path and body", etag, "",
				[]shapes{digested("L3", 3, false), digested("L4", 3, false), digested("L5", 9, true)}, []string{digits16},
				"1 images show tags the family's model does not tell from the default's", []string{"etag-with-path"}, 0},
			{"tags of a digest of the body and of the path and body, of one image", etag, "",
				[]shapes{digested("L3", 3, false), digested("L3", 3, true)}, nil, "no image shows one form of the tags", nil, 0},
			{"tags that are each a digest of the path and body", etag, "",
				[]shapes{digested("L3", 3, true), digested("L4", 3, true)}, []string{digits16}, "",
				[]string{"etag-with-path"}, 0},
			{"tags under half of which are a digest, of one image of three", etag, "", []shapes{counted("L3", 12, 12, 10, "a"),
				counted("L4", 12, 12, 10, "a"), counted("L5", 11, 11, 5, "a")}, []string{digits16},
				"10 of 35 tags of 16 digits are no digest of their body", nil, 0},
			{"tags half of which are a digest, over the captures of one image", etag, "", []shapes{
				counted("L3", 18, 18, 10, "a"), counted("L3", 20, 20, 9, "a")}, []string{digits16}, "19 of 38 tags of 16 " +
				"digits are no digest of their body, as the rest are: a body the sanitizer rewrote is one, but they are no fewer",
				nil, 0},
			{"a relayed controller's, by as many", farETag, "", []shapes{counted("L3", 18, 18, 10, "a"),
				counted("L4", 20, 20, 9, "a")}, []string{farETag + " {value: {digits: 16}, from: capture}"}, "19 of 38 tags",
				nil, 0},
			{"tags of one image with no body to test them by", etag, "", []shapes{repeating(counted("L3", 12, 12, 10, "a")),
				repeating(counted("L4", 12, 12, 10, "a")), counted("L5", 11, 0, 0, "a")},
				[]string{etag + " {value: {digits: 16, inBody: header}, from: capture}"}, "4 of 24 tags", nil, 0},
			{"tags of one image that are none a digest", etag, "", []shapes{counted("L3", 12, 12, 12, "a"),
				counted("L4", 12, 12, 12, "a"), counted("L5", 11, 11, 0, "a")},
				[]string{digits16, apart("L5", "digits: 16, seeded: true")}, "", nil, 0},
			{"tags of one capture one of which is a digest, beside one of which none is", etag, "", []shapes{
				counted("L3", 20, 20, 0, "a"), counted("L3", 20, 20, 1, "a")},
				[]string{etag + " {value: {digits: 16, seeded: true}, from: capture}"}, "of 40 tags of 16 digits, 1 are", nil, 0},
			{"tags of captures one of which shows no digest, one of each of the others' by chance", etag, "", []shapes{
				counted("L3", 20, 20, 0, "a"), counted("L3", 20, 20, 1, "a"), counted("L3", 20, 20, 1, "a")},
				[]string{etag + " {value: {digits: 16, seeded: true}, from: capture}"}, "of 60 tags of 16 digits, 2 are", nil, 0},
			{"tags with no body to test them by, of a count of digits of their own", etag, "", []shapes{
				counted("L3", 12, 12, 12, "a"), counted("L4", 12, 12, 12, "a"), tagged("L5", `"abcd"`)},
				[]string{digits16, owned("L5", "digits: 4, seeded: true")}, "", nil, 0},
			{"tags of a letter case of their own with no body, beside two forms that differ in it", etag, "", []shapes{
				counted("L3", 12, 12, 12, "a"), counted("L4", 12, 12, 12, "a"), counted("L5", 12, 12, 0, "a"),
				counted("L6", 12, 0, 0, "A")}, []string{digits16, apart("L5", "digits: 16, seeded: true"),
				owned("L6", "digits: 16, upper: true, seeded: true")}, "", nil, 0},
			{"tags of one image one of which is a digest, beside a digest", etag, "", []shapes{counted("L3", 12, 12, 12, "a"),
				counted("L4", 12, 12, 12, "a"), counted("L5", 20, 20, 1, "a")}, []string{digits16}, "19 of 44 tags", nil, 0},
			{"tags of one image that hold no letter, beside upper case", etag, "", []shapes{counted("L3", 12, 12, 12, "A"),
				counted("L4", 12, 12, 12, "A"), counted("L5", 1, 1, 1, "")},
				[]string{etag + " {value: {digits: 16, upper: true}, from: capture}"}, "", nil, 0},
			{"tags of one image in lower case, beside upper", etag, "", []shapes{counted("L3", 12, 12, 12, "A"),
				counted("L4", 12, 12, 12, "A"), counted("L5", 1, 1, 1, "a")},

				[]string{etag + " {value: {digits: 16, upper: true}, from: capture}", apart("L5", "digits: 16")}, "", nil, 0},
			{"tags that show no body to test them by, beside two forms that differ in it", etag, "", []shapes{
				counted("L3", 12, 12, 12, "a"), counted("L4", 12, 12, 0, "a"), counted("L5", 12, 0, 0, "a")}, nil,
				"1 captures show too little of their tags", nil, 0},
			{"tags that agree with one form alone in what they show", etag, "", []shapes{counted("L3", 12, 12, 12, "a"),
				counted("L4", 12, 12, 0, "A"), counted("L5", 1, 1, 1, "")},
				[]string{digits16, apart("L4", "digits: 16, upper: true, seeded: true")}, "", nil, 0},
			{"tags that show by no body, of a letter case of their own", etag, "", []shapes{counted("L3", 12, 12, 12, "a"),
				counted("L4", 12, 12, 12, "a"), counted("L5", 12, 0, 0, "A")},
				[]string{digits16, apart("L5", "digits: 16, upper: true")}, "", nil, 0},
			{"tags of an image that states its own", etag, "images: [{line: ALPHA, channel: STD, version: L9, profile: " +
				"{bodies: {etag: {value: {digits: 4}, from: manual}}}}]", []shapes{tagged("L9", `"abcd"`),
				counted("L3", 12, 12, 12, "a")}, []string{digits16}, "", nil, 0},
			{"tags their bodies repeat, and captures left out", etag, "", []shapes{tagged("L3", `"abcd"`, `"abcd"`),
				tagged("L3", `"abcd"`, `"abcd"`)}, []string{etag + " {value: {digits: 4, seeded: true, inBody: header}, " +
				"from: capture}"}, "2 captures of the roost do not verify alone", nil, 2},
		} {
			var doc yaml.Node
			if err := yaml.Unmarshal([]byte("kind: Family\n"+c.family), &doc); err != nil {
				t.Fatal(err)
			}
			const family = "families/levels.yaml"
			p := &proposer{o: o, y: platform.Reader(), family: family, docs: map[string]*yaml.Node{family: &doc},
				reads: &reads{}, shapes: c.captures, left: c.left}
			p.propose(Gap{Class: map[bool]string{true: ETagForm, false: AnswerForm}[strings.HasSuffix(c.at, "/etag")],
				Count: 1, File: family, Pointer: c.at})
			var got []string
			for _, f := range p.out {
				if f.Value != nil {
					var n yaml.Node
					if err := yaml.Unmarshal(Emit(f.Value), &n); err != nil {
						t.Fatal(err)
					}
					got = append(got, f.At+" "+flowOf(n.Content[0]))
				}
			}
			if !slices.Equal(got, c.want) {
				t.Errorf("%s: proposed %q, want %q", c.name, got, c.want)
			}
			if len(p.out) == 0 || !strings.Contains(strings.Join(p.out[0].Judgements, "\n"), c.judged) ||
				c.judged == "" && len(p.out[0].Judgements) > 0 || !slices.Equal(p.out[len(p.out)-1].Needs, c.needs) {
				t.Errorf("%s: proposals %+v, want judged %q, needing %v", c.name, p.out, c.judged, c.needs)
			}
		}
	})
}

// flowOf is the YAML of n in flow style, on one line.
func flowOf(n *yaml.Node) string {
	var parts []string
	switch n.Kind {
	case yaml.MappingNode:
		for i := 0; i+1 < len(n.Content); i += 2 {
			parts = append(parts, n.Content[i].Value+": "+flowOf(n.Content[i+1]))
		}
		return "{" + strings.Join(parts, ", ") + "}"
	case yaml.SequenceNode:
		for _, c := range n.Content {
			parts = append(parts, flowOf(c))
		}
		return "[" + strings.Join(parts, ", ") + "]"
	}
	if n.Style&yaml.DoubleQuotedStyle != 0 {
		return strconv.Quote(n.Value)
	}
	return n.Value
}

// answered gives the one request of url in the capture at dir, which found nothing, the JSON body instead.
func answered(t *testing.T, dir, url, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "bodies/later.json"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	rewritten(t, dir, url, func(rec map[string]any) {
		rec["status"], rec["reason"] = http.StatusOK, "OK"
		rec["respHeaders"] = [][]string{{"Content-Type", "application/json"}, {"Content-Length", strconv.Itoa(len(body))}}
		rec["body"] = map[string]any{"file": "bodies/later.json", "len": len(body),
			"sha256": fmt.Sprintf("%x", sha256.Sum256([]byte(body)))}
	})
}

// rewritten edits the record of the one request of url in the capture at dir.
func rewritten(t *testing.T, dir, url string, edit func(rec map[string]any)) {
	t.Helper()
	file := filepath.Join(dir, "requests.jsonl")
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	lines, held := strings.SplitAfter(string(data), "\n"), 0
	for i, line := range lines {
		var rec map[string]any
		if line == "" || json.Unmarshal([]byte(line), &rec) != nil || rec["url"] != url {
			continue
		}
		held++
		edit(rec)
		out, err := json.Marshal(rec)
		if err != nil {
			t.Fatal(err)
		}
		lines[i] = string(out) + "\n"
	}
	if held != 1 {
		t.Fatalf("the capture asked for %s %d times, want once", url, held)
	}
	if err := os.WriteFile(file, []byte(strings.Join(lines, "")), 0o600); err != nil {
		t.Fatal(err)
	}
}
