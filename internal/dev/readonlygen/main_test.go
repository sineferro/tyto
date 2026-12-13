// SPDX-License-Identifier: BSD-3-Clause

package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReadonlygen(t *testing.T) {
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
		"Thing.v1_2_0.json": `{"definitions": {
			"Thing": {"properties": {
				"Id": {"$ref": "http://redfish.dmtf.org/schemas/v1/Common.json#/definitions/Id", "readonly": true},
				"Name": {"type": "string", "readonly": false},
				"Status": {"$ref": "http://redfish.dmtf.org/schemas/v1/Common.json#/definitions/Status"},
				"Inner": {"anyOf": [{"$ref": "#/definitions/Inner"}, {"type": "null"}]},
				"List": {"items": {"$ref": "#/definitions/Inner"}, "readonly": false},
				"Fixed": {"items": {"type": "string"}, "readonly": true},
				"Other": {"$ref": "http://redfish.dmtf.org/schemas/v1/Other.json#/definitions/Other"},
				"Kind": {"$ref": "#/definitions/Kind"}}},
			"Inner": {"properties": {"Mode": {"type": "string"}, "Seen": {"type": "boolean", "readonly": true},
				"Again": {"$ref": "#/definitions/Inner"}}},
			"Kind": {"enum": ["A"], "readonly": true}}}`,
		"Common.json": `{"definitions": {"Id": {"type": "string"},
			"Status": {"properties": {"Health": {"readonly": true}, "Note": {}}}}}`,
		"Other.json": `{"definitions": {"Other": {"anyOf": [{"$ref": "Other.v1_0_0.json#/definitions/Other"}]}}}`,
	}
	t.Run("every read-only pointer through the object types held, sorted, under the header", func(t *testing.T) {
		var out bytes.Buffer
		if err := run([]string{"9.9", schemas(t, good), "Thing.v1_2_0"}, &out); err != nil {
			t.Fatal(err)
		}
		got := out.String()
		head, body, _ := strings.Cut(got, "\n# sha256 ")
		_, body, _ = strings.Cut(body, "\n")
		deep := func(n int) string { return "Thing.v1_2_0 /Inner" + strings.Repeat("/Again", n) + "/Seen\n" }
		if head != "# DSP8010 9.9" || !strings.HasPrefix(body, "Thing.v1_2_0 /Fixed\nThing.v1_2_0 /Id\n") ||
			!strings.Contains(body, "Thing.v1_2_0 /Inner/Seen\n") || !strings.Contains(body, "Thing.v1_2_0 /Kind\n") ||
			!strings.Contains(body, "Thing.v1_2_0 /Status/Health\n") {
			t.Errorf("got %q", got)
		}
		for _, not := range []string{"/Name", "/List", "/Status/Note", "/Inner/Mode", "/Other"} {
			if strings.Contains(body, "Thing.v1_2_0 "+not+"\n") {
				t.Errorf("%s flagged in %q", not, body)
			}
		}
		if !strings.Contains(body, deep(maxDepth-1)) || strings.Contains(body, deep(maxDepth)) {
			t.Errorf("the walk did not stop at its bound: %q", body)
		}
		sum := sha256.Sum256([]byte(body))
		if !strings.Contains(got, "\n# sha256 "+hex.EncodeToString(sum[:])+"\n") {
			t.Errorf("the checksum line does not hold the body's: %q", got)
		}
	})
	t.Run("a name that is no schema version, a schema it lacks or a file that is no schema fails it", func(t *testing.T) {
		dir := schemas(t, good)
		if err := os.WriteFile(filepath.Join(dir, "Bad.v1_0_0.json"), []byte("not json"), 0o600); err != nil {
			t.Fatal(err)
		}
		for name, types := range map[string][]string{"no version": {"Thing"}, "missing file": {"Gone.v1_0_0"},
			"no definition": {"Common.v1_0_0"}, "not a schema": {"Bad.v1_0_0"}, "none named": nil} {
			var out bytes.Buffer
			if err := run(append([]string{"9.9", dir}, types...), &out); err == nil || out.Len() > 0 {
				t.Errorf("%s: err %v, wrote %d bytes; want an error and nothing written", name, err, out.Len())
			}
		}
	})
}
