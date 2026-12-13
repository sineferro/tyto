// SPDX-License-Identifier: BSD-3-Clause

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sineferro/tyto/internal/rules"
)

func TestVocabgen(t *testing.T) {
	schemas := func(t *testing.T, files map[string]string) string {
		t.Helper()
		dir := t.TempDir()
		for name, text := range files {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		return dir
	}
	good := map[string]string{
		"A.json": `{"definitions": {"A": {"properties": {"Zed": {"properties": {"Inner": {}}}, "Alpha": {}}}}}`,
		"B.json": `{"allOf": [{"properties": {"Alpha": {}, "Beta": {}}}]}`,
		"D.txt":  `{"properties": {"Skipped": {}}}`,
	}
	t.Run("every properties key of the JSON files, sorted, under the header", func(t *testing.T) {
		var out bytes.Buffer
		if err := run([]string{"9.9", schemas(t, good)}, &out); err != nil {
			t.Fatal(err)
		}
		if got := out.String(); !strings.HasPrefix(got, "# DSP8010 9.9\n# sha256 ") ||
			!strings.HasSuffix(got, "\nAlpha\nBeta\nInner\nZed\n") {
			t.Errorf("got %q", out.String())
		}
		if v, err := rules.ParseVocabulary(out.Bytes()); err != nil || !v.Has("Inner") || v.Has("Skipped") {
			t.Errorf("the generated file does not parse back as written: %v", err)
		}
	})
	t.Run("an enum's one-word values join the names; others are left out", func(t *testing.T) {
		// An enum's one-word values join the names; a value with a blank, a byte beyond ASCII or no string is left
		// out, and does not fail the run as such a member name does.
		files := map[string]string{
			"A.json": `{"properties": {"State": {"enum": ["StandbyOffline", "Boot Error", "Caf\u00e9", 7]}}}`,
			"B.json": `{"definitions": {"Health": {"enum": ["OK", "Critical"], "type": "string"}}}`,
		}
		var out bytes.Buffer
		if err := run([]string{"9.9", schemas(t, files)}, &out); err != nil {
			t.Fatal(err)
		}
		if got := out.String(); !strings.HasSuffix(got, "\nCritical\nOK\nStandbyOffline\nState\n") {
			t.Errorf("got %q; want the member and the one-word enum values, sorted", got)
		}
	})
	t.Run("with -properties, the member names alone: no enum value joins them", func(t *testing.T) {
		files := map[string]string{
			"A.json": `{"properties": {"State": {"enum": ["StandbyOffline", "State"]}, "Inner": {"properties": {"Z": {}}}}}`,
			"B.json": `{"definitions": {"Health": {"enum": ["OK", "Critical"], "type": "string"}}}`,
		}
		var out bytes.Buffer
		if err := run([]string{"-properties", "9.9", schemas(t, files)}, &out); err != nil {
			t.Fatal(err)
		}
		if got := out.String(); !strings.HasPrefix(got, "# DSP8010 9.9\n# sha256 ") ||
			!strings.HasSuffix(got, "\nInner\nState\nZ\n") || strings.Count(got, "\n") != 5 {
			t.Errorf("got %q; want the member names alone, sorted", got)
		}
		if err := run([]string{"-other", "9.9", schemas(t, files)}, &out); err == nil {
			t.Error("an unknown mode was taken")
		}
	})
	t.Run("a file that is not JSON, a name it cannot hold or an unreadable file fails it", func(t *testing.T) {
		for name, extra := range map[string]map[string]string{
			"not JSON":     {"C.json": `not json`},
			"a blank name": {"C.json": `{"properties": {"has space": {}}}`},
			"a tab name":   {"C.json": `{"properties": {"a\tb": {}}}`},
		} {
			files := map[string]string{}
			for k, v := range good {
				files[k] = v
			}
			for k, v := range extra {
				files[k] = v
			}
			var out bytes.Buffer
			if err := run([]string{"9.9", schemas(t, files)}, &out); err == nil || out.Len() > 0 {
				t.Errorf("%s: err %v, wrote %d bytes; want an error and nothing written", name, err, out.Len())
			}
		}
		dir := schemas(t, good)
		if err := os.Mkdir(filepath.Join(dir, "E.json"), 0o700); err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		if err := run([]string{"9.9", dir}, &out); err == nil || out.Len() > 0 {
			t.Errorf("an unreadable file: err %v, wrote %d bytes", err, out.Len())
		}
		if err := run([]string{"9.9"}, &out); err == nil {
			t.Error("run without a directory")
		}
	})
}
