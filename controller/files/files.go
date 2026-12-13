// SPDX-License-Identifier: BSD-3-Clause

// Package files holds the DMTF data vendored beside it, with its licence: the Base message registry, which Lookup and
// Base read by message id. The registry is embedded, so a lookup never touches the file system.
package files

import (
	_ "embed"
	"encoding/json"
)

//go:embed Base.1.20.4.json
var base []byte

// Message is one Base registry message: its text, with %1 and on for its arguments, resolution and severity.
type Message struct {
	Text       string `json:"Message"`
	Resolution string
	Severity   string
}

// Base returns the named Base registry messages. It panics on a name the registry lacks, for the registry is embedded.
func Base(ids ...string) map[string]Message {
	var reg struct{ Messages map[string]Message }
	if err := json.Unmarshal(base, &reg); err != nil {
		panic("files: the embedded Base registry does not parse")
	}
	out := make(map[string]Message, len(ids))
	for _, id := range ids {
		m, ok := reg.Messages[id]
		if !ok {
			panic("files: the Base registry has no message " + id)
		}
		out[id] = m
	}
	return out
}

// Lookup is the named Base registry message, and whether the registry has it.
func Lookup(id string) (Message, bool) {
	var reg struct{ Messages map[string]Message }
	if err := json.Unmarshal(base, &reg); err != nil {
		panic("files: the embedded Base registry does not parse")
	}
	m, ok := reg.Messages[id]
	return m, ok
}
