// SPDX-License-Identifier: BSD-3-Clause

package admission_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sineferro/roost/format/marker"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/tyto/admission"
	"github.com/sineferro/tyto/ingest/importer"
	"github.com/sineferro/tyto/testing/admitted"
)

const (
	stageSet = "platforms/stage/controllers/bmc/L1.yaml"
	capName  = "stagecap"
)

// heldRoost is tyto's own roost with the stage tree's capture taken from a sanitized capture of the roost, which is the
// crawl of the stage machine, and the machine itself gone: a tree with a set that names a capture names no machine.
func heldRoost(t *testing.T, more ...machines.Change) string {
	t.Helper()
	changes := []machines.Change{machines.Captured("stage", capName, "plain"),
		machines.Replace(stageSet, "captures: [{machine: stage}]", "captures: [{sanitized: "+capName+"}]"),
		machines.Remove("machines/stage.yaml")}
	return machines.Crafted(t, append(changes, more...)...)
}

// resolveBounded resolves req as a start of the roost at dir, failing the test if the read waits.
func resolveBounded(t *testing.T, dir string, req admission.Request) (res *admission.Resolved, err error) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		res, err = admitted.Resolved(dir, req)
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("Resolve waits")
	}
	return res, err
}

func TestSanitizedCapture(t *testing.T) {
	t.Parallel()
	t.Run("T-MODEL-241", func(t *testing.T) {
		stage := admission.Request{Platform: "stage"}
		t.Run("a sanitized capture of the roost resolves to the store the importer makes of its directory", func(t *testing.T) {
			dir := heldRoost(t)
			table, err := admitted.Families(dir)
			if err != nil {
				t.Fatal(err)
			}
			want, rep, err := importer.Import(filepath.Join(dir, "captures", "sanitized", capName),
				importer.Options{Families: table})
			if err != nil {
				t.Fatal(err)
			}
			for name, req := range map[string]admission.Request{
				"named by the tree's reference": stage,
				"named by a start with no tree": {Capture: &admission.Capture{Sanitized: capName}},
				"named as the reference is":     {Platform: "stage", Capture: &admission.Capture{Sanitized: capName}},
			} {
				res, err := resolveBounded(t, dir, req)
				if err != nil {
					t.Fatalf("%s: Resolve = %v", name, err)
				}
				if got := res.Store(); !reflect.DeepEqual(got.Resources(), want.Resources()) || got.Family() != "plain" ||
					len(want.Resources()) == 0 || !res.Taken().Equal(rep.Taken) {
					t.Errorf("%s: %d resources of family %q, taken %v; the importer's %d, taken %v", name,
						len(got.Resources()), got.Family(), res.Taken(), len(want.Resources()), rep.Taken)
				}
			}
		})
		for _, c := range []struct {
			name  string
			place func(t *testing.T, dir string)
			req   admission.Request
		}{
			{"a capture the roost lacks", func(t *testing.T, dir string) {
				testkitMust(t, os.RemoveAll(filepath.Join(dir, "captures", "sanitized", capName)))
			}, stage},
			{"a roost with no captures at all", func(t *testing.T, dir string) {
				testkitMust(t, os.RemoveAll(filepath.Join(dir, "captures")))
			}, stage},
			{"a name that is not an id", nil, admission.Request{Capture: &admission.Capture{Sanitized: "../" + capName}}},
			{"a name of dots", nil, admission.Request{Capture: &admission.Capture{Sanitized: ".."}}},
			{"a name that is a link to the capture", func(t *testing.T, dir string) {
				in := filepath.Join(dir, "captures", "sanitized")
				testkitMust(t, os.Symlink(filepath.Join(in, capName), filepath.Join(in, "link")))
			}, admission.Request{Capture: &admission.Capture{Sanitized: "link"}}},
			{"a sanitized directory that is a link out of the roost", func(t *testing.T, dir string) {
				in, out := filepath.Join(dir, "captures", "sanitized"), filepath.Join(t.TempDir(), "sanitized")
				testkitMust(t, os.Rename(in, out))
				testkitMust(t, os.Symlink(out, in))
			}, stage},
			{"a captures directory that is a link out of the roost", func(t *testing.T, dir string) {
				in, out := filepath.Join(dir, "captures"), filepath.Join(t.TempDir(), "captures")
				testkitMust(t, os.Rename(in, out))
				testkitMust(t, os.Symlink(out, in))
			}, stage},
			{"a capture that carries the marker", func(t *testing.T, dir string) {
				line := `{"unsanitized": 1, "tool": "tyto capture", "format": 1, "created": "2026-11-26T16:33:10Z"}` + "\n"
				at := filepath.Join(dir, "captures", "sanitized", capName, marker.Name)
				testkitMust(t, os.WriteFile(at, []byte(line), 0o600))
			}, stage},
			{"a FIFO in the capture's place", func(t *testing.T, dir string) {
				at := filepath.Join(dir, "captures", "sanitized", capName)
				testkitMust(t, os.RemoveAll(at))
				testkitMust(t, syscall.Mkfifo(at, 0o600))
			}, stage},
			{"a machine and a sanitized capture", nil, admission.Request{Capture: &admission.Capture{Machine: "stage",
				Sanitized: capName}}},
			{"a directory and a sanitized capture", nil, admission.Request{Capture: &admission.Capture{Dir: "x",
				Sanitized: capName}}},
			{"switches on a sanitized capture", nil, admission.Request{Capture: &admission.Capture{Sanitized: capName,
				On: []string{"x"}}}},
		} {
			t.Run(c.name+" is refused as a capture, naming the set that holds the reference", func(t *testing.T) {
				dir := heldRoost(t)
				if c.place != nil {
					c.place(t, dir)
				}
				res, err := resolveBounded(t, dir, c.req)
				var ref *admission.Refusal
				if !errors.As(err, &ref) || ref.Kind != admission.KindCapture || res != nil {
					t.Fatalf("Resolve = %v, %v; want a refusal of the capture", res, err)
				}
				if c.req.Capture == nil && ref.Where != stageSet {
					t.Errorf("the refusal names %q, want the set %q", ref.Where, stageSet)
				}
				if strings.Contains(err.Error(), dir) || strings.Contains(err.Error(), capName) {
					t.Errorf("the refusal quotes a path or a name: %q", err)
				}
			})
		}
	})
}

