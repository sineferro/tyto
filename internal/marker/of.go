// SPDX-License-Identifier: BSD-3-Clause

package marker

import (
	"encoding/json/v2"
	"errors"
	"strings"
)

// MaxLine is the most bytes a marker line holds.
const MaxLine = 4 << 10

var errNoTool = errors.New("marker: no tool named")

// Of reads the tool and the version from a marker line. It is the only way to match a marker to a tool.
func Of(data []byte) (Tool, string, error) {
	var m struct {
		Unsanitized int    `json:"unsanitized"`
		Tool        string `json:"tool"`
		Format      int    `json:"format"`
		Created     string `json:"created"`
	}
	if len(data) > MaxLine {
		return Tool{}, "", errors.New("marker: line too long")
	}
	if err := json.Unmarshal(data, &m, json.RejectUnknownMembers(true)); err != nil {
		return Tool{}, "", errors.New("marker: not a marker line")
	}
	return Parse(m.Tool)
}

// Parse splits the text a tool records, its name and the version of its build, as Name makes it.
func Parse(text string) (Tool, string, error) {
	for _, t := range []Tool{Capture, Record, Fixtures, Sanitize} {
		if v, ok := strings.CutPrefix(text, t.name+" "); ok {
			if v == "" || strings.ContainsFunc(v, func(r rune) bool { return r <= ' ' || r == 0x7f }) {
				break
			}
			return t, v, nil
		}
	}
	return Tool{}, "", errNoTool
}

// Made reports whether data is a marker line this tool wrote, of any version.
func (t Tool) Made(data []byte) bool {
	got, _, err := Of(data)
	return err == nil && got == t
}
