// SPDX-License-Identifier: BSD-3-Clause

package stubbmc_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/testing/stubbmc"
)

func TestTreePaths(t *testing.T) {
	s, _ := start(t, mockupScript())
	if code, body := exchange(t, s.Addr(), get("/redfish/v1/Systems/")); code != 200 ||
		string(body) != string(mockupFile(t, "/redfish/v1/Systems")) {
		t.Fatalf("GET with a trailing slash = %d, want 200 with the resource", code)
	}
	// Each names a file or a path outside the resource tree: a miss, never the file and never 500.
	for _, target := range []string{
		"/", "/redfish/v1foo", "/redfish/v1XSystems", "/redfish/v1Systems",
		"/redfish/v1/Systems/../Chassis", "/redfish/v1/../../etc/passwd", "/redfish/v1/Systems/%2e%2e",
		"/redfish/v1/./Systems", "/redfish/v1//Systems",
		"/redfish/v1/explorer_config.json", "/redfish/v1/index.json", "/redfish/v1/Chassis/index.json/",
		"/redfish/v1/" + strings.Repeat("a", 300),
	} {
		code, body := exchange(t, s.Addr(), get(target))
		if code != 404 {
			t.Errorf("GET %s = %d, want 404", target, code)
		}
		noTree(t, target, body)
	}
}

func TestTreeSymlinkEscape(t *testing.T) {
	dir, outside := t.TempDir(), t.TempDir()
	for _, d := range []string{dir, outside} {
		if err := os.WriteFile(filepath.Join(d, "index.json"), []byte(`{"@odata.id":"/redfish/v1"}`), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(outside, filepath.Join(dir, "Escape")); err != nil {
		t.Skip("no symlinks here:", err)
	}
	s := stubbmc.New(&stubbmc.Script{Tree: dir}, clock.NewDriven(epoch))
	if err := s.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	if code, _ := exchange(t, s.Addr(), request("GET", "/redfish/v1", "")); code != 200 {
		t.Fatalf("GET /redfish/v1 = %d, want 200", code)
	}
	if code, _ := exchange(t, s.Addr(), request("GET", "/redfish/v1/Escape", "")); code != 404 {
		t.Fatalf("GET through a symlink out of the tree = %d, want 404", code)
	}
}
