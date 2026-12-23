// SPDX-License-Identifier: BSD-3-Clause

package record

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/sineferro/tyto/internal/exit"
	"github.com/sineferro/tyto/internal/format/trace"
	"github.com/sineferro/tyto/testing/testkit"
)

// capped writes a trace of n reads, each to its own path when paths, else to one, each on its own connection when
// conns, else on one.
func capped(t *testing.T, n int, paths, conns bool) string {
	t.Helper()
	w, dir := testTrace(t, "c")
	for i := 1; i <= n; i++ {
		p, c := "/redfish/v1/A", 1
		if paths {
			p = "/redfish/v1/A" + strconv.Itoa(i)
		}
		if conns {
			c = i
		}
		if err := w.Add(trace.Line{Seq: i, T: float64(i), Label: "c", Conn: c, Method: "GET", Path: trace.Text(p),
			RawPath: trace.Text(p), Auth: "none", Status: trace.Status{Code: 200}}); err != nil {
			t.Fatal(err)
		}
	}
	testkit.Must(t, w.Close())
	return dir
}

func TestSummaryCaps(t *testing.T) {
	endpoints, conns := maxEndpoints, maxConnections
	t.Cleanup(func() { maxEndpoints, maxConnections = endpoints, conns })
	maxEndpoints, maxConnections = 4, 4
	for _, c := range []struct {
		name         string
		n            int
		paths, conns bool
		refused      bool
	}{
		{"endpoints at the cap are summarized", 4, true, false, false},
		{"one endpoint past the cap is refused", 5, true, false, true},
		{"connections at the cap are summarized", 4, false, true, false},
		{"one connection past the cap is refused", 5, false, true, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			sum, err := summarize(capped(t, c.n, c.paths, c.conns))
			if (err != nil) != c.refused || !c.refused && len(sum.Endpoints) == 0 {
				t.Errorf("summary %v, error %v; want refused %v", sum != nil, err, c.refused)
			}
		})
	}
}

func TestSummaryCutShort(t *testing.T) {
	err := Summarize(Env{Stdout: fullDisk{}}, []string{capped(t, 1, false, false)})
	if exit.Code(err) != int(exit.Internal) {
		t.Errorf("a summary written to a full standard output exits %d, want %d", exit.Code(err), exit.Internal)
	}
}

// fullDisk is a standard output that takes no byte.
type fullDisk struct{}

func (fullDisk) Write([]byte) (int, error) { return 0, syscall.ENOSPC }

// patchedTrace writes a trace of one PATCH whose stored body sets Name and Tag.
func patchedTrace(t *testing.T) string {
	t.Helper()
	w, dir := testTrace(t, "c")
	b, err := w.Put("bodies/1.req", []byte(`{"Name":"n","Tag":"t"}`))
	testkit.Must(t, err)
	b.Type = "application/json"
	if err := w.Add(trace.Line{Seq: 1, T: 1, Label: "c", Conn: 1, Method: "PATCH", Path: "/redfish/v1/A",
		RawPath: "/redfish/v1/A", Auth: "none", ReqBody: &b, Status: trace.Status{Code: 200}}); err != nil {
		t.Fatal(err)
	}
	testkit.Must(t, w.Close())
	return dir
}

// resolves says whether path names members of doc, through objects and into any element of an array.
func resolves(doc any, path []string) bool {
	switch x := doc.(type) {
	case map[string]any:
		if len(path) == 0 {
			return false
		}
		v, ok := x[path[0]]
		return ok && (len(path) == 1 || resolves(v, path[1:]))
	case []any:
		return slices.ContainsFunc(x, func(e any) bool { return resolves(e, path) })
	}
	return false
}

// slashed says whether any member name in doc holds a slash.
func slashed(doc any) bool {
	switch x := doc.(type) {
	case map[string]any:
		for k, v := range x {
			if strings.Contains(k, "/") || slashed(v) {
				return true
			}
		}
	case []any:
		return slices.ContainsFunc(x, slashed)
	}
	return false
}

// Every property path read from a body names its members, sorted, each once, within the bounds; a body that is not
// JSON gives none.
func FuzzPropertyPaths(f *testing.F) {
	for _, seed := range []string{`{"Boot":{"BootSourceOverrideTarget":"Pxe","BootOrder":["Hdd","Pxe"]},"AssetTag":"t"}`,
		`{"IndicatorLED":"Lit"}`, `{"Members":[{"A":1},{"B":{"C":2}}]}`, `{"a/b":1}`, `[]`, `"x"`, `{`, `{"":{"":1}}`} {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		paths := propertyPaths(data)
		var doc any
		if json.Unmarshal(data, &doc) != nil {
			if len(paths) != 0 {
				t.Fatalf("%d paths from a body that is not JSON", len(paths))
			}
			return
		}
		if len(paths) > maxProperties || !slices.IsSorted(paths) || len(slices.Compact(slices.Clone(paths))) != len(paths) {
			t.Fatalf("paths %q are over the bound, unsorted or repeated", paths)
		}
		// A member name holding a slash cannot be told from two in a path, so such a body is held to its bounds only.
		if slashed(doc) {
			return
		}
		for _, p := range paths {
			if !resolves(doc, strings.Split(p, "/")) {
				t.Fatalf("path %q names no members of the body", p)
			}
		}
	})
}

// A sidecar the summary reads is the one its line records, by length and by hash, in a file with one name.
func TestSummarySidecar(t *testing.T) {
	for _, c := range []struct {
		name    string
		spoil   func(t *testing.T, dir string)
		refused bool
	}{
		{"a sidecar as recorded is read", func(*testing.T, string) {}, false},
		{"a sidecar of another length is refused", func(t *testing.T, dir string) {
			testkit.Must(t, os.WriteFile(filepath.Join(dir, "bodies", "1.req"), []byte(`{"Name":"n"}`), 0o600))
		}, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := patchedTrace(t)
			c.spoil(t, dir)
			sum, err := summarize(dir)
			if (err != nil) != c.refused || !c.refused && len(sum.Endpoints) != 1 {
				t.Errorf("summary %v, error %v; want refused %v", sum != nil, err, c.refused)
			}
		})
	}
}