func testkitMust(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// grow adds to the sanitized capture name of the roost at dir a read of target answered 200 with text as its JSON body,
// after its last line: target a path with its slash form kept, as a BMC's link may give it.
func grow(t *testing.T, dir, name, target, text string) {
	t.Helper()
	at := filepath.Join(dir, "captures", "sanitized", name)
	raw, err := os.ReadFile(filepath.Join(at, "requests.jsonl"))
	testkitMust(t, err)
	var last map[string]any
	seq := 0.0
	for line := range strings.Lines(string(raw)) {
		var r map[string]any
		testkitMust(t, json.Unmarshal([]byte(line), &r))
		seq = max(seq, r["seq"].(float64))
		if r["method"] == "GET" && r["status"] == 200.0 && r["body"] != nil {
			last = r
		}
	}
	u, err := url.Parse(last["url"].(string))
	testkitMust(t, err)
	u.Path, u.RawPath, u.RawQuery = target, "", ""
	file := filepath.Join(filepath.Dir(last["body"].(map[string]any)["file"].(string)), "grown.json")
	sum := sha256.Sum256([]byte(text))
	last["seq"], last["url"] = seq+1, u.String()
	last["body"] = map[string]any{"file": file, "len": len(text), "sha256": hex.EncodeToString(sum[:])}
	last["respHeaders"] = [][2]string{{"Content-Type", "application/json"}, {"Content-Length", strconv.Itoa(len(text))}}
	line, err := json.Marshal(last)
	testkitMust(t, err)
	testkitMust(t, os.WriteFile(filepath.Join(at, file), []byte(text), 0o600))
	testkitMust(t, os.WriteFile(filepath.Join(at, "requests.jsonl"), append(raw, append(line, '\n')...), 0o600))
}

// A declared defect's path is a path a machine may hold, with one query at most, though the capture holds the bytes at
// a path in another form.
func TestSanitizedDefectPath(t *testing.T) {
	t.Parallel()
	const dup = `{"Name":"first","Name":"second"}`
	declared := func(path string) machines.Change {
		return machines.Replace(stageSet, "captures: [{sanitized: "+capName+"}]",
			"captures: [{sanitized: "+capName+", defects: [{path: \""+path+"\", breaks: duplicate-name}]}]")
	}
	for _, c := range []struct {
		name, held, declared string
		taken                bool
	}{
		{"a defect at a path in its plain form is taken", "/redfish/v1/Oem/Dup", "/redfish/v1/Oem/Dup", true},
		{"a defect at a path with a trailing slash is refused", "/redfish/v1/Oem/Dup/", "/redfish/v1/Oem/Dup/", false},
		{"a defect at a path with an empty segment is refused", "/redfish/v1//Oem/Dup", "/redfish/v1//Oem/Dup", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := heldRoost(t, declared(c.declared))
			grow(t, dir, capName, c.held, dup)
			res, err := resolveBounded(t, dir, admission.Request{Platform: "stage"})
			var ref *admission.Refusal
			switch {
			case c.taken && err != nil:
				t.Errorf("Resolve = %v, want it taken", err)
			case !c.taken && (!errors.As(err, &ref) || ref.Kind != admission.KindCapture || ref.Where != stageSet ||
				res != nil || errors.Is(err, importer.ErrDefect)):
				t.Errorf("Resolve = %v (resolved %v), want the declaration refused unread at %s", err, res != nil, stageSet)
			}
		})
	}
}

