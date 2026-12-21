// SPDX-License-Identifier: BSD-3-Clause

// Package registry holds the DMTF data vendored beside it, with its licence: the Base message registry, which Base
// holds by message id and Lookup reads one of. The registry is embedded, so a lookup never touches the file system.
package registry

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

// Base returns the Base registry's messages by id. It panics on a registry that does not parse, for it is embedded.
func Base() map[string]Message {
	var reg struct{ Messages map[string]Message }
	if err := json.Unmarshal(base, &reg); err != nil {
		panic("registry: the embedded Base registry does not parse")
	}
	return reg.Messages
}

// Lookup is the named Base registry message, and whether the registry has it.
func Lookup(id string) (Message, bool) {
	m, ok := Base()[id]
	return m, ok
}
