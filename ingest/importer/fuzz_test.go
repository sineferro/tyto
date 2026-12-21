// SPDX-License-Identifier: BSD-3-Clause

package importer_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/tyto/ingest/importer"
	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/internal/redfish"
	"github.com/sineferro/tyto/internal/wire"
	"github.com/sineferro/tyto/platform/answerer"
)

var fuzzLimits = importer.Limits{Bytes: 1 << 20, Records: 256, Body: 64 << 10, Headers: 64}

// vocabulary is every word a refusal may use: the refusals, and the places they name.
var vocabulary = strings.Join(append([]string{importer.ErrUnsanitized.Error(), importer.ErrVersion.Error(),
	importer.ErrLimit.Error(), importer.ErrMalformed.Error(), "capture.json", "requests.jsonl line", "links.jsonl line",
	"probes.jsonl line", "volatile.json", ", at request seq", ", at record index", ", the fault duplicate-name",
	", the fault invalid-text"}, causeWords()...), "\n")

func causeWords() []string {
	out := make([]string, len(causes))
	for i, c := range causes {
		out[i] = c.Error()
	}
	return out
}

// quotes says whether err holds a run of 12 bytes of input that the vocabulary does not.
func quotes(err error, input []byte) bool {
	msg := err.Error()
	for i := 0; i+12 <= len(input); i++ {
		w := string(input[i : i+12])
		if strings.Contains(msg, w) && !strings.Contains(vocabulary, w) {
			return true
		}
	}
	return false
}

func refusal(err error) bool {
	return errors.Is(err, importer.ErrVersion) || errors.Is(err, importer.ErrLimit) || errors.Is(err, importer.ErrMalformed)
}

// kept says whether a record survives the drop rules as a resource.
func kept(r importer.Record) bool {
	return r.Status/100 == 2 && !strings.Contains(r.Path, "#") &&
		!redfish.SessionChild(r.Path, root+"/SessionService/Sessions")
}

// snapshot is all a store holds, for comparing two imports.
type snapshot struct {
	Resources, Failures, Queries []importer.Resource
	Probes                       []importer.Probe
	Aliases                      map[string]string
	HostState                    map[string]string
	Key                          importer.Key
	Keyed                        bool
	Volatile                     any
	Report                       importer.Report
}

func snap(s *importer.Store, rep importer.Report, candidates []string) snapshot {
	if s == nil {
		return snapshot{Report: rep}
	}
	out := snapshot{Resources: s.Resources(), Failures: s.Failures(), Queries: s.Queries(), Probes: s.Probes(),
		HostState: s.HostState(),
		Aliases:   map[string]string{}, Report: rep}
	out.Key, out.Keyed = s.Key()
	if v, ok := s.Volatile(); ok {
		out.Volatile = v
	}
	for _, p := range candidates {
		for _, q := range []string{p, p + "/", strings.TrimSuffix(p, "/")} {
			if kept, ok := s.Alias(q); ok {
				out.Aliases[q] = kept
			}
		}
	}
	return out
}

// importedTwiceBy imports path twice with read and requires the two to agree in every part, refusals word for word.
func importedTwiceBy(t *testing.T, read importing, path string, opts importer.Options, candidates []string) (
	*importer.Store, importer.Report, error) {
	t.Helper()
	s, rep, err := read(path, opts)
	again, repAgain, errAgain := read(path, opts)
	if fmt.Sprint(err) != fmt.Sprint(errAgain) ||
		!reflect.DeepEqual(snap(s, rep, candidates), snap(again, repAgain, candidates)) {
		t.Fatalf("two imports differ: %v and %v", err, errAgain)
	}
	return s, rep, err
}

