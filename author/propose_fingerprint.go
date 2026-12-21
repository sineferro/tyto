// SPDX-License-Identifier: BSD-3-Clause

package author

import (
	"cmp"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/sineferro/tyto/ingest/answerer"
	"github.com/sineferro/tyto/ingest/importer"
	"github.com/sineferro/tyto/platform/profile"
)

// fingerprint proposes the marks that name the BMC as the answerer of the most of the answers that name none, as the
// importer reads marks, where the family states none: a second controller and its marks are the characteriser's call.
func (p *proposer) fingerprint(g Gap) {
	f := p.familyAt(g, "/fingerprint/controllers/bmc")
	heads, _ := p.o.unnamed()
	if stated := p.o.table.Rules[p.o.store.Family()].Fingerprint.Controllers; len(stated) > 0 {
		f.Judgements = []string{"answers name no controller by the marks the family states: say whose they are, " +
			tagShapes(heads, stated)}
	} else {
		f.Value, f.Judgements = fingerprintOf(heads)
	}
	p.put(f)
}

// unnamed is the heads of the answers of o that name no controller, and how many more there are at the service's own
// documents, which the BMC's web server tags as it tags files, so that no mark is to be found for them.
func (o *opened) unnamed() (open [][]answerer.Header, known int) {
	return unnamed(slices.Concat(o.store.Resources(), o.store.Queries()),
		o.table.Rules[o.store.Family()].Fingerprint.Controllers)
}

func unnamed(rs []importer.Resource, controllers map[string]profile.Marks) (open [][]answerer.Header, known int) {
	for _, r := range rs {
		switch {
		case r.Status/100 != 2 || r.Controller != answerer.Unknown:
		case serviceDocument.MatchString(r.Path) && !relayTagged(r.Headers, controllers):
			known++
		default:
			open = append(open, r.Headers)
		}
	}
	return open, known
}

// serviceDocument is the paths at which the protocol has the service that is asked serve its own documents.
var serviceDocument = regexp.MustCompile(`^/redfish/v1/((\$metadata|odata)/?|(JsonSchemas|Schemas|Registries)(/.*)?)$`)

// relayTagged says whether head has the tag the marks give a relayed controller, weak or beside another too, whose other
// marks it then lacks: it may be the relay's answer, wherever it is. The other marks alone say nothing here, as a file
// server's answers have the same charset and Pragma.
func relayTagged(head []answerer.Header, controllers map[string]profile.Marks) bool {
	return slices.ContainsFunc(head, func(h answerer.Header) bool {
		tag := strings.TrimPrefix(h.Value, "W/")
		if !strings.EqualFold(h.Name, "ETag") || !quotedHex.MatchString(tag) {
			return false
		}
		for id, m := range controllers {
			if id != string(answerer.BMC) && m.ETag != nil && len(tag)-2 == *m.ETag {
				return true
			}
		}
		return false
	})
}

// fingerprintOf is the BMC's marks as a family states them, by marksOf, with the judgements they leave: none where no
// mark names an answer, and the answers they name no controller of, by tagShapes.
func fingerprintOf(heads [][]answerer.Header) (any, []string) {
	best, named := marksOf(heads)
	if named == 0 {
		return nil, []string{"the answers share no mark: name their controllers and the marks of each, " + tagShapes(heads, nil)}
	}
	var judged []string
	if named < len(heads) {
		marks := map[string]profile.Marks{string(answerer.BMC): best}
		left := slices.DeleteFunc(slices.Clone(heads), func(h []answerer.Header) bool {
			return answerer.Answering(profile.Fingerprint{Controllers: marks}, h) == answerer.BMC
		})
		judged = []string{fmt.Sprintf("%d answers keep no controller by these marks: say whose they are, %s", len(left),
			tagShapes(left, marks))}
	}
	v := Map{}
	if best.ETag != nil {
		v = append(v, Member{"etag", *best.ETag})
	}
	if best.Bare {
		v = append(v, Member{"bare", true})
	}
	if best.Charset != nil {
		v = append(v, Member{"charset", *best.Charset})
	}
	if best.Pragma != nil {
		v = append(v, Member{"pragma", *best.Pragma})
	}
	return v, judged
}

// maxTagShapes is the most shapes of tag a judgement names.
const maxTagShapes = 8

