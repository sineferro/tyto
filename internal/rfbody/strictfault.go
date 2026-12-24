// SPDX-License-Identifier: BSD-3-Clause

package rfbody

import (
	"bytes"
	"encoding/json/jsontext"
	"io"

	"github.com/sineferro/tyto/internal/redfish"
)

// StrictFault is the fault of a body that decodes only once one allowance is made, and says whether there is one. A
// body that is strict, that passes only under both allowances, that is not JSON at all, or that is over most bytes,
// has none. It decodes to classify and reads no value out of the body.
func StrictFault(body []byte, most int) (redfish.Fault, bool) {
	if len(body) > most || decodes(body) {
		return "", false
	}
	switch {
	case decodes(body, jsontext.AllowDuplicateNames(true)):
		return redfish.DuplicateName, true
	case decodes(body, jsontext.AllowInvalidUTF8(true)):
		return redfish.InvalidText, true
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
