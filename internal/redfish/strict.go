// SPDX-License-Identifier: BSD-3-Clause

package redfish

import (
	"bytes"
	jsonv1 "encoding/json"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"io"
)

// ErrStrict is a body that is not the one JSON value asked for within its cap.
var ErrStrict = errors.New("redfish: the body does not decode as asked")

// Strict decodes body, which must be one JSON value of at most most bytes and nothing else, into v. Bounding the
// bytes held is the caller's: a caller that reads a body through a bounded reader passes the length it holds, and
// one that decodes before it has read the body passes its cap. Member names match with case, a name given twice
// at any depth is refused, and text that is not UTF-8 is refused. A member v has no field for is ignored, since a BMC may carry
// members the caller has no use for. The error is fixed and quotes nothing of the body.
func Strict(body []byte, most int, v any) error {
	if len(body) > most || json.Unmarshal(body, v) != nil {
		return ErrStrict
	}
	return nil
}

// Fault is the one way a captured body is not strict JSON that a declaration of it names.
type Fault string

// The faults a body can be declared to hold.
const (
	// DuplicateName is a name given twice in one object.
	DuplicateName Fault = "duplicate-name"
	// InvalidText is a string that is not valid text: bytes that are not UTF-8, or an escaped lone surrogate.
	InvalidText Fault = "invalid-text"
)

// StrictFault is the fault of a body that decodes only once one allowance is made, and says whether there is one. A
// body that is strict, that passes only under both allowances, that is not JSON at all, or that is over most bytes,
// has none. It decodes to classify and reads no value out of the body.
func StrictFault(body []byte, most int) (Fault, bool) {
	if len(body) > most || decodes(body) {
		return "", false
	}
	switch {
	case decodes(body, jsontext.AllowDuplicateNames(true)):
		return DuplicateName, true
	case decodes(body, jsontext.AllowInvalidUTF8(true)):
		return InvalidText, true
	}
	return "", false
}

// decodes says whether body is one JSON value and nothing else, under opts, reading it in place and holding none of it.
func decodes(body []byte, opts ...jsontext.Options) bool {
	d := jsontext.NewDecoder(bytes.NewBuffer(body), opts...)
	if d.SkipValue() != nil {
		return false
	}
	_, err := d.ReadToken()
	return err == io.EOF
}

// Refused says whether body is JSON to a tolerant reader that Strict refuses: a name given twice at any depth, or
// text that is not UTF-8. It also refuses a body whose open objects hold more than maxNamesHeld names at once, since
// those names are what it keeps: it reads the body a token at a time and builds no tree of its members, so it holds
// at most the bound's names and one token, whatever the body's shape. A number past any float is no refusal.
func Refused(body []byte) bool {
	// Most bodies are strict, which the decoder tells at a fraction of the cost. It bounds no names itself, but each has a
	// colon, so a body with fewer colons than the bound cannot make it hold more.
	if bytes.Count(body, []byte{':'}) < maxNamesHeld && decodes(body) || !jsonv1.Valid(body) {
		return false
	}
	d := jsontext.NewDecoder(bytes.NewReader(body), jsontext.AllowDuplicateNames(true))
	// One set holds the names of every object open, each by its depth, and a stack each open object's: a set of
	// its own each would keep, once emptied, the room its most names took, and a body could leave one such at
	// every depth.
	type named struct {
		depth int
		name  string
	}
	held := map[named]struct{}{}
	var open [][]string
	name := false
	for {
		tok, err := d.ReadToken()
		if err == io.EOF {
			return false
		}
		if err != nil {
			return true
		}
		switch k := tok.Kind(); {
		case name && k == '"':
			n := named{len(open), tok.String()}
			if _, twice := held[n]; twice || len(held) == maxNamesHeld {
				return true
			}
			held[n] = struct{}{}
			open[len(open)-1] = append(open[len(open)-1], n.name)
			name = false
			continue
		case k == '{' || k == '[':
			open = append(open, nil)
		case k == '}' || k == ']':
			for _, n := range open[len(open)-1] {
				delete(held, named{len(open), n})
			}
			open = open[:len(open)-1]
		}
		in, read := d.StackIndex(d.StackDepth())
		name = in == '{' && read%2 == 0
	}
}

// maxNamesHeld bounds the names of the objects open at once that Refused holds.
const maxNamesHeld = 1 << 16