// FuzzImportRecords holds an import of any records: refused in the fixed words, or every record the drop rules keep
// stored with its status, headers and bytes for its path or its slash pair's, and no answer from nowhere; and two
// imports agree in every part.
func FuzzImportRecords(f *testing.F) {
	f.Add(uint8(2), root, uint16(200), "ETag", nativeTag, []byte(serviceRoot))
	f.Add(uint8(3), root+"/Systems/", uint16(200), "Pragma", "no-cache", []byte(`{"PowerState":"On"}`))
	f.Add(uint8(1), root+"/Gone", uint16(404), "X(Y)", "v", []byte(`<html></html>`))
	f.Add(uint8(4), root+"/Chassis/1#/Thermal", uint16(200), "X-Note", "a\x01b", []byte(`{"a":1,"a":2}`))
	f.Add(uint8(2), root+"/SessionService/Sessions/1", uint16(200), "Allow", "GET, GET", []byte(`{}`))
	f.Fuzz(func(t *testing.T, n uint8, path string, status uint16, name, value string, body []byte) {
		if len(path) > 256 || len(name) > 64 || len(value) > 64 || len(body) > 4<<10 {
			t.Skip()
		}
		recs := make([]importer.Record, 0, 8)
		for i := range min(int(n), 8) {
			// The first record is the service root, the rest take the fuzzed path under it, so one is always sound.
			p := path
			if i == 0 {
				p = root
			} else if i > 1 {
				p = fmt.Sprintf("%s/%d", path, i)
			}
			recs = append(recs, importer.Record{Path: p, Status: int(status), Body: body,
				Headers: []importer.Header{{Name: name, Value: value}}})
		}
		var candidates []string
		for _, r := range recs {
			candidates = append(candidates, r.Path)
		}
		opts := importer.Options{Family: markedFamily, Families: markedTable, Limits: fuzzLimits}
		read := func(string, importer.Options) (*importer.Store, importer.Report, error) {
			return importer.ImportRecords(recs, opts)
		}
		s, _, err := importedTwiceBy(t, read, "", opts, candidates)
		input := append([]byte(path+name+value), body...)
		if err != nil {
			if s != nil || !refusal(err) || quotes(err, input) {
				t.Fatalf("refused with %q, store %v", err, s != nil)
			}
			if !slices.ContainsFunc(recs, refusedRecord) {
				t.Fatalf("refused records the import takes: %v", err)
			}
			return
		}
		byKey := map[string][]importer.Record{}
		for _, r := range recs {
			byKey[keyOf(r.Path)] = append(byKey[keyOf(r.Path)], r)
		}
		for _, r := range append(s.Resources(), s.Failures()...) {
			found := false
			for _, x := range byKey[keyOf(r.Path)] {
				found = found || x.Status == r.Status && bytes.Equal(x.Body, r.Body) && slices.Equal(x.Headers, r.Headers)
			}
			if !found || strings.Contains(r.Path, "#") {
				t.Fatalf("%q: an answer the records do not hold", r.Path)
			}
		}
		for _, r := range recs {
			if kept(r) && len(byKey[keyOf(r.Path)]) == 1 && !strings.ContainsAny(r.Path, "?") && !redfish.SessionChild(r.Path,
				root+"/SessionService/Sessions") {
				if _, ok := find(s.Resources(), r.Path); !ok {
					if alias, ok := s.Alias(r.Path); !ok || alias == "" {
						t.Fatalf("%q, answered once, was not kept", r.Path)
					}
				}
			}
		}
	})
}

// FuzzImportCaptureDirectory holds an import of one crawled answer that the writer and the sanitizer took to its
// bytes: imported, and stored as the sanitized directory holds it.
func FuzzImportCaptureDirectory(f *testing.F) {
	f.Add(root+"/Systems/1", 200, "ETag", nativeTag, []byte(`{"PowerState":"On"}`))
	f.Add(root+"/Systems/RELAY_Board_0", 200, "Pragma", "no-cache", []byte(`{"a":1.0}`))
	f.Add(root+"/Gone", 404, "X-Extra", "x", []byte(`{"error":{"code":"Base.1.12.ResourceNotFound"}}`))
	f.Add(root+"/Chassis?$expand=.", 200, "Allow", "GET", []byte(`{}`))
	f.Add(root+"/Systems/2", 200, "X-Extra", "x", []byte(strings.Repeat("[", 40)+strings.Repeat("]", 40)))
	f.Add(root+"/Systems/3", 200, "ETag", nativeTag, []byte(`{"A":{"K":1,"K":2}}`))
	f.Add(root+"/Systems/4", 200, "ETag", nativeTag, []byte("{\"A\":\"\xff\"}"))
	control := crawlOf(f, "", markedFamily, native(root, serviceRoot))
	f.Fuzz(func(t *testing.T, url string, status int, name, value string, body []byte) {
		soundControl(t, control)
		if status < 100 || status > 999 || len(body) > 1<<16 || len(name)+len(value) > 4<<10 || keyOf(url) == root {
			return
		}
		r := rec{url, status, []answerer.Header{{Name: name, Value: value}, {Name: "Content-Type", Value: jsonCharset}},
			string(body)}
		dir, ok := tryCapture(t, crawlSpec("", markedFamily, native(root, serviceRoot), r))
		if !ok {
			return // input the writer or the sanitizer refuses
		}
		if redfish.Refused(body) || !wire.Writable(name, value) {
			// A body or a header no kept answer holds is never read, so it may import.
			if _, _, err := importer.Import(dir, importer.Options{Limits: fuzzLimits}); err != nil &&
				!errors.Is(err, importer.ErrMalformed) {
				t.Fatalf("a body the strict decode refuses, or a header no writer writes, was refused as %v", err)
			}
			return
		}
		s, _, err := importedTwiceBy(t, importer.Import, dir, importer.Options{Limits: fuzzLimits}, []string{url})
		if err != nil {
			t.Fatalf("a directory the writer and the sanitizer took was refused: %v", err)
		}
		if _, ok := s.Resource(root); !ok {
			t.Fatal("the service root was not kept")
		}
		plain := !strings.ContainsAny(url, "?#") && !strings.HasSuffix(url, "/") &&
			!strings.HasPrefix(url, root+"/SessionService/Sessions/")
		if !plain {
			return
		}
		d, err := capdir.OpenCapture(dir, capdir.DefaultTotal)
		if err != nil {
			t.Fatal(err)
		}
		defer d.Close()
		want, err := d.Body(d.Requests[1])
		if err != nil {
			t.Fatal(err)
		}
		list := s.Failures()
		if status/100 == 2 {
			list = s.Resources()
		}
		got, ok := find(list, d.Requests[1].URL)
		if !ok || got.Status != status || !bytes.Equal(got.Body, want) {
			t.Fatalf("%q: %d %q (found %v), want the answer as the directory holds it", url, got.Status, got.Body, ok)
		}
	})
}

