// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/internal/identity"
	"github.com/sineferro/tyto/internal/version"
	"github.com/sineferro/tyto/testing/fixtures"
)

const (
	identityMapFile = "identity-map.jsonl"
	plantedSecret   = "Planted-Secret-77"
)

type mapHeader struct {
	IdentityMap int    `json:"identityMap"`
	KeyID       string `json:"keyId"`
	Sanitizer   string `json:"sanitizer"`
	Created     string `json:"created"`
}

// mapLine is one original's line: beside its pseudonym, what the pseudonym was drawn from, and whether the original
// is a word, swept only at its classed places.
type mapLine struct {
	Class     string `json:"class"`
	Original  string `json:"original"`
	Pseudonym string `json:"pseudonym"`
	Shaped    bool   `json:"shaped,omitempty"`
	Prefix    string `json:"prefix,omitempty"`
	Domain    bool   `json:"domain,omitempty"`
	Number    bool   `json:"number,omitempty"`
	Word      bool   `json:"word,omitempty"`
	Shape     string `json:"shape,omitempty"`
}

// lineFor is the map's one line of class and original; it fails unless there is exactly one.
func lineFor(t *testing.T, lines []mapLine, class, original string) mapLine {
	t.Helper()
	var got []mapLine
	for _, l := range lines {
		// A MAC is one original in every case, the map holding the notation the run met first; its pseudonym takes
		// the case asked for, as the sweep writes it in each place.
		if l.Class == class && (l.Original == original || class == "mac" && strings.EqualFold(l.Original, original)) {
			if l.Original != original && original == strings.ToUpper(original) {
				l.Original, l.Pseudonym = original, strings.ToUpper(l.Pseudonym)
			}
			got = append(got, l)
		}
	}
	if len(got) != 1 {
		t.Fatalf("%d map lines of %s %q, want one", len(got), class, original)
	}
	return got[0]
}

// identityMapOf reads an identity map's file strictly: its header, then one line per original.
func identityMapOf(t *testing.T, dir string) (mapHeader, []mapLine) {
	t.Helper()
	lines := strings.Split(strings.TrimSuffix(string(readFile(t, filepath.Join(dir, identityMapFile))), "\n"), "\n")
	strict := func(line string, v any) {
		t.Helper()
		dec := json.NewDecoder(strings.NewReader(line))
		dec.DisallowUnknownFields()
		if err := dec.Decode(v); err != nil {
			t.Fatalf("map line %q: %v", line, err)
		}
	}
	var h mapHeader
	strict(lines[0], &h)
	var out []mapLine
	for _, l := range lines[1:] {
		var m mapLine
		strict(l, &m)
		out = append(out, m)
	}
	return h, out
}

// mapsUnder lists every identity map file under root.
func mapsUnder(t *testing.T, root string) []string {
	t.Helper()
	var out []string
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err == nil && d.Name() == identityMapFile {
			out = append(out, p)
		}
		return err
	})
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	return out
}

func wantKeyID(key []byte) string {
	h := hmac.New(sha256.New, key)
	h.Write([]byte("tyto-key-id"))
	return hex.EncodeToString(h.Sum(nil))
}

