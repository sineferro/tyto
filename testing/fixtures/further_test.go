// SPDX-License-Identifier: BSD-3-Clause

package fixtures_test

import (
	"bytes"
	"crypto/tls"
	"encoding/json"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/testing/fixtures"
	"github.com/sineferro/tyto/testing/stubbmc"
)

// ipmiFiles are the IPMI dump's files, in output order.
var ipmiFiles = []string{"fru", "sdr", "sel", "lan-print", "mc-info", "mc-guid"}

var (
	keyedLine = regexp.MustCompile(`^[^:]*\S[^:]*:.*$`)
	sdrLine   = regexp.MustCompile(`^[^|]*\S[^|]*\|[^|]+\|[^|]+$`)
	selLine   = regexp.MustCompile(`^\s*[0-9a-fA-F]+ \|[^|]+\|[^|]+\|[^|]+\|.*$`)
)

// layoutFile is one resource of a mockup layout: its path under /redfish/v1 and its file.
type layoutFile struct{ path, file string }

// layoutResources lists a mockup layout's resource files, sorted by resource path; other files are left out.
func layoutResources(t *testing.T, dir string) []layoutFile {
	t.Helper()
	var out []layoutFile
	for rel := range filesUnder(t, dir) {
		switch {
		case rel == "$metadata/index.xml":
			out = append(out, layoutFile{"/redfish/v1/$metadata", rel})
		case rel == "index.json":
			out = append(out, layoutFile{"/redfish/v1", rel})
		case strings.HasSuffix(rel, "/index.json"):
			out = append(out, layoutFile{"/redfish/v1/" + strings.TrimSuffix(rel, "/index.json"), rel})
		}
	}
	slices.SortFunc(out, func(a, b layoutFile) int { return strings.Compare(a.path, b.path) })
	return out
}

// heldInIPMI is heldIn for the IPMI dumps.
func heldInIPMI(t *testing.T, out string) []held {
	t.Helper()
	var all []held
	for _, name := range ipmiFiles {
		data, err := os.ReadFile(filepath.Join(out, name))
		if err != nil {
			t.Fatal(err)
		}
		all = append(all, heldInText(data, name)...)
	}
	return all
}