// soundControl requires the sound directory dir to import with its service root, so no seed passes on an importer
// that refuses everything or keeps nothing.
func soundControl(t *testing.T, dir string) {
	t.Helper()
	if s, _, err := importer.Import(dir, importer.Options{Limits: fuzzLimits}); err != nil || s == nil {
		t.Fatalf("the sound directory was refused: %v", err)
	} else if _, ok := s.Resource(root); !ok {
		t.Fatal("the sound directory kept no service root")
	}
}

// FuzzCaptureDirectoryFiles damages one file of a sound directory: the import is refused in the fixed words or
// imports, the same way twice, and never panics.
func FuzzCaptureDirectoryFiles(f *testing.F) {
	sound := captureDir(f, probeSpec())
	files := []string{"capture.json", "requests.jsonl", "links.jsonl", "probes.jsonl", "volatile.json", "bodies/1.json",
		"bodies/4.json"}
	for i := range files {
		f.Add(uint8(i), uint32(0), []byte(`{"`+canary+`":null}`), false)
		f.Add(uint8(i), uint32(5), []byte("\x00\xff"), true)
	}
	f.Fuzz(func(t *testing.T, which uint8, at uint32, data []byte, cut bool) {
		soundControl(t, sound)
		if len(data) > 1<<12 {
			return
		}
		dir := filepath.Join(t.TempDir(), "capture")
		if err := os.CopyFS(dir, os.DirFS(sound)); err != nil {
			t.Fatal(err)
		}
		name := filepath.Join(dir, files[int(which)%len(files)])
		old, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		i := int(at) % (len(old) + 1)
		out := append(append(slices.Clone(old[:i]), data...), old[min(len(old), i+len(data)):]...)
		if cut {
			out = append(slices.Clone(old[:i]), data...)
		}
		if err := os.WriteFile(name, out, 0o600); err != nil {
			t.Fatal(err)
		}
		s, _, err := importedTwiceBy(t, importer.Import, dir, importer.Options{Limits: fuzzLimits},
			[]string{root, chassis, ports})
		if err != nil && (s != nil || !refusal(err) && !errors.Is(err, importer.ErrUnsanitized) || quotes(err, data)) {
			t.Fatalf("refused with %q, store %v", err, s != nil)
		}
		if err == nil && bytes.Equal(out, old) {
			if _, ok := s.Resource(root); !ok {
				t.Fatal("the unchanged directory kept no service root")
			}
		}
		if err == nil && s == nil {
			t.Fatal("no store and no error")
		}
	})
}

var (
	relayShape = regexp.MustCompile(`^SAT-(L[0-9]{1,63})$`)
	modelShape = regexp.MustCompile(`^[A-Z0-9]+(?: ?-[A-Z0-9]+)*$`)
	boardShape = regexp.MustCompile(`^[A-Z0-9]+(?:-[A-Z0-9]+)*$`)
	imageShape = regexp.MustCompile(`^fw-([a-z0-9]+(?:-[a-z0-9]+)*)-([A-Z]{3})-([0-9]+(?:\.[0-9]+)+)(?:\+[a-z0-9]*)?\.img$`)
)

