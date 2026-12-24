// SPDX-License-Identifier: BSD-3-Clause

package controller

import (
	"bytes"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"errors"
	"strings"
	"sync"

	"github.com/sineferro/tyto/internal/redfish"
	"github.com/sineferro/tyto/internal/rfbody"
)

// The read-only flags of the DMTF schema versions the modelled families write, vendored from the pinned DSP8010
// release with its licence beside them, and written by internal/dev/readonlygen.
//
//go:embed files/dmtf-readonly.txt
var readOnlyFile []byte

var errReadOnly = errors.New("controller: not a read-only flags file")

// readOnlyFlags is the pointers a flags file marks read-only, by schema version.
type readOnlyFlags map[string]map[string]bool

// parseReadOnly reads a flags file: a release line, a checksum line holding the SHA-256 of every line after it,
// then one "<Schema>.v<N>_<N>_<N> <pointer>" a line, sorted and apart.
func parseReadOnly(data []byte) (readOnlyFlags, error) {
	head, rest, _ := bytes.Cut(data, []byte("\n"))
	second, lines, _ := bytes.Cut(rest, []byte("\n"))
	release, ok1 := strings.CutPrefix(string(head), "# DSP8010 ")
	want, ok2 := strings.CutPrefix(string(second), "# sha256 ")
	if got := sha256.Sum256(lines); !ok1 || !ok2 || release == "" || hex.EncodeToString(got[:]) != want ||
		len(lines) == 0 || lines[len(lines)-1] != '\n' {
		return nil, errReadOnly
	}
	f := readOnlyFlags{}
	last := ""
	for line := range strings.SplitSeq(string(lines[:len(lines)-1]), "\n") {
		schema, pointer, ok := strings.Cut(line, " ")
		if !ok || schema == "" || !strings.HasPrefix(pointer, "/") || line <= last {
			return nil, errReadOnly
		}
		last = line
		if f[schema] == nil {
			f[schema] = map[string]bool{}
		}
		f[schema][pointer] = true
	}
	return f, nil
}

var shippedReadOnly = sync.OnceValue(func() readOnlyFlags {
	f, err := parseReadOnly(readOnlyFile)
	if err != nil {
		panic(err)
	}
	return f
})

// odataType is the @odata.type body, a captured resource, names, without its "#"; "" for none.
func odataType(body []byte) string {
	at, err := rfbody.Locate(body, "/@odata.type")
	var typ string
	if err != nil || redfish.Strict(body[at.Start:at.End], len(body), &typ) != nil {
		return ""
	}
	typ, _ = strings.CutPrefix(typ, "#")
	return typ
}

// schemaOf is the schema version body, a captured resource, names in its @odata.type; "" for none.
func schemaOf(body []byte) string {
	typ := odataType(body)
	if i := strings.LastIndexByte(typ, '.'); i > 0 && strings.Count(typ, ".") >= 2 {
		return typ[:i]
	}
	return ""
}

// schemaReadOnly says whether schema, a schema version, marks the property at pointer, or an object holding it,
// read-only.
func schemaReadOnly(schema, pointer string) bool {
	flags := shippedReadOnly()[schema]
	for p := pointer; p != ""; p = parentOf(p) {
		if flags[p] {
			return true
		}
	}
	return false
}