// tagShapes counts the answers with heads, which the marks name no controller of, by the shape of their ETag, the most
// common first.
func tagShapes(heads [][]answerer.Header, controllers map[string]profile.Marks) string {
	counts := map[string]int{}
	for _, h := range heads {
		counts[tagShape(h, controllers)]++
	}
	shapes := slices.SortedFunc(maps.Keys(counts), func(a, b string) int {
		return cmp.Or(cmp.Compare(counts[b], counts[a]), strings.Compare(a, b))
	})
	var out []string
	rest := 0
	for i, s := range shapes {
		if i < maxTagShapes {
			out = append(out, fmt.Sprintf("%d %s", counts[s], s))
		} else {
			rest += counts[s]
		}
	}
	if rest > 0 {
		out = append(out, fmt.Sprintf("%d of other shapes", rest))
	}
	return "by the shape of their ETag: " + strings.Join(out, ", ")
}

var (
	quotedHex = regexp.MustCompile(`^"[0-9a-fA-F]+"$`)
	hexParts  = regexp.MustCompile(`^"?[0-9a-fA-F]+([-.:][0-9a-fA-F]+)+"?$`)
)

// tagShape is the shape of the ETag of an answer with head, which the marks name no controller of.
func tagShape(head []answerer.Header, controllers map[string]profile.Marks) string {
	var tags []string
	for _, h := range head {
		if strings.EqualFold(h.Name, "ETag") {
			tags = append(tags, h.Value)
		}
	}
	if len(tags) == 0 {
		return "none"
	} else if len(tags) > 1 {
		return "more than one"
	}
	tag := tags[0]
	n := len(strings.Trim(tag, `"`))
	digits := fmt.Sprintf("hex of %d digits", n)
	if n > maxTagDigits {
		digits = fmt.Sprintf("hex of more than %d digits", maxTagDigits)
	}
	switch {
	case strings.HasPrefix(tag, "W/"):
		return "weak"
	case hexParts.MatchString(tag):
		return "hex in parts"
	case quotedHex.MatchString(tag):
		for _, m := range controllers {
			if m.ETag != nil && *m.ETag == n {
				return "quoted " + digits + ", as the marks state, whose other headers do not agree"
			}
		}
		return "quoted " + digits + ", which no marks state"
	case quotedHex.MatchString(`"` + tag + `"`):
		return digits + " with no quotes"
	}
	return "no hex"
}

// maxTagDigits is the most digits a tag's shape is told apart by.
const maxTagDigits = 64

// marksOf is the marks that name the BMC as the controller of the most of the answers with heads, the fewest marks of
// those that name as many, and how many they name.
func marksOf(heads [][]answerer.Header) (profile.Marks, int) {
	digits := map[int]bool{}
	for _, h := range heads {
		if m := hexTag.FindStringSubmatch(header(h, "ETag")); m != nil {
			digits[len(m[2])] = true
		}
	}
	best, named := profile.Marks{}, 0
	var tags []*int
	for d := range digits {
		tags = append(tags, &d)
	}
	slices.SortFunc(tags, func(a, b *int) int { return cmp.Compare(*a, *b) })
	for _, tag := range append([]*int{nil}, tags...) {
		for _, bare := range []bool{false, true} {
			for _, charset := range []*bool{nil, ptr(true), ptr(false)} {
				for _, pragma := range []*bool{nil, ptr(true), ptr(false)} {
					m := profile.Marks{ETag: tag, Bare: bare, Charset: charset, Pragma: pragma}
					fp := profile.Fingerprint{Controllers: map[string]profile.Marks{string(answerer.BMC): m}}
					n := 0
					for _, h := range heads {
						if answerer.Answering(fp, h) == answerer.BMC {
							n++
						}
					}
					// Of the marks that name as many, the fewest: a mark that casts no vote names nothing.
					if n > named || n == named && n > 0 && marks(m) < marks(best) {
						best, named = m, n
					}
				}
			}
		}
	}
	return best, named
}

func ptr[T any](v T) *T { return &v }

// marks is how many marks m reads.
func marks(m profile.Marks) int {
	n := 0
	for _, on := range []bool{m.ETag != nil, m.Bare, m.Charset != nil, m.Pragma != nil} {
		if on {
			n++
		}
	}
	return n
}
