// SPDX-License-Identifier: BSD-3-Clause

package answerer

import (
	"bytes"
	"maps"
	"slices"
	"strings"

	"github.com/sineferro/tyto/platform/profile"
)

// Header is one response header, name and value as received.
type Header struct{ Name, Value string }

// Record is one answered request as the importer reads it: the path, query included, the status, the headers as
// received, each one as it came and none merged, and the body.
type Record struct {
	Path    string
	Status  int
	Headers []Header
	Body    []byte
}

// ID is the controller that answered; Unknown when no rule of the family matched.
type ID string

const (
	Unknown ID = ""
	BMC     ID = "bmc"
)

// Answering names the controller that answered a 2xx response carrying headers, by the family's fingerprint. A
// fingerprint no mark matches, or one whose marks disagree, is Unknown: never guessed.
//
// The fingerprint reads three marks, each of which votes for the controller whose marks it matches: the ETag (its hex
// digits, or none, which votes only beside a charset and for the controller that takes a bare answer), on a JSON type
// the charset parameter, and the Pragma. Only votes that agree name a controller.
func Answering(fp profile.Fingerprint, headers []Header) ID {
	var etags, types []string
	pragma := false
	for _, h := range headers {
		switch {
		case strings.EqualFold(h.Name, "ETag"):
			etags = append(etags, h.Value)
		case strings.EqualFold(h.Name, "Content-Type"):
			types = append(types, h.Value)
		case strings.EqualFold(h.Name, "Pragma"):
			pragma = true
		}
	}
	if len(etags) > 1 || len(types) != 1 {
		return Unknown
	}
	isJSON, charset := mediaType(types[0])
	var votes []ID
	vote := func(c ID) {
		if c != Unknown {
			votes = append(votes, c)
		}
	}
	switch {
	case len(etags) == 0:
		if charset {
			vote(ruled(fp, func(m profile.Marks) bool { return m.Bare }))
		}
	default:
		c := ruled(fp, func(m profile.Marks) bool { return m.ETag != nil && hex(etags[0], *m.ETag) })
		if c == Unknown {
			return Unknown
		}
		vote(c)
	}
	if isJSON {
		vote(ruled(fp, func(m profile.Marks) bool { return m.Charset != nil && *m.Charset == charset }))
	}
	vote(ruled(fp, func(m profile.Marks) bool { return m.Pragma != nil && *m.Pragma == pragma }))
	if len(votes) == 0 {
		return Unknown
	}
	for _, v := range votes[1:] {
		if v != votes[0] {
			return Unknown
		}
	}
	return votes[0]
}

// ruled is the controller whose marks hold, in the order of the ids, or Unknown where none does.
func ruled(fp profile.Fingerprint, holds func(profile.Marks) bool) ID {
	for _, id := range slices.Sorted(maps.Keys(fp.Controllers)) {
		if holds(fp.Controllers[id]) {
			return ID(id)
		}
	}
	return Unknown
}

func hex(tag string, n int) bool {
	digits, ok := strings.CutPrefix(tag, `"`)
	if digits, ok2 := strings.CutSuffix(digits, `"`); ok && ok2 && len(digits) == n {
		return !strings.ContainsFunc(digits, func(r rune) bool { return !strings.ContainsRune(hexDigits, r) })
	}
	return false
}

const hexDigits = "0123456789abcdefABCDEF"

// mediaType says whether a Content-Type value is a JSON type, and whether it carries a charset parameter with a value.
func mediaType(value string) (isJSON, charset bool) {
	params := strings.Split(value, ";")
	media := strings.ToLower(strings.TrimSpace(params[0]))
	if media != "application/json" && !strings.HasSuffix(media, "+json") {
		return false, false
	}
	for _, p := range params[1:] {
		name, v, _ := strings.Cut(p, "=")
		charset = charset || strings.EqualFold(strings.TrimSpace(name), "charset") && strings.TrimSpace(v) != ""
	}
	return true, charset
}

// Generated says whether a 2xx answer is one the BMC generates for a tree itself rather than relays: the BMC's by the
// fingerprint, with no ETag, a pretty body and a path the fingerprint names. It is a sub-label of the BMC.
func Generated(fp profile.Fingerprint, path string, headers []Header, body []byte) bool {
	etag := false
	for _, h := range headers {
		etag = etag || strings.EqualFold(h.Name, "ETag")
	}
	under := fp.Generated.PathContains
	return under != "" && !etag && strings.Contains(path, under) && bytes.Contains(bytes.TrimSpace(body), []byte("\n")) &&
		Answering(fp, headers) == BMC
}