// Requests that share a budget are each charged what was read of their capture, whether it was then served or refused.
func TestSanitizedRoom(t *testing.T) {
	t.Parallel()
	const room = int64(1 << 30)
	left := func(t *testing.T, place func(at string)) (int64, error) {
		dir, room := heldRoost(t), room
		place(filepath.Join(dir, "captures", "sanitized", capName))
		_, err := resolveBounded(t, dir, admission.Request{Capture: &admission.Capture{Sanitized: capName}, Room: &room})
		return room, err
	}
	rest, err := left(t, func(string) {})
	whole := room - rest
	if err != nil || whole <= 0 {
		t.Fatalf("a capture served costs %d, %v", whole, err)
	}
	after := func(name, more string) func(string) {
		return func(at string) {
			f, err := os.OpenFile(filepath.Join(at, name), os.O_WRONLY|os.O_APPEND, 0)
			testkitMust(t, err)
			_, err = f.WriteString(more)
			testkitMust(t, errors.Join(err, f.Close()))
		}
	}
	for _, c := range []struct {
		name  string
		place func(at string)
		least int64
		most  int64
	}{
		{"a capture that is not there costs nothing", func(at string) { testkitMust(t, os.RemoveAll(at)) }, 0, 0},
		{"one whose files do not read costs their size", after("requests.jsonl", strings.Repeat("x", 32<<10)+"\n"), 32 << 10,
			32<<10 + 1 + whole},
		{"one whose first file does not read costs it too", after("capture.json", strings.Repeat("x", 1<<10)), 1 << 10,
			1<<10 + whole},
		{"one whose body is not as recorded costs what was read until then", func(at string) {
			bodies, err := filepath.Glob(filepath.Join(at, "bodies", "*"))
			testkitMust(t, err)
			for _, b := range bodies {
				testkitMust(t, os.WriteFile(b, nil, 0o600))
			}
		}, 1, whole},
	} {
		t.Run(c.name, func(t *testing.T) {
			rest, err := left(t, c.place)
			if cost := room - rest; err == nil || cost < c.least || cost > c.most {
				t.Errorf("Resolve = %v at a cost of %d, want a refusal at %d to %d", err, cost, c.least, c.most)
			}
		})
	}
}

// A start reads who answered each resource without a copy of the capture: a body adds what reading it from its file takes
// and no more of its size.
func TestResolveCopiesNoBody(t *testing.T) {
	const size = 16 << 20
	dir := heldRoost(t)
	spent := func() uint64 {
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		if _, err := resolveBounded(t, dir, admission.Request{Platform: "stage"}); err != nil {
			t.Fatal(err)
		}
		runtime.ReadMemStats(&after)
		return after.TotalAlloc - before.TotalAlloc
	}
	bare := spent()
	grow(t, dir, capName, "/redfish/v1/Oem/Large", `{"Name":"`+strings.Repeat("x", size)+`"}`)
	if with := spent(); with > bare+3*size/2 {
		t.Errorf("a start allocates %d MiB more for a body of %d MiB", (with-bare)>>20, size>>20)
	}
}
