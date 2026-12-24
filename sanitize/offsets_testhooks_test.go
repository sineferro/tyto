// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package sanitize

import (
	"fmt"
	"strings"
	"testing"
)

// Telling where the values of JSON in a string stand reads the string once, at every level a string is read as JSON.
func TestEmbeddedJSONReadOnce(t *testing.T) {
	base := baseRules(t)
	var members []string
	for i := range 2000 {
		members = append(members, fmt.Sprintf(`"m%d":"on","IpmiPwd%d":"rvPlanted%d"`, i, i, i))
	}
	doc := `{` + strings.Join(members, ",") + `}`
	for level := range maxEmbedded {
		body := oemConfig(doc)
		ResetWork()
		if n := len(rawCreds(t, body, base, nil)); n != 2000 {
			t.Fatalf("level %d: %d findings", level, n)
		}
		if read := WorkDone("offsets"); read > int64(2*len(body)) {
			t.Errorf("level %d: %d bytes read of a body of %d", level, read, len(body))
		}
		doc = `{"cfg":` + string(appendQuoted(nil, doc)) + `}`
	}
}
