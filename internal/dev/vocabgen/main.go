// SPDX-License-Identifier: BSD-3-Clause

// Command vocabgen writes the member vocabulary file from a downloaded directory of the DMTF JSON schemas: every key
// of every "properties" object and every one-word value of every "enum" array, sorted. With -properties it writes the
// property names file: the keys alone. It never downloads anything; the files are shipped, and tests only re-parse
// them.
package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

func walk(o any, names map[string]bool, enums bool) {
	switch v := o.(type) {
	case map[string]any:
		if p, ok := v["properties"].(map[string]any); ok {
			for k := range p {
				names[k] = true
			}
		}
		if e, ok := v["enum"].([]any); ok && enums {
			for _, x := range e {
				// A value with a blank or a byte beyond ASCII is no one-word name; unlike a member name, it is left out.
				if s, ok := x.(string); ok && printable(s) {
					names[s] = true
				}
			}
		}
		for _, c := range v {
			walk(c, names, enums)
		}
	case []any:
		for _, c := range v {
			walk(c, names, enums)
		}
	}
}

func printable(n string) bool {
	return n != "" && !strings.ContainsFunc(n, func(r rune) bool { return r <= 32 || r >= 127 })
}

// vocabulary is the file's text for the schemas in dir, and how many names it holds; enums adds the enum values.
func vocabulary(dir, release string, enums bool) (string, int, error) {
	files, err := filepath.Glob(filepath.Join(dir, "*.json"))
	if err != nil {
		return "", 0, err
	}
	slices.Sort(files)
	names := map[string]bool{}
	for _, f := range files {
		data, err := os.ReadFile(f) //nolint:gosec // the files are the ones the glob of the given directory names
		if err != nil {
			return "", 0, err
		}
		var doc any
		if json.Unmarshal(data, &doc) != nil {
			return "", 0, fmt.Errorf("vocabgen: %s is not JSON", filepath.Base(f))
		}
		walk(doc, names, enums)
	}
	var list []string
	for n := range names {
		if !printable(n) {
			return "", 0, fmt.Errorf("vocabgen: a name holds a blank, a control or a byte beyond ASCII")
		}
		list = append(list, n)
	}
	slices.Sort(list)
	var body strings.Builder
	for _, n := range list {
		body.WriteString(n + "\n")
	}
	sum := sha256.Sum256([]byte(body.String()))
	return "# DSP8010 " + release + "\n# sha256 " + hex.EncodeToString(sum[:]) + "\n" + body.String(), len(list), nil
}

func run(args []string, out io.Writer) error {
	enums := true
	if len(args) == 3 && args[0] == "-properties" {
		enums, args = false, args[1:]
	}
	if len(args) != 2 {
		return fmt.Errorf("usage: vocabgen [-properties] <release> <json-schema directory>")
	}
	text, n, err := vocabulary(args[1], args[0], enums)
	if err != nil {
		return err
	}
	_, err = io.WriteString(out, text)
	fmt.Fprintf(os.Stderr, "vocabgen: %d names\n", n)
	return err
}

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
}