// FuzzPlatformKey holds the key to its token shapes: derived exactly when all three bodies give a part in shape, each
// part as given, and no warning showing a part out of shape; and the relayed controller's level exactly when its member
// is in shape.
func FuzzPlatformKey(f *testing.F) {
	f.Add(model, board, imageName, label, "SAT-L2")
	f.Add("MOD -K9-RX", "BRD-X99-PB", "fw-kestrel-2b-OEM-5.0.2+b7.img", "MOD-K9-RX", "SAT-x")
	f.Add("MOD-K7<"+canary+">", board, imageName, label, "SAT-L"+strings.Repeat("9", 64))
	f.Add(model, board, "fw-"+canary+".img", "lab\x1b"+canary, "SAT-L1\n")
	f.Add(model, "", imageName, "", "")
	f.Fuzz(func(t *testing.T, systemModel, chassisModel, imageName, opLabel, relayVersion string) {
		q := func(s string) string {
			b, _ := json.Marshal(s)
			return string(b)
		}
		tree := append(keyed(q(systemModel), q(chassisModel), q(imageName)),
			relayed(relayMgr, `{"Id": "Board_0", "FirmwareVersion": `+q(relayVersion)+`}`))
		s, rep, err := importer.ImportRecords(recordsFrom(tree),
			importer.Options{Family: markedFamily, Families: markedTable, Label: opLabel})
		if err != nil {
			t.Fatalf("a dump of three JSON bodies was refused: %v", err)
		}
		if _, again, _ := importer.ImportRecords(recordsFrom(tree),
			importer.Options{Family: markedFamily, Families: markedTable, Label: opLabel}); !reflect.DeepEqual(rep, again) {
			t.Fatalf("two imports reported %+v and %+v", rep, again)
		}
		m := imageShape.FindStringSubmatch(imageName)
		inShape := len(systemModel) <= 64 && modelShape.MatchString(systemModel) && len(chassisModel) <= 64 &&
			boardShape.MatchString(chassisModel) && len(imageName) <= 255 && m != nil && len(m[1]) <= 64 && len(m[3]) <= 64
		k, ok := s.Key()
		if ok != inShape {
			t.Fatalf("derived %v from parts in shape %v", ok, inShape)
		}
		if ok && k != (importer.Key{Model: systemModel, Board: chassisModel, Line: m[1], Channel: m[2], Version: m[3]}) {
			t.Fatalf("key %+v from %q, %q, %q", k, systemModel, chassisModel, imageName)
		}
		if !ok && len(rep.Warnings) == 0 {
			t.Fatal("no key and no warning")
		}
		img, relayOK := s.RelayImage(string(relayCtl))
		if r := relayShape.FindStringSubmatch(relayVersion); relayOK != (r != nil) ||
			relayOK && img != (importer.Image{Version: r[1]}) {
			t.Fatalf("relay image %+v, %v from %q", img, relayOK, relayVersion)
		}
		// A part out of shape never shows: changing it changes no warning.
		shown := func(parts [4]string) []string {
			tree := keyed(q(parts[0]), q(parts[1]), q(parts[2]))
			_, rep, err := importer.ImportRecords(recordsFrom(tree),
				importer.Options{Family: markedFamily, Families: markedTable, Label: parts[3]})
			if err != nil {
				return nil
			}
			var out []string
			for _, w := range rep.Warnings {
				out = append(out, w.String())
			}
			return out
		}
		given := [4]string{systemModel, chassisModel, imageName, opLabel}
		base := shown(given)
		for i, part := range given {
			if part == "" || modelShape.MatchString(part) || imageShape.MatchString(part) {
				continue
			}
			changed := given
			changed[i] = part + "<" + canary
			if got := shown(changed); !slices.Equal(got, base) {
				t.Fatalf("warnings %q became %q when part %d, out of shape, changed", base, got, i)
			}
		}
	})
}

// refusedRecord says whether a record holds what the import refuses: a header no response writer writes, or a body
// the strict decode refuses.
func refusedRecord(r importer.Record) bool {
	return redfish.Refused(r.Body) ||
		slices.ContainsFunc(r.Headers, func(h importer.Header) bool { return !wire.Writable(h.Name, h.Value) })
}

// depth is how deeply the containers of a JSON text nest, strings aside.
func depth(data []byte) int {
	most, n, in, escaped := 0, 0, false, false
	for _, c := range data {
		switch {
		case escaped:
			escaped = false
		case in && c == '\\':
			escaped = true
		case c == '"':
			in = !in
		case !in && (c == '[' || c == '{'):
			n++
			most = max(most, n)
		case !in && (c == ']' || c == '}'):
			n--
		}
	}
	return most
}
