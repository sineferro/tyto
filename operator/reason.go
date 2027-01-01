// SPDX-License-Identifier: BSD-3-Clause

package operator

import (
	"errors"
	"net/http"
	"regexp"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sineferro/tyto/nodeapi/bodies"
)

// The forms of the names by which a refusal says which number it is about: any other name is left out, whoever sent it.
const (
	nameForm = `[A-Za-z0-9][A-Za-z0-9_.-]{0,127}`
	pathForm = `/[A-Za-z0-9/_.~:@()%+-]{0,511}`
	whyForm  = `[A-Za-z0-9 .,:;'(){}<>/#*_-]{1,240}`
)

var (
	reasonRE = regexp.MustCompile("^" + bodies.ReasonForm + "$")
	// reasonJSON is the one body a refusal may have.
	reasonJSON = regexp.MustCompile(`^\{"reason":"(` + bodies.ReasonForm + `)"(?:,"part":"` + nameForm + `")?(?:,"resource":"` +
		pathForm + `")?(?:,"name":"` + nameForm + `")?(?:,"at":"` +
		pathForm + `")?(?:,"why":"` + whyForm + `")?\}\n$`)
	nameRE = regexp.MustCompile("^" + nameForm + "$")
	pathRE = regexp.MustCompile("^" + pathForm + "$")
	whyRE  = regexp.MustCompile("^" + whyForm + "$")
)

// readOnly is the reason of the one refusal that is a 403: the token may only read, and the call is the admin's alone.
const readOnly = "read-only"

// givesReason says whether a refusal of status may give a reason.
func givesReason(status int) bool {
	return status == http.StatusBadRequest || status == http.StatusForbidden || status == http.StatusConflict ||
		status == http.StatusServiceUnavailable
}

// reasonBody is the body of a refusal that gives a reason.
type reasonBody bodies.Refused

// members are the members of a refusal's body that say where at is.
func (at NumberAt) members() string {
	return membersOf(member{"part", at.Part, nameRE}, member{"resource", at.Resource, pathRE}, member{"name", at.Name, nameRE})
}

type member struct {
	name, text string
	form       *regexp.Regexp
}

// membersOf are those of ms whose text is of its form.
func membersOf(ms ...member) string {
	out := ""
	for _, m := range ms {
		if m.form.MatchString(m.text) {
			out += `,"` + m.name + `":"` + m.text + `"`
		}
	}
	return out
}

func (reasonBody) TransformSchema(_ huma.Registry, s *huma.Schema) *huma.Schema {
	s.Properties["reason"].Pattern = reasonRE.String()
	return s
}

// reasoned is an error that names the reason its answer gives.
type reasoned struct {
	err  error
	word string
}

func (r reasoned) Error() string { return r.err.Error() }
func (r reasoned) Unwrap() error { return r.err }

// Conflict is ErrConflict that is answered with the reason word, joined with the causes, which are never answered. A
// word that is not a reason (see bodies.ReasonForm) is answered as "conflict".
func Conflict(word string, causes ...error) error {
	return errors.Join(append([]error{reasoned{ErrConflict, word}}, causes...)...)
}

// Invalid is ErrBody that is answered with the reason word, joined with the causes, which are never answered. A word
// that is not a reason is answered as "bad-body".
func Invalid(word string, causes ...error) error {
	return errors.Join(append([]error{reasoned{ErrBody, word}}, causes...)...)
}

// Reason is the reason the API gives in body, its answer of status, and none where it is no refusal with a reason: whatever
// body holds, what is given is a word of the form every reason has.
func Reason(status int, body []byte) string {
	if givesReason(status) {
		if m := reasonJSON.FindSubmatch(body); m != nil {
			return string(m[1])
		}
	}
	return ""
}

// reasonOf is the reason err names, or fallback where it names none that is one.
func reasonOf(err error, fallback string) string {
	var r reasoned
	if errors.As(err, &r) && reasonRE.MatchString(r.word) {
		return r.word
	}
	return fallback
}
