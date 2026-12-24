// SPDX-License-Identifier: BSD-3-Clause

package author

import (
	"cmp"
	"context"
	"errors"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/sineferro/roost/format/roostdir"
	"github.com/sineferro/roost/yamlread"
	"github.com/sineferro/tyto/ingest/importer"
)

var (
	resourcePath = regexp.MustCompile(`^/redfish(/[^/?#]+)*$`)
	hexTag       = regexp.MustCompile(`^(W/)?"?([0-9a-fA-F]{1,64})"?$`)
)

// maxShort is the longest a header's name or value, or a content type, may be in a machine file.
const maxShort = 256

// holds reports whether a machine file holds s as written: the reader refuses a text past maxShort, and one that is not
// UTF-8 reads back changed.
func holds(s string) bool {
	return len(s) <= maxShort && utf8.ValidString(s)
}

// machineFile is the machine file of the capture: one style for each controller that answered, drawn from the head of its
// first answer, and each resource as a plain body under its style. The bodies are the capture's as sanitized, which is
// the machine's oracle made of it; what the file does not say, as the answers to what is missing, is left for its
// characteriser.
func machineFile(ctx context.Context, o *opened, req Request) ([]byte, error) {
	styles := Map{}
	var resources List
	have, paths := map[string]bool{}, map[string]bool{}
	raw := 0
	for _, r := range o.store.Resources() {
		c := ownerOf(r)
		at := r.Path
		if at != "/" {
			at = strings.TrimSuffix(at, "/")
		}
		if r.Defect != "" || !resourcePath.MatchString(at) || paths[c+at] {
			continue
		}
		if raw += len(r.Body); raw > maxMachineBytes {
			return nil, ErrBounds
		}
		if err := interrupted(ctx); err != nil {
			return nil, err
		}
		body, ok := decodeBody(r.Body)
		if !ok {
			continue
		}
		paths[c+at] = true
		if !have[c] {
			have[c] = true
			styles = append(styles, Member{c, styleOf(r.Headers)})
		}
		res := Map{{"path", at}, {"style", c}}
		if a := allowOf(r.Headers); a != "" {
			res = append(res, Member{"allow", a})
		}
		resources = append(resources, append(res, Member{"body", body}))
	}
	if len(resources) == 0 {
		return nil, ErrBounds
	}
	slices.SortStableFunc(styles, func(a, b Member) int { return strings.Compare(a.Key, b.Key) })
	data := Emit(document("Machine", Member{"family", o.store.Family()}, Member{"platform", req.Platform},
		Member{"styles", styles}, Member{"resources", resources}))
	if err := o.roost.FitMachine(req.Machine, data); err != nil {
		return nil, machineRefusal(err)
	}
	return data, nil
}

// machineRefusal is err, a refusal of the machine file with the roost's machines, as a scaffold's: a file past its own
// bounds, or the roost's machines past those they share, is the bounds on a scaffold; anything else is the roost's own.
func machineRefusal(err error) error {
	for _, k := range []error{yamlread.ErrBytes, yamlread.ErrTotal, yamlread.ErrFiles, yamlread.ErrNodes, yamlread.ErrWidth,
		yamlread.ErrDepth, yamlread.ErrKeyWork, roostdir.ErrTooMany} {
		if errors.Is(err, k) {
			return ErrBounds
		}
	}
	return err
}

func header(hs []importer.Header, name string) string {
	for _, h := range hs {
		if strings.EqualFold(h.Name, name) {
			return h.Value
		}
	}
	return ""
}

// allowOf is the Allow header of an answer, empty where it has none that a machine file holds.
func allowOf(hs []importer.Header) string {
	if a := header(hs, "Allow"); holds(a) {
		return a
	}
	return ""
}

// styleOf is how the controller whose answer has headers hs writes its answers: its headers in order, those a fill stands
// for as the fill, the ETag as its form, and the rest as written where the file holds them. Of an answer that gives the
// ETag or the content type twice, the first draws the style, which states each once.
func styleOf(hs []importer.Header) Map {
	var style Map
	var heads List
	var tagged, drawn, typed bool
	for _, h := range hs {
		fill := map[string]string{"content-type": "${type}", "content-length": "${length}", "allow": "${allow}",
			"date": "${date}", "link": "${link}"}[strings.ToLower(h.Name)]
		switch {
		case strings.EqualFold(h.Name, "ETag") && tagged:
			if !drawn {
				continue
			}
			fill = "${etag}"
		case strings.EqualFold(h.Name, "ETag"):
			tagged = true
			m := hexTag.FindStringSubmatch(h.Value)
			if m == nil || m[1] != "" && !strings.Contains(h.Value, `"`) {
				continue
			}
			etag := Map{{"digits", len(m[2])}}
			if m[2] != strings.ToLower(m[2]) && m[2] == strings.ToUpper(m[2]) {
				etag = append(etag, Member{"upper", true})
			}
			if strings.Contains(h.Value, `"`) {
				etag = append(etag, Member{"quoted", true})
			}
			if m[1] != "" {
				etag = append(etag, Member{"weak", true})
			}
			style = append(style, Member{"etag", etag})
			fill, drawn = "${etag}", true
		case strings.EqualFold(h.Name, "Content-Type"):
			if !typed && holds(h.Value) {
				style = append(style, Member{"contentType", h.Value})
			}
			typed = true
		case !holds(h.Name) || fill == "" && (!holds(h.Value) || strings.Contains(h.Value, "${")):
			continue
		}
		heads = append(heads, List{h.Name, cmp.Or(fill, h.Value)})
	}
	return append(style, Member{"headers", heads})
}
