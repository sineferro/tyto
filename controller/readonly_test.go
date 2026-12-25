// SPDX-License-Identifier: BSD-3-Clause

package controller

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"testing"
)

// flagsFile is a flags file holding lines, its checksum their own.
func flagsFile(lines ...string) []byte {
	body := strings.Join(lines, "\n") + "\n"
	sum := sha256.Sum256([]byte(body))
	return []byte("# DSP8010 9.9\n# sha256 " + hex.EncodeToString(sum[:]) + "\n" + body)
}

func TestReadOnlyFile(t *testing.T) {
	t.Run("the shipped file parses, and flags what the pinned schemas mark read-only", func(t *testing.T) {
		f, err := parseReadOnly(readOnlyFile)
		if err != nil {
			t.Fatal(err)
		}
		head, _, _ := bytes.Cut(readOnlyFile, []byte("\n"))
		for _, want := range []string{"# DSP8010 2026.2 ", "4f81814e399213c9055863ddaff42791c6b3706a",
			"6db17d31a91582b50a32e98f2d26fa8495e70b65bc5c4e05429f71085de2cf6c"} {
			if !bytes.Contains(head, []byte(want)) {
				t.Errorf("the shipped file's release line %q does not name %s", head, want)
			}
		}
		for _, c := range []struct {
			schema, pointer string
			flagged         bool
		}{
			{"ComputerSystem.v1_25_0", "/PowerState", true}, {"ComputerSystem.v1_25_0", "/Boot/BootOptions", true},
			{"ComputerSystem.v1_25_0", "/Boot/BootSourceOverrideTarget", false},
			{"ComputerSystem.v1_25_0", "/Boot/BootOrder", false}, {"ComputerSystem.v1_25_0", "/Boot/BootNext", false},
			{"VirtualMedia.v1_7_0", "/ConnectedVia", true}, {"VirtualMedia.v1_7_0", "/Image", false},
			{"VirtualMedia.v1_7_0", "/Inserted", false}, {"Bios.v1_3_0", "/Id", true},
			{"Bios.v1_3_0", "/Attributes/QuietBoot", false},
			{"ComputerSystem.v1_17_0", "/PowerState", true}, {"Manager.v1_11_0", "/Id", true},
			{"Manager.v1_14_0", "/Id", true},
		} {
			if got := f[c.schema][c.pointer]; got != c.flagged {
				t.Errorf("%s %s flagged %v, want %v", c.schema, c.pointer, got, c.flagged)
			}
		}
	})
	t.Run("a file whose checksum, header or order is wrong is refused", func(t *testing.T) {
		good := flagsFile("A.v1_0_0 /Id", "A.v1_0_0 /Status/Health", "B.v1_0_0 /Id")
		if _, err := parseReadOnly(good); err != nil {
			t.Fatalf("a good file: %v", err)
		}
		for name, data := range map[string][]byte{
			"a changed line":      bytes.Replace(good, []byte("B.v1_0_0"), []byte("C.v1_0_0"), 1),
			"no release":          bytes.Replace(good, []byte("# DSP8010 9.9"), []byte("# DSP8010 "), 1),
			"no header":           []byte("A.v1_0_0 /Id\n"),
			"out of order":        flagsFile("B.v1_0_0 /Id", "A.v1_0_0 /Id"),
			"a line twice":        flagsFile("A.v1_0_0 /Id", "A.v1_0_0 /Id"),
			"no pointer":          flagsFile("A.v1_0_0"),
			"a pointer without /": flagsFile("A.v1_0_0 Id"),
			"an empty line":       flagsFile("A.v1_0_0 /Id", ""),
			"no newline at the end": func() []byte {
				sum := sha256.Sum256([]byte("A.v1_0_0 /Id"))
				return []byte("# DSP8010 9.9\n# sha256 " + hex.EncodeToString(sum[:]) + "\nA.v1_0_0 /Id")
			}(),
		} {
			if _, err := parseReadOnly(data); !errors.Is(err, errReadOnly) {
				t.Errorf("%s: %v, want refused", name, err)
			}
		}
	})
}

func TestSchemaReadOnly(t *testing.T) {
	system := []byte(`{"@odata.type":"#ComputerSystem.v1_25_0.ComputerSystem","PowerState":"On","Boot":{}}`)
	for _, c := range []struct {
		body    []byte
		pointer string
		flagged bool
	}{
		{system, "/PowerState", true},
		{system, "/Boot/BootOptions/@odata.id", true},
		{system, "/Boot/BootSourceOverrideTarget", false},
		{system, "/Status/Health", true},
		{[]byte(`{"@odata.type":"#ComputerSystem.v1_0_0.ComputerSystem"}`), "/PowerState", false},
		{[]byte(`{"PowerState":"On"}`), "/PowerState", false},
		{[]byte(`{"@odata.type":"ComputerSystem.v1_25_0"}`), "/PowerState", false},
		{[]byte(`{"@odata.type":7}`), "/PowerState", false},
	} {
		if got := schemaReadOnly(schemaOf(c.body), c.pointer); got != c.flagged {
			t.Errorf("%s in %s flagged %v, want %v", c.pointer, c.body, got, c.flagged)
		}
	}
}

func TestMatches(t *testing.T) {
	target := []string{"redfish", "v1", "Systems", "{id}"}
	for path, want := range map[string]bool{"/redfish/v1/Systems/1": true, "/redfish/v1/Systems/1/": true,
		"/redfish/v1/Systems/1/Bios": false, "/redfish/v1/Systems": false, "/redfish/v1/Systems//": false,
		"/redfish/v1/Chassis/1": false} {
		if got := matches(target, path); got != want {
			t.Errorf("matches(%q) = %v, want %v", path, got, want)
		}
	}
	if matches([]string{"a", "{id}", "b"}, "/a//b") {
		t.Error("a wildcard matched an empty segment")
	}
}
