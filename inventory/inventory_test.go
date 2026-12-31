// SPDX-License-Identifier: BSD-3-Clause

package inventory_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/sineferro/tyto/inventory"
)

func TestWrittenIsRead(t *testing.T) {
	path := filepath.Join(t.TempDir(), "inventory")
	want := []inventory.Record{
		{Node: 1, Redfish: "127.0.0.1:1", IPMI: "127.0.0.1:2", API: "unix:/run/a", APITLS: true, User: "root", Password: "p",
			Systems: []inventory.System{{Path: "/redfish/v1/Systems/1", Serial: "S-1", UUID: "u"}},
			MACs: []inventory.NIC{{
				Role: "host", Path: "/redfish/v1/Systems/1/EthernetInterfaces/1", MAC: "02:00:00:00:00:01",
			}},
			Places: map[string]json.RawMessage{"rack": json.RawMessage(`"r-1"`)}},
		{Node: 2, Redfish: "127.0.0.1:3", API: "127.0.0.1:4", Systems: []inventory.System{}, MACs: []inventory.NIC{}},
	}
	os.WriteFile(path, []byte("an older one, which others may read"), 0o644)
	if err := inventory.Write(path, want); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(path)
	if err != nil || fi.Mode() != 0o600 {
		t.Fatalf("the file is %v, %v", fi.Mode(), err)
	}
	if got, err := inventory.Read(path, fi.Size()); err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("read %+v, %v", got, err)
	}
	if got, err := inventory.Read(path, fi.Size()-1); err != inventory.ErrFile {
		t.Errorf("with a lower limit it is %+v, %v", got, err)
	}
}

// The file is for tools of other languages too, so its members and their order are held to a text.
func TestTheFile(t *testing.T) {
	const text = `[
  {
    "node": 3,
    "redfish": "127.0.0.1:1",
    "ipmi": "127.0.0.1:2",
    "api": "unix:/run/a",
    "apiTLS": true,
    "user": "root",
    "password": "p",
    "systems": [
      {
        "path": "/redfish/v1/Systems/1",
        "serial": "S-1",
        "uuid": "u"
      }
    ],
    "macs": [
      {
        "role": "host",
        "path": "/redfish/v1/Systems/1/EthernetInterfaces/1",
        "mac": "02:00:00:00:00:01"
      }
    ],
    "places": {
      "rack": "r-1"
    }
  },
  {
    "node": 4,
    "redfish": "127.0.0.1:3",
    "api": "127.0.0.1:4",
    "systems": [],
    "macs": []
  }
]
`
	records := []inventory.Record{
		{Node: 3, Redfish: "127.0.0.1:1", IPMI: "127.0.0.1:2", API: "unix:/run/a", APITLS: true, User: "root", Password: "p",
			Systems: []inventory.System{{Path: "/redfish/v1/Systems/1", Serial: "S-1", UUID: "u"}},
			MACs: []inventory.NIC{{
				Role: "host", Path: "/redfish/v1/Systems/1/EthernetInterfaces/1", MAC: "02:00:00:00:00:01",
			}},
			Places: map[string]json.RawMessage{"rack": json.RawMessage(`"r-1"`)}},
		{Node: 4, Redfish: "127.0.0.1:3", API: "127.0.0.1:4", Systems: []inventory.System{}, MACs: []inventory.NIC{}},
	}
	dir := t.TempDir()
	written, given := filepath.Join(dir, "written"), filepath.Join(dir, "given")
	if err := inventory.Write(written, records); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(written); err != nil || string(b) != text {
		t.Errorf("the file has %s, %v, want %s", b, err, text)
	}
	os.WriteFile(given, []byte(text), 0o600)
	if got, err := inventory.Read(given, 1<<10); err != nil || !reflect.DeepEqual(got, records) {
		t.Errorf("read %+v, %v", got, err)
	}
}

func TestWriteRefusesPlace(t *testing.T) {
	for name, there := range map[string]func(path, other string) error{
		"a directory":             func(path, _ string) error { return os.Mkdir(path, 0o700) },
		"a link":                  func(path, other string) error { return os.Symlink(other, path) },
		"a file of a second name": func(path, other string) error { return os.Link(other, path) },
		"a file in no directory":  func(path, _ string) error { return os.Remove(filepath.Dir(path)) },
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			other, path := filepath.Join(dir, "other"), filepath.Join(dir, "in", "inventory")
			os.WriteFile(other, []byte("kept"), 0o600)
			os.Mkdir(filepath.Dir(path), 0o700)
			if err := there(path, other); err != nil {
				t.Fatal(err)
			}
			if err := inventory.Write(path, []inventory.Record{{Password: "p"}}); err != inventory.ErrPlace {
				t.Errorf("it gives %v", err)
			}
			if b, err := os.ReadFile(other); string(b) != "kept" {
				t.Errorf("the other file has %q, %v", b, err)
			}
		})
	}
}

func TestReadRefuses(t *testing.T) {
	for _, text := range []string{"", "{}", `[{"node": "one"}]`, `[{"node": 1}`} {
		path := filepath.Join(t.TempDir(), "inventory")
		os.WriteFile(path, []byte(text), 0o600)
		if got, err := inventory.Read(path, 1<<10); err != inventory.ErrFile {
			t.Errorf("%q gives %+v, %v", text, got, err)
		}
	}
	if _, err := inventory.Read(filepath.Join(t.TempDir(), "none"), 1<<10); err != inventory.ErrFile {
		t.Errorf("no file gives %v", err)
	}
}