func TestIdentityMap(t *testing.T) {
	t.Run("T-SAN-023", func(t *testing.T) {
		p := planted()
		p.Edits = append(p.Edits, fixtures.Set{Path: "/redfish/v1/AccountService/Accounts/1", Pointer: "/Password",
			JSON: `"` + plantedSecret + `"`})
		in, inM := buildSlim(t, p)

		t.Run("--emit-map writes the map outside the output, at rest, and is refused inside it", func(t *testing.T) {
			work := t.TempDir()
			t.Chdir(work)
			mapDir := filepath.Join(t.TempDir(), "map")
			out, _ := sanitized(t, in, testKey, "--keep-logs", "--emit-map", mapDir)
			if info, err := os.Lstat(mapDir); err != nil || !info.IsDir() || info.Mode().Perm() != 0o700 {
				t.Fatalf("the map directory is missing or not 0700: %v", err)
			}
			names := files(t, mapDir)
			if len(names) != 2 || names["UNSANITIZED"] == nil || names[identityMapFile] == nil {
				t.Errorf("the map directory holds %d files, want the marker and the map", len(names))
			}
			for name := range names {
				if info, err := os.Lstat(filepath.Join(mapDir, name)); err != nil || info.Mode().Perm() != 0o600 {
					t.Errorf("%s is not 0600: %v", name, err)
				}
			}
			var marker struct {
				Unsanitized int    `json:"unsanitized"`
				Tool        string `json:"tool"`
			}
			if err := json.Unmarshal(names["UNSANITIZED"], &marker); err != nil || marker.Unsanitized != 1 ||
				!strings.HasPrefix(marker.Tool, "tyto sanitize") {
				t.Errorf("the map's marker is %q (%v)", names["UNSANITIZED"], err)
			}
			h, lines := identityMapOf(t, mapDir)
			if h.IdentityMap != 1 || h.KeyID != wantKeyID(testKey) || h.Sanitizer != version.String() {
				t.Errorf("the header is %+v; want version 1, keyId %s, sanitizer %s", h, wantKeyID(testKey), version.String())
			}
			if c, err := time.Parse(time.RFC3339, h.Created); err != nil || !strings.HasSuffix(h.Created, "Z") || c.IsZero() {
				t.Errorf("created %q is not a UTC time (%v)", h.Created, err)
			}
			seen := map[[2]string]bool{}
			for _, l := range lines {
				if seen[[2]string{l.Class, l.Original}] {
					t.Errorf("%s %q is listed twice", l.Class, l.Original)
				}
				seen[[2]string{l.Class, l.Original}] = true
				if l.Original == "" || l.Pseudonym == "" || l.Original == l.Pseudonym {
					t.Errorf("a line pairs %q with %q", l.Original, l.Pseudonym)
				}
			}
			din, dout := openCapture(t, in), openCapture(t, out)
			serial := serialOf(t, din, dout)
			for _, want := range []mapLine{
				{Class: "serial", Original: plantedSerial, Pseudonym: serial},
				{Class: "account", Original: "planted-operator"},
				{Class: "ip", Original: "203.0.113.17"},
				{Class: "name", Original: "bmc-planted.example", Pseudonym: strings.TrimPrefix(dout.Capture.Target, "https://")},
			} {
				if !slices.ContainsFunc(lines, func(l mapLine) bool {
					return l.Class == want.Class && l.Original == want.Original &&
						(want.Pseudonym == "" || l.Pseudonym == want.Pseudonym)
				}) {
					t.Errorf("no line maps %s %q to %q", want.Class, want.Original, want.Pseudonym)
				}
			}
			mapsEveryPosition(t, inM, din, dout, lines)
			data := bytes.ToLower(names[identityMapFile])
			for _, secret := range []string{plantedSecret, string(testKey), hex.EncodeToString(testKey)} {
				if bytes.Contains(data, []byte(strings.ToLower(secret))) {
					t.Errorf("the map holds the secret %q", secret)
				}
			}
			for _, root := range []string{out, work, filepath.Dir(out)} {
				if found := mapsUnder(t, root); len(found) > 0 {
					t.Errorf("a map was written outside the --emit-map directory: %q", found)
				}
			}
			inside := filepath.Join(t.TempDir(), "sanitized")
			refused(t, "--emit-map inside the output", "--in", in, "--out", inside, "--key", keyFile(t, testKey),
				"--emit-map", filepath.Join(inside, "map"))
		})

		t.Run("without --emit-map no map is written anywhere, and the output is the same", func(t *testing.T) {
			work := t.TempDir()
			t.Chdir(work)
			mapDir := filepath.Join(t.TempDir(), "map")
			with, _ := sanitized(t, in, testKey, "--emit-map", mapDir)
			if len(mapsUnder(t, mapDir)) != 1 {
				t.Fatal("--emit-map wrote no map")
			}
			out, _ := sanitized(t, in, testKey)
			for _, root := range []string{out, work, filepath.Dir(out), filepath.Dir(in)} {
				if found := mapsUnder(t, root); len(found) > 0 {
					t.Errorf("a map was written with no --emit-map: %q", found)
				}
			}
			a, b := files(t, with), files(t, out)
			if len(a) != len(b) {
				t.Fatalf("%d output files with a map, %d without", len(a), len(b))
			}
			for name, data := range a {
				if !bytes.Equal(data, b[name]) {
					t.Errorf("%s differs between runs with and without --emit-map", name)
				}
			}
		})

		t.Run("--map-in sweeps the map's originals, and refuses another key or version", func(t *testing.T) {
			mapDir := filepath.Join(t.TempDir(), "map")
			first, _ := sanitized(t, in, testKey, "--keep-logs", "--emit-map", mapDir)
			serial := serialOf(t, openCapture(t, in), openCapture(t, first))
			const remark = "racked beside " + plantedSerial
			second, _ := buildSlim(t, &fixtures.Plant{Edits: []fixtures.Edit{
				fixtures.Add{Path: "/redfish/v1/Chassis/1U", Member: "Remark", JSON: `"` + remark + `"`}}})
			remarkOf := func(out string) string {
				t.Helper()
				din, dout := openCapture(t, second), openCapture(t, out)
				return stringAt(t, bodyAt(t, dout, lineOf(t, din, "/redfish/v1/Chassis/1U")), "/Remark")
			}
			alone, _ := sanitized(t, second, testKey, "--keep-logs")
			if got := remarkOf(alone); got != remark {
				t.Fatalf("without the map the remark became %q; want it kept, as nothing classes it", got)
			}
			carried, _ := sanitized(t, second, testKey, "--keep-logs", "--map-in", mapDir)
			if got := remarkOf(carried); got != "racked beside "+serial {
				t.Errorf("with the map the remark became %q, want the first run's pseudonym %q", got, serial)
			}
			refused(t, "a map made with another key", "--in", second, "--out", filepath.Join(t.TempDir(), "out"), "--key",
				keyFile(t, otherKey), "--map-in", mapDir)
			future := copyTree(t, mapDir)
			data := readFile(t, filepath.Join(future, identityMapFile))
			head, rest, _ := bytes.Cut(data, []byte("\n"))
			var h map[string]any
			if err := json.Unmarshal(head, &h); err != nil {
				t.Fatal(err)
			}
			h["identityMap"] = 2
			head, _ = json.Marshal(h)
			writtenFile(t, filepath.Join(future, identityMapFile), append(append(head, '\n'), rest...))
			refused(t, "a map of another version", "--in", second, "--out", filepath.Join(t.TempDir(), "out"), "--key",
				keyFile(t, testKey), "--map-in", future)
		})
		drawInputs(t)
		mapRules(t, in)
		mapChecks(t)
	})
}

