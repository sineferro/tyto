// SPDX-License-Identifier: BSD-3-Clause

// Command readonlygen writes the read-only flags file from a downloaded directory of the DMTF JSON schemas: for each
// named schema version, the JSON Pointer of every property its schema marks read-only, through the object types it
// holds, sorted. It never downloads anything; the file is shipped, and tests only re-parse it.
package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/sineferro/tyto/internal/redfish"
)

// maxDepth bounds how deep the walk follows object types, which some schemas nest through themselves.
const maxDepth = 8

var (
	versioned = regexp.MustCompile(`^([A-Za-z0-9]+)\.v[0-9]+_[0-9]+_[0-9]+$`)
	refForm   = regexp.MustCompile(`^(?:https?://redfish\.dmtf\.org/schemas/v1/([A-Za-z0-9_.]+\.json))?` +
		`#/definitions/([A-Za-z0-9_]+)$`)
)

type walker struct {
	dir   string
	files map[string]map[string]any
	out   map[string]bool
}

// definitions is the definitions of a schema file in the directory, read once.
func (w *walker) definitions(file string) (map[string]any, error) {
	if d, ok := w.files[file]; ok {
		return d, nil
	}
	data, err := os.ReadFile(filepath.Join(w.dir, filepath.Base(file))) //nolint:gosec // a schema file of the given directory
	if err != nil {
		return nil, err
	}
	var doc struct {
		Definitions map[string]any `json:"definitions"`
	}
	if json.Unmarshal(data, &doc) != nil {
		return nil, fmt.Errorf("readonlygen: %s is not a schema", filepath.Base(file))
	}
	w.files[file] = doc.Definitions
	return doc.Definitions, nil
}

// ref is the definition a property's type names, in the file it names or else in file, and that file.
func (w *walker) ref(file string, prop map[string]any) (map[string]any, string, error) {
	r, _ := prop["$ref"].(string)
	if r == "" {
		if alts, ok := prop["anyOf"].([]any); ok {
			for _, a := range alts {
				if m, ok := a.(map[string]any); ok && m["$ref"] != nil {
					r, _ = m["$ref"].(string)
					break
				}
			}
		}
	}
	m := refForm.FindStringSubmatch(r)
	if m == nil {
		return nil, "", nil
	}
	if m[1] != "" {
		file = m[1]
	}
	defs, err := w.definitions(file)
	if err != nil {
		return nil, "", err
	}
	d, _ := defs[m[2]].(map[string]any)
	return d, file, nil
}

// walk records every read-only property of def, an object type of file, under prefix.
func (w *walker) walk(file string, def map[string]any, prefix string, depth int) error {
	props, _ := def["properties"].(map[string]any)
	if depth > maxDepth {
		return nil
	}
	for name, p := range props {
		prop, _ := p.(map[string]any)
		ptr := prefix + redfish.Pointer(name)
		if ro, _ := prop["readonly"].(bool); ro {
			w.out[ptr] = true
			continue
		}
		if _, array := prop["items"]; array {
			continue
		}
		inner, at, err := w.ref(file, prop)
		if err != nil {
			return err
		}
		if inner == nil {
			continue
		}
		if ro, _ := inner["readonly"].(bool); ro {
			w.out[ptr] = true
			continue
		}
		if err := w.walk(at, inner, ptr, depth+1); err != nil {
			return err
		}
	}
	return nil
}

// flags is the file's text for the named schema versions in dir, and how many flags it holds.
func flags(dir, release string, types []string) (string, int, error) {
	var lines []string
	for _, t := range types {
		m := versioned.FindStringSubmatch(t)
		if m == nil {
			return "", 0, fmt.Errorf("readonlygen: %q is not a schema version", t)
		}
		w := &walker{dir: dir, files: map[string]map[string]any{}, out: map[string]bool{}}
		defs, err := w.definitions(t + ".json")
		if err != nil {
			return "", 0, err
		}
		top, ok := defs[m[1]].(map[string]any)
		if !ok {
			return "", 0, fmt.Errorf("readonlygen: %s defines no %s", t, m[1])
		}
		if err := w.walk(t+".json", top, "", 0); err != nil {
			return "", 0, err
		}
		for ptr := range w.out {
			if strings.ContainsAny(ptr, " \n") {
				return "", 0, fmt.Errorf("readonlygen: a pointer of %s holds a blank or a newline", t)
			}
			lines = append(lines, t+" "+ptr)
		}
	}
	slices.Sort(lines)
	lines = slices.Compact(lines)
	body := strings.Join(lines, "\n") + "\n"
	sum := sha256.Sum256([]byte(body))
	return "# DSP8010 " + release + "\n# sha256 " + hex.EncodeToString(sum[:]) + "\n" + body, len(lines), nil
}

func run(args []string, out io.Writer) error {
	if len(args) < 3 {
		return errors.New("usage: readonlygen <release> <json-schema directory> <schema version>")
	}
	text, n, err := flags(args[1], args[0], args[2:])
	if err != nil {
		return err
	}
	_, err = io.WriteString(out, text)
	fmt.Fprintf(os.Stderr, "readonlygen: %d flags\n", n)
	return err
}

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
}