// privateTree requires dir and every directory under it 0700, every file 0600, and no marker anywhere.
func privateTree(t *testing.T, dir string) {
	t.Helper()
	err := filepath.WalkDir(dir, func(p string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := e.Info()
		if err != nil {
			return err
		}
		want := fs.FileMode(0o600)
		if e.IsDir() {
			want = 0o700
		}
		if info.Mode().Perm() != want {
			t.Errorf("%s is %v, want %v", p, info.Mode().Perm(), want)
		}
		if e.Name() == "UNSANITIZED" {
			t.Errorf("%s: a form other than a capture directory carries the marker", p)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// fieldOf is the value of the first "name : value" line of an ipmitool text layout.
func fieldOf(text, name string) (string, bool) {
	for l := range strings.Lines(text) {
		if k, v, ok := strings.Cut(l, ":"); ok && strings.TrimSpace(k) == name {
			return strings.TrimSpace(v), true
		}
	}
	return "", false
}

// servedAsTree serves dir with the stub and holds that a walk of every @odata.id from the root, then a fetch of
// every resource no link reaches, answers 200 with each resource file's bytes.
func servedAsTree(t *testing.T, dir string) {
	t.Helper()
	tree, err := filepath.Abs(dir)
	if err != nil {
		t.Fatal(err)
	}
	s := stubbmc.New(&stubbmc.Script{Tree: tree, Auth: &stubbmc.Auth{User: "admin", Password: "fake-pass"}},
		clock.NewDriven(now))
	if err := s.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}}
	files := map[string]string{}
	for _, r := range layoutResources(t, dir) {
		files[r.path] = r.file
	}
	fetch := func(p string) []byte {
		t.Helper()
		req, err := http.NewRequest(http.MethodGet, "https://"+s.Addr()+p, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.SetBasicAuth("admin", "fake-pass")
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		want, err := os.ReadFile(filepath.Join(dir, files[p]))
		if resp.StatusCode != 200 || err != nil || !bytes.Equal(body, want) {
			t.Errorf("GET %s: %d with %d bytes; want 200 with its file's (%v)", p, resp.StatusCode, len(body), err)
		}
		return body
	}
	seen := map[string]bool{}
	for queue := []string{"/redfish/v1"}; len(queue) > 0; queue = queue[1:] {
		p := queue[0]
		if seen[p] {
			continue
		}
		seen[p] = true
		var doc any
		if err := json.Unmarshal(fetch(p), &doc); err != nil {
			t.Fatalf("%s: not JSON: %v", p, err)
		}
		queue = append(queue, odataIDs(doc)...)
	}
	if len(seen) < 100 {
		t.Fatalf("the walk reached %d resources", len(seen))
	}
	for p := range files {
		if !seen[p] {
			fetch(p)
		}
	}
}

// odataIDs are the tree paths a document links by @odata.id, fragments and trailing slashes dropped.
func odataIDs(doc any) []string {
	var out []string
	var visit func(any)
	visit = func(v any) {
		switch x := v.(type) {
		case map[string]any:
			for k, val := range x {
				if s, ok := val.(string); ok && k == "@odata.id" {
					s, _, _ = strings.Cut(s, "#")
					if strings.HasPrefix(s, "/redfish/v1") {
						out = append(out, strings.TrimSuffix(s, "/"))
					}
					continue
				}
				visit(val)
			}
		case []any:
			for _, e := range x {
				visit(e)
			}
		}
	}
	visit(doc)
	slices.Sort(out)
	return out
}

func TestFurtherForms(t *testing.T) {
	t.Run("T-STUB-218", func(t *testing.T) {
		plant := fixtures.Default()
		out, m := plantedBuild(t, fixtures.IPMIDumps, plant)
		all := filesUnder(t, out)
		if got, want := slices.Sorted(maps.Keys(all)), slices.Sorted(slices.Values(ipmiFiles)); !slices.Equal(got, want) {
			t.Fatalf("the dump holds %q, want %q", got, want)
		}
		privateTree(t, out)
		for name, data := range all {
			shape := keyedLine
			switch name {
			case "sdr":
				shape = sdrLine
			case "sel":
				shape = selLine
			}
			lines := 0
			for l := range strings.Lines(string(data)) {
				if l = strings.TrimRight(l, "\n"); strings.TrimSpace(l) == "" {
					continue
				}
				lines++
				if !shape.MatchString(l) {
					t.Errorf("%s: %q is not in ipmitool's layout", name, l)
				}
			}
			if lines == 0 {
				t.Errorf("%s holds no line", name)
			}
		}
		for _, f := range []struct{ file, name, want string }{
			{"fru", "Product Serial", "S-PLANTED-0001"},
			{"fru", "Board Serial", "S-PLANTED-0001"},
			{"fru", "Chassis Serial", "S-PLANTED-0001"},
			{"fru", "Chassis Extra", "rack S-PLANTED-0001"},
			{"fru", "Board Extra", "S-PLANTED-0001"},
			{"lan-print", "SNMP Community String", "planted-community"},
			{"lan-print", "MAC Address", "02:00:00:a1:b2:c3"},
			{"lan-print", "IP Address", "203.0.113.17"},
			{"lan-print", "Default Gateway IP", "203.0.113.254"},
			{"mc-guid", "System GUID", "5f1a6c3e-9b2d-4e7f-8a01-c2d3e4f5a6b7"},
		} {
			if got, ok := fieldOf(string(all[f.file]), f.name); !ok || got != f.want {
				t.Errorf("%s %s is %q (%v), want %q", f.file, f.name, got, ok, f.want)
			}
		}
		if !slices.ContainsFunc(strings.Split(string(all["sel"]), "\n"), func(l string) bool {
			return strings.Contains(l, "PLANTEDSESSION01") && strings.Contains(l, "planted-operator") &&
				strings.Contains(l, "203.0.113.17")
		}) {
			t.Error("no sel line holds the login's session, user and address")
		}
		var messages []string
		dir, _ := plantedBuild(t, fixtures.CaptureDir, plant)
		d, err := capdir.OpenCapture(dir, capdir.DefaultTotal)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { d.Close() })
		for _, r := range d.Requests {
			if r.Status != 200 || r.Body == nil {
				continue
			}
			body, err := d.Body(r)
			if err != nil {
				t.Fatal(err)
			}
			var doc struct {
				Type    string `json:"@odata.type"`
				Message string
			}
			if json.Unmarshal(body, &doc) == nil && doc.Type[strings.LastIndex(doc.Type, ".")+1:] == "LogEntry" {
				messages = append(messages, doc.Message)
			}
		}
		sel := strings.Split(strings.TrimSuffix(string(all["sel"]), "\n"), "\n")
		if len(messages) < 2 || len(sel) != len(messages) {
			t.Errorf("the sel holds %d lines, the planted tree %d log entries; want one line each", len(sel), len(messages))
		}
		for _, msg := range messages {
			if !slices.ContainsFunc(sel, func(l string) bool { return strings.Contains(l, msg) }) {
				t.Errorf("no sel line holds the log entry %q", msg)
			}
		}
		checkEntries(t, fixtures.IPMIDumps, m)
		checkManifest(t, fixtures.IPMIDumps, out, m)
		for _, v := range []string{"S-PLANTED-0001", "5f1a6c3e-9b2d-4e7f-8a01-c2d3e4f5a6b7", "02:00:00:A1:B2:C3", "203.0.113.17",
			"203.0.113.254", "PLANTEDSESSION01", "planted-operator"} {
			if i := slices.IndexFunc(m, func(e fixtures.Entry) bool { return e.Value == v }); i < 0 || len(m[i].Positions) == 0 {
				t.Errorf("%s has no position in the dump", v)
			}
		}
		if !reflect.DeepEqual(plant, fixtures.Default()) {
			t.Error("Build changed the plant set it was given")
		}
	})
}