// drawInputs holds that a map line carries what its pseudonym was drawn from, so --map-in draws it again exactly,
// and that a word-like original is flagged and swept by the map only where it is classed.
func drawInputs(t *testing.T) {
	const model, word = "RVS-A99GE-QX124", "Thermal"
	first := small(t, nil,
		jsonAt(sys, `{"@odata.type": "#ComputerSystem.v1_29_0.ComputerSystem", "Model": "`+model+`"}`),
		jsonAt("/redfish/v1/AccountService/Accounts/1", classify("UserName", word)),
		jsonAt("/redfish/v1/AccountService/Accounts/2", classify("UserName", "planted-operator")))
	mapDir := filepath.Join(t.TempDir(), "map")
	out, _ := sanitized(t, first, testKey, "--emit-map", mapDir)
	_, lines := identityMapOf(t, mapDir)
	suffix := strings.TrimPrefix(stringAt(t, decoded(t, bodyFor(t, out, sys)), "/Model"), "RVS-A99GE-")
	second := small(t, nil,
		jsonAt("/redfish/v1/Chassis/x", `{"Description": "built as QX124, cooled by `+word+` rules"}`),
		jsonAt("/redfish/v1/AccountService/Accounts/3", classify("UserName", word)))
	descriptionOf := func(out string) string {
		t.Helper()
		return stringAt(t, decoded(t, bodyFor(t, out, "/redfish/v1/Chassis/x")), "/Description")
	}

	t.Run("a shaped name's line says so, and --map-in draws the same pseudonym from it", func(t *testing.T) {
		shaped := lineFor(t, lines, "name", "QX124")
		if !shaped.Shaped || shaped.Pseudonym != suffix || !sameShape("QX124", suffix) || suffix == "QX124" {
			t.Errorf("the suffix's line is %+v; want shaped, with the output's pseudonym %q in its shape", shaped, suffix)
		}
		if plain := lineFor(t, lines, "name", "bmc.small.example"); plain.Shaped {
			t.Errorf("a host name's line %+v says it was drawn in its shape", plain)
		}
		alone, _ := sanitized(t, second, testKey)
		carried, _ := sanitized(t, second, testKey, "--map-in", mapDir)
		if got := descriptionOf(alone); !strings.Contains(got, "QX124") {
			t.Fatalf("without the map the description became %q; want the suffix kept, as nothing classes it", got)
		}
		if got := descriptionOf(carried); !strings.Contains(got, "built as "+suffix+",") {
			t.Errorf("with the map the description became %q; want the first run's pseudonym %q", got, suffix)
		}
	})

	t.Run("a word-like original is flagged, swept by the map only at its classed places", func(t *testing.T) {
		flagged := lineFor(t, lines, "account", word)
		if !flagged.Word {
			t.Errorf("the word-like account's line %+v is not flagged", flagged)
		}
		if plain := lineFor(t, lines, "account", "planted-operator"); plain.Word {
			t.Errorf("a plain account's line %+v is flagged as a word", plain)
		}
		carried, _ := sanitized(t, second, testKey, "--map-in", mapDir)
		if got := descriptionOf(carried); !strings.Contains(got, "cooled by "+word+" rules") {
			t.Errorf("with the map the description became %q; want the word kept where it is not classed", got)
		}
		user := stringAt(t, decoded(t, bodyFor(t, carried, "/redfish/v1/AccountService/Accounts/3")), "/UserName")
		if user != flagged.Pseudonym {
			t.Errorf("the word at a classed place became %q, want the map's %q", user, flagged.Pseudonym)
		}
	})
}

// mapsEveryPosition holds that for each planted value of a mapped class, wherever a body string is that value whole,
// the map pairs the value's class with the string the output holds there, in any notation of it.
func mapsEveryPosition(t *testing.T, m fixtures.Manifest, din, dout *capdir.Dir, lines []mapLine) {
	t.Helper()
	checked := map[identity.Class]int{}
	for _, e := range m {
		switch e.Class {
		case identity.Serial, identity.UUID, identity.MAC, identity.IP, identity.Name, identity.Account, identity.Session:
		default:
			continue
		}
		for _, p := range e.Positions {
			if !strings.HasPrefix(p.File, "bodies/") || p.Key || p.Pointer == "" {
				continue
			}
			i := fileLine(t, din, p.File)
			was, ok := valueAt(bodyAt(t, din, i), p.Pointer)
			if s, isString := was.(string); !ok || !isString || s != p.Notation {
				continue
			}
			now, _ := valueAt(bodyAt(t, dout, i), p.Pointer)
			pseudonym, _ := now.(string)
			if strings.HasPrefix(pseudonym, "<redacted:") {
				continue // a secret by its property, never mapped
			}
			same := func(a, b string) bool {
				if e.Class == identity.MAC || e.Class == identity.UUID {
					return identity.Hex(a) == identity.Hex(b)
				}
				return strings.EqualFold(a, b)
			}
			checked[e.Class]++
			if !slices.ContainsFunc(lines, func(l mapLine) bool {
				return l.Class == string(e.Class) && same(l.Pseudonym, pseudonym)
			}) {
				t.Errorf("no %s line maps to %q, which the output holds at %s %s", e.Class, pseudonym, p.File, p.Pointer)
			}
		}
	}
	for _, c := range []identity.Class{identity.Serial, identity.UUID, identity.MAC, identity.IP, identity.Name,
		identity.Account} {
		if checked[c] == 0 {
			t.Errorf("no planted %s stands whole in a body, so the check reads nothing of it", c)
		}
	}
}
