// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"bytes"
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"encoding/json"
	"encoding/json/jsontext"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sineferro/tyto/internal/cli"
	"github.com/sineferro/tyto/internal/cli/roosttools"
	"github.com/sineferro/tyto/internal/config"
	"github.com/sineferro/tyto/internal/exit"
	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/internal/identity"
	"github.com/sineferro/tyto/sanitize"
	"github.com/sineferro/tyto/testing/fixtures"
)

// mockup, the own-findings paths, vocabularyPath and rulesDir are made absolute before the tests leave the package directory.
var mockup = "../../testing/testdata/dmtf/public-rackmount1"

const (
	plantedSerial = "S-PLANTED-0001"
	chassisSerial = "S-PLANTED-0009"
	systemURL     = "/redfish/v1/Systems/" + plantedSerial
	chassisURL    = "/redfish/v1/Chassis/" + chassisSerial
	managerURL    = "/redfish/v1/Managers/BMC"
	certURL       = managerURL + "/NetworkProtocol/HTTPS/Certificates/1"
	denyWord      = "umbrellacorp"
)

var (
	now      = time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	testKey  = []byte("tyto-sanitize-test-key-32-bytes!")
	otherKey = []byte("another-sanitize-key-of-32-bytes")
	entryURL = regexp.MustCompile(`/LogServices/[^/]+/Entries/[^/]+$`)
	hostForm = regexp.MustCompile(`^host-[0-9a-f]{8}$`)
	fqdnForm = regexp.MustCompile(`^host-[0-9a-f]{8}\.dom-[0-9a-f]{8}\.invalid$`)
	userForm = regexp.MustCompile(`^user-[0-9a-f]{8}$`)
)

// planted is the default plant set with one more serial, chassis 1U's Id and asset tag, so a probe's target
// holds a planted value too.
func planted() *fixtures.Plant {
	p := fixtures.Default()
	p.Values = append(p.Values, fixtures.Value{Class: identity.Serial, Value: chassisSerial, Replaces: []string{"1U"}})
	p.Edits = append(p.Edits, fixtures.Set{Path: "/redfish/v1/Chassis/1U", Pointer: "/AssetTag", JSON: `"1U"`})
	return p
}

// residue is a value no rule classes, in a shape the residual scan reports, the whole of its string, at its
// place in an array a DMTF member names, so its pointer shows whole.
type residue struct{ member, value string }

// residueArray is the DMTF member the residues are the elements of; the last, and only it, marks the body.
const residueArray = "MessageArgs"

var residues = []residue{
	{residueArray + "/0", "0E:11:22:33:44:55"},
	{residueArray + "/1", "198.18.7.9"},
	{residueArray + "/2", "6c1b0a3e-1f2d-4c5b-9a8e-7d6c5b4a3f2e"},
	{residueArray + "/3", "ops@residue-mail.example"},
	{residueArray + "/4", "0123456789abcdef0123456789abcdef01234567"},
	{residueArray + "/5", strings.Repeat("zQ7", 15)},
	{residueArray + "/6", "Umbrellacorp"},
	{residueArray + "/7", "198.18.7.12"},
}

// residueMark finds the bodies holding the residues.
const residueMark = residueArray + "/7"

// residueDoc is the verbatim document the residues are planted in: a body that is not verbatim has every shape
// the scan reports collected and replaced, so only a verbatim document keeps them for the scan. Planting changes
// its bytes, so no pinned public document hash names it.
const residueDoc = "/redfish/v1/Registries/Base.1.5.0.json"

// withResidues adds the residues to the residue document, and gives the manager a firmware version shaped like an
// IPv4 address, which the keep class exempts.
func withResidues(p *fixtures.Plant) *fixtures.Plant {
	var values []string
	for _, r := range residues {
		values = append(values, strconv.Quote(r.value))
	}
	p.Edits = append(p.Edits, fixtures.Add{Path: residueDoc, Member: residueArray,
		JSON: "[" + strings.Join(values, ", ") + "]"})
	p.Edits = append(p.Edits, fixtures.Set{Path: managerURL, Pointer: "/FirmwareVersion", JSON: `"10.4.2.17"`})
	return p
}

// build writes the capture-directory form with probes and the second pass.
func build(t *testing.T, plant *fixtures.Plant) (string, fixtures.Manifest) {
	t.Helper()
	out := filepath.Join(t.TempDir(), "capture")
	m, err := fixtures.Build(mockup, out, fixtures.CaptureDirPasses, 1, now, plant)
	if err != nil {
		t.Fatal(err)
	}
	return out, m
}

// memoDir holds the fixtures built once for the whole test binary, in the directory the tests run from.
var memoDir string

// memo is one fixture built on first use.
type memo struct {
	once sync.Once
	dir  string
	m    fixtures.Manifest
	err  error
}

var memos sync.Map // by name

// built is the fixture name, made once by mk into a directory called base, as a copy of its own for t, so that no
// test can change what the others read. The manifest is shared: no test writes to one.
func built(t *testing.T, name, base string, mk func(out string) (fixtures.Manifest, error)) (string, fixtures.Manifest) {
	t.Helper()
	v, _ := memos.LoadOrStore(name, &memo{})
	f := v.(*memo)
	f.once.Do(func() {
		dir, err := os.MkdirTemp(memoDir, "memo-")
		if err != nil {
			f.err = err
			return
		}
		f.dir = filepath.Join(dir, base)
		f.m, f.err = mk(f.dir)
	})
	if f.err != nil {
		t.Fatal(f.err)
	}
	return copyTree(t, f.dir), f.m
}

func TestBuiltIsCopied(t *testing.T) {
	first, _ := plantedBuild(t)
	before := snapshot(t, first)
	writtenFile(t, filepath.Join(first, "UNSANITIZED"), []byte("changed\n"))
	second, _ := plantedBuild(t)
	sameSnapshot(t, "a second copy of the fixture", before, snapshot(t, second))
}

// builtCapture is build of the plant that plant returns, made once.
func builtCapture(t *testing.T, name string, plant func() *fixtures.Plant) (string, fixtures.Manifest) {
	t.Helper()
	return built(t, name, "capture", func(out string) (fixtures.Manifest, error) {
		return fixtures.Build(mockup, out, fixtures.CaptureDirPasses, 1, now, plant())
	})
}

// plantedBuild is build(t, planted()), made once.
func plantedBuild(t *testing.T) (string, fixtures.Manifest) {
	t.Helper()
	return builtCapture(t, "planted", planted)
}

// bareBuild is build(t, nil), made once.
func bareBuild(t *testing.T) (string, fixtures.Manifest) {
	t.Helper()
	return builtCapture(t, "bare", func() *fixtures.Plant { return nil })
}

// residueBuild is build(t, withResidues(planted())), made once.
func residueBuild(t *testing.T) (string, fixtures.Manifest) {
	t.Helper()
	return builtCapture(t, "residues", func() *fixtures.Plant { return withResidues(planted()) })
}

// everyResidueBuild is build(t, withEveryResidue()), made once.
func everyResidueBuild(t *testing.T) (string, fixtures.Manifest) {
	t.Helper()
	return builtCapture(t, "every residue", withEveryResidue)
}

// ipmiBuild is buildAs(t, fixtures.IPMIDumps, "ipmi", planted()), made once.
func ipmiBuild(t *testing.T) (string, fixtures.Manifest) {
	t.Helper()
	return built(t, "ipmi", "ipmi", func(out string) (fixtures.Manifest, error) {
		return fixtures.Build(mockup, out, fixtures.IPMIDumps, 1, now, planted())
	})
}

// slimResources are the mockup's resources a slim fixture keeps: the service root, what the default plant edits or
// replaces, and the collections that lead to them. Its crawl finds the rest of the mockup's links absent.
var slimResources = []string{"", "$metadata", "Registries", "Registries/Base.1.5.0.json",
	"AccountService", "AccountService/Accounts", "AccountService/Accounts/1", "AccountService/Accounts/2",
	"SessionService", "SessionService/Sessions", "SessionService/Sessions/1234567890ABCDEF",
	"Chassis", "Chassis/1U", "Managers", "Managers/BMC", "Managers/BMC/EthernetInterfaces",
	"Managers/BMC/EthernetInterfaces/eth0", "Managers/BMC/EthernetInterfaces/ToHost", "Managers/BMC/LogServices",
	"Managers/BMC/LogServices/Log", "Managers/BMC/LogServices/Log/Entries", "Managers/BMC/LogServices/Log/Entries/1",
	"Managers/BMC/NetworkProtocol", "Managers/BMC/NetworkProtocol/HTTPS", "Managers/BMC/NetworkProtocol/HTTPS/Certificates",
	"Managers/BMC/NetworkProtocol/HTTPS/Certificates/1", "Systems", "Systems/437XR1138R2",
	"Systems/437XR1138R2/Certificates", "Systems/437XR1138R2/Certificates/contoso-root",
	"Systems/437XR1138R2/EthernetInterfaces", "Systems/437XR1138R2/EthernetInterfaces/12446A3B0411",
	"Systems/437XR1138R2/EthernetInterfaces/12446A3B8890",
	"Systems/437XR1138R2/LogServices", "Systems/437XR1138R2/LogServices/Log1", "Systems/437XR1138R2/LogServices/Log1/Entries",
	"Systems/437XR1138R2/LogServices/Log1/Entries/2", "Systems/437XR1138R2/SimpleStorage",
	"Systems/437XR1138R2/SimpleStorage/1"}

// leakResources are what the leak classes plant in beyond the slim mockup's, with the trees of the certificates and
// keys they read whole.
var leakResources = []string{"Systems/437XR1138R2/LogServices/Log1/Entries/1", "Systems/437XR1138R2/Bios",
	"Chassis/1U/PowerSubsystem", "Chassis/1U/PowerSubsystem/Batteries", "Chassis/1U/PowerSubsystem/Batteries/Module1",
	"Chassis/1U/PowerSubsystem/PowerSupplies", "Chassis/1U/PowerSubsystem/PowerSupplies/Bay1",
	"Chassis/1U/PowerSubsystem/PowerSupplies/Bay1/Assembly", "Chassis/1U/Controls", "Chassis/1U/Controls/CPU1Freq",
	"UpdateService", "UpdateService/ClientCertificates", "UpdateService/ClientCertificates/1"}

// cut is part of the mockup, copied once: its resources, each without what is below it, and its trees whole.
type cut struct {
	resources, trees []string
	once             sync.Once
	dir              string
	err              error
}

var (
	slim     = &cut{resources: slimResources}
	leakSlim = &cut{resources: slices.Concat(slimResources, leakResources),
		trees: []string{"Systems/437XR1138R2/SecureBoot", "Systems/437XR1138R2/Certificates", "ComponentIntegrity"}}
)

// at is the directory of the cut, made on first use.
func (c *cut) at(t *testing.T) string {
	t.Helper()
	c.once.Do(func() {
		if c.dir, c.err = os.MkdirTemp(memoDir, "slim-"); c.err != nil {
			return
		}
		copied := func(r string) error {
			if err := os.MkdirAll(filepath.Join(c.dir, r), 0o700); err != nil {
				return err
			}
			ents, err := os.ReadDir(filepath.Join(mockup, r))
			for _, e := range ents {
				if err != nil || e.IsDir() {
					continue
				}
				var data []byte
				if data, err = os.ReadFile(filepath.Join(mockup, r, e.Name())); err == nil {
					err = os.WriteFile(filepath.Join(c.dir, r, e.Name()), data, 0o600)
				}
			}
			return err
		}
		for _, r := range c.resources {
			if c.err = copied(r); c.err != nil {
				return
			}
		}
		for _, tree := range c.trees {
			c.err = filepath.WalkDir(filepath.Join(mockup, tree), func(path string, e fs.DirEntry, err error) error {
				if err != nil || !e.IsDir() {
					return err
				}
				rel, err := filepath.Rel(mockup, path)
				if err == nil {
					err = copied(rel)
				}
				return err
			})
			if c.err != nil {
				return
			}
		}
	})
	if c.err != nil {
		t.Fatal(c.err)
	}
	return c.dir
}

// slimMockup is the directory of the slim mockup.
func slimMockup(t *testing.T) string {
	t.Helper()
	return slim.at(t)
}

// buildLeak is build of the slim mockup with what the leak classes plant in.
func buildLeak(t *testing.T, plant *fixtures.Plant) (string, fixtures.Manifest) {
	t.Helper()
	out := filepath.Join(t.TempDir(), "capture")
	m, err := fixtures.Build(leakSlim.at(t), out, fixtures.CaptureDirPasses, 1, now, plant)
	if err != nil {
		t.Fatal(err)
	}
	return out, m
}

// buildSlim is build of the slim mockup: a quarter of the requests, every planted value among them, for a test whose
// subject is not what the whole mockup holds.
func buildSlim(t *testing.T, plant *fixtures.Plant) (string, fixtures.Manifest) {
	t.Helper()
	out := filepath.Join(t.TempDir(), "capture")
	m, err := fixtures.Build(slimMockup(t), out, fixtures.CaptureDirPasses, 1, now, plant)
	if err != nil {
		t.Fatal(err)
	}
	return out, m
}

// slimBuild is buildSlim(t, planted()), made once.
func slimBuild(t *testing.T) (string, fixtures.Manifest) {
	t.Helper()
	dir := slimMockup(t)
	return built(t, "slim", "capture", func(out string) (fixtures.Manifest, error) {
		return fixtures.Build(dir, out, fixtures.CaptureDirPasses, 1, now, planted())
	})
}

// slimPinned are the slim fixture's own findings as waivers, as pinned are the planted fixture's.
func slimPinned(t *testing.T) []waiverLine {
	t.Helper()
	return ownFindings(t, slimPinnedPath, slimBuild)
}

// slimWaivers is a waiver file of the slim fixture's own findings.
func slimWaivers(t *testing.T) string {
	t.Helper()
	return writeTemp(t, "own.jsonl", waivers(slimPinned(t)...))
}

func keyFile(t *testing.T, key []byte) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "sanitize.key")
	if err := os.WriteFile(p, key, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func writeTemp(t *testing.T, name, data string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

type ran struct {
	code           int
	stdout, stderr string
}

func (r ran) text() string { return r.stdout + r.stderr }

// invoked runs tyto capture verify when argv names verify first, tyto record sanitize when it names a trace or
// metrics file or output and no --in, and tyto capture sanitize otherwise, with the command line argv, as the binary
// parses and reports it. Its error carries the exit code.
func invoked(env sanitize.Env, argv ...string) error {
	path := []string{"capture", "sanitize"}
	switch {
	case len(argv) > 0 && argv[0] == "verify":
		path, argv = []string{"capture", "verify"}, argv[1:]
	case flagValue(argv, "--in") == "" && slices.ContainsFunc([]string{"--trace", "--trace-out", "--metrics", "--metrics-out"},
		func(f string) bool { return flagValue(argv, f) != "" }):
		path = []string{"record", "sanitize"}
	}
	root := cli.New(tyto, "", roosttools.Tools(), os.Environ())
	if code := cli.Run(context.Background(), root, append(path, argv...), nil, env.Stdout, env.Stderr); code != 0 {
		return exit.Child(code, nil)
	}
	return nil
}

// tyto is the program that the commands are run in.
var tyto = config.Program{Name: "tyto", Env: "TYTO_"}

func runCommand(t *testing.T, args ...string) ran {
	t.Helper()
	var stdout, stderr bytes.Buffer
	err := invoked(sanitize.Env{Stdout: &stdout, Stderr: &stderr}, fileArgs(t, args)...)
	return ran{exit.Code(err), stdout.String(), stderr.String()}
}

func flagValue(args []string, name string) string {
	for i, a := range args {
		if a == name && i+1 < len(args) {
			return args[i+1]
		}
		if v, ok := strings.CutPrefix(a, name+"="); ok {
			return v
		}
	}
	return ""
}

func defaultReport(out string) string {
	return filepath.Join(filepath.Dir(out), filepath.Base(out)+".sanitize-report.json")
}

// entry is one path of a tree as a run must leave it: its mode, and its bytes or link target. For a file over
// hashedOver, snapshot keeps the size and digest in place of the bytes.
type entry struct {
	mode fs.FileMode
	data string
	size int64
	sum  [sha256.Size]byte
}

// hashedOver is the size past which a tree that is only compared does not hold a file's bytes: an input one byte past a
// limit of the tool's is gigabytes, and is snapshotted on both sides of a run.
const hashedOver = 1 << 20

// snapshot is every entry under root, root included, for a comparison; nil when root does not exist.
func snapshot(t *testing.T, root string) map[string]entry {
	t.Helper()
	return snapshotOver(t, root, hashedOver)
}

// wholeSnapshot is snapshot with the bytes of every file, for a test that searches them.
func wholeSnapshot(t *testing.T, root string) map[string]entry {
	t.Helper()
	return snapshotOver(t, root, math.MaxInt64)
}

func snapshotOver(t *testing.T, root string, over int64) map[string]entry {
	t.Helper()
	if _, err := os.Lstat(root); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	out := map[string]entry{}
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		e := entry{mode: info.Mode()}
		switch {
		case info.Mode()&fs.ModeSymlink != 0:
			e.data, err = os.Readlink(p)
		case info.Mode().IsRegular() && info.Size() > over:
			e.size, e.sum, err = digest(p)
		case info.Mode().IsRegular():
			var b []byte
			b, err = os.ReadFile(p)
			e.data = string(b)
		}
		rel, _ := filepath.Rel(root, p)
		out[rel] = e
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// digest is the size and SHA-256 of the file at path, read a piece at a time.
func digest(path string) (size int64, sum [sha256.Size]byte, err error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, sum, err
	}
	defer f.Close()
	h := sha256.New()
	if size, err = io.Copy(h, f); err != nil {
		return 0, sum, err
	}
	h.Sum(sum[:0])
	return size, sum, nil
}

func sameSnapshot(t *testing.T, what string, before, after map[string]entry) {
	t.Helper()
	if len(before) != len(after) {
		t.Errorf("%s: %d entries before the run, %d after", what, len(before), len(after))
	}
	for p, e := range before {
		if a, ok := after[p]; !ok || a != e {
			t.Errorf("%s: %s changed", what, p)
		}
	}
}

// sameAfterRefusal is sameSnapshot, but for the directories a refused run made above its output: they stay, as another
// run may be using them, so long as they hold nothing.
func sameAfterRefusal(t *testing.T, what string, before, after map[string]entry) {
	t.Helper()
	kept := map[string]entry{}
	for p, e := range after {
		if _, had := before[p]; !had && e.mode.IsDir() && !holdsFiles(p, after) {
			continue
		}
		kept[p] = e
	}
	sameSnapshot(t, what, before, kept)
}

// holdsFiles says whether anything below dir in snap is not a directory.
func holdsFiles(dir string, snap map[string]entry) bool {
	for p, e := range snap {
		if strings.HasPrefix(p, dir+string(filepath.Separator)) && !e.mode.IsDir() {
			return true
		}
	}
	return false
}

// runSanitize runs tyto capture sanitize and holds what every run keeps: the input unchanged; the output of a marked
// input keeps its input's marker line unless it exited 0, and that of an unmarked input has none; a run with an
// output adds nothing beside it but its report; a refusal leaves the directories of the output and the report as
// they were, bar empty ones it made above them; a report is 0600, outside the output; a refusal never quotes the input.
func runSanitize(t *testing.T, args ...string) ran {
	t.Helper()
	in, out, report := flagValue(args, "--in"), flagValue(args, "--out"), flagValue(args, "--report")
	if report == "" && out != "" {
		report = defaultReport(out)
	}
	var beforeIn map[string]entry
	if in != "" {
		beforeIn = snapshot(t, in)
	}
	parents := map[string]map[string]entry{}
	names := map[string][]string{}
	for _, p := range []string{out, report} {
		if p != "" {
			parents[filepath.Dir(p)] = snapshot(t, filepath.Dir(p))
			names[filepath.Dir(p)] = entries(t, filepath.Dir(p))
		}
	}
	r := runCommand(t, args...)
	if r.code != 0 && r.code != 1 && quotesInput(r.text()) {
		t.Errorf("exit %d: the refusal quotes what the input holds: %q", r.code, r.text())
	}
	if in != "" {
		sameSnapshot(t, "the input", beforeIn, snapshot(t, in))
	}
	if out == "" {
		return r
	}
	line, marked := beforeIn["UNSANITIZED"]
	if _, err := os.Lstat(out); err == nil && marked && r.code != 0 && r.code != 2 {
		if got, err := os.ReadFile(filepath.Join(out, "UNSANITIZED")); err != nil || string(got) != line.data {
			t.Errorf("exit %d: the output lacks its input's marker line (%v)", r.code, err)
		}
	}
	switch r.code {
	case 0, 1:
		// An output with findings stays marked: a directory holds the marker, a file has it beside it.
		markerAt := filepath.Join(out, "UNSANITIZED")
		if info, err := os.Lstat(out); err == nil && info.Mode().IsRegular() {
			markerAt = out + ".UNSANITIZED"
		}
		for dir, before := range names {
			var added []string
			for _, n := range entries(t, dir) {
				p := filepath.Join(dir, n)
				if !slices.Contains(before, n) && p != out && p != report && (r.code != 1 || p != markerAt) {
					added = append(added, n)
				}
			}
			if len(added) > 0 {
				t.Errorf("exit %d: the run left %q beside its output and report", r.code, added)
			}
		}
		_, err := os.Lstat(markerAt)
		switch {
		case r.code == 1 && err != nil:
			t.Errorf("exit 1: the output carries no marker (%v)", err)
		case r.code == 0 && !errors.Is(err, fs.ErrNotExist):
			t.Errorf("exit 0: the output keeps a marker (%v)", err)
		}
		info, err := os.Lstat(report)
		if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 {
			t.Errorf("exit %d: the report %s is missing or not 0600 (%v)", r.code, report, err)
		}
		if rel, err := filepath.Rel(out, report); err == nil && !strings.HasPrefix(rel, "..") {
			t.Errorf("the report %s is inside the output", report)
		}
	case 2:
		for dir, before := range parents {
			sameAfterRefusal(t, "the directory "+dir, before, snapshot(t, dir))
		}
	}
	return r
}

// childArgs carries a command line to the test binary run as tyto capture sanitize in a process of its own.
const childArgs = "TYTO_TEST_SANITIZE_TEST_CHILD"

// packageDir carries the package directory to the processes a fuzz run starts.
const packageDir = "SANITIZE_TEST_PACKAGE_DIR"

func TestMain(m *testing.M) {
	if args := os.Getenv(childArgs); args != "" {
		var list []string
		if err := json.Unmarshal([]byte(args), &list); err != nil {
			os.Exit(99)
		}
		os.Exit(exit.Code(invoked(sanitize.Env{Stdout: os.Stdout, Stderr: os.Stderr}, list...)))
	}
	// The tool reads its settings from TYTO_ variables too; the caller's shell must not set any for the tests.
	for _, kv := range os.Environ() {
		if name, _, _ := strings.Cut(kv, "="); strings.HasPrefix(name, "TYTO_") {
			os.Unsetenv(name)
		}
	}
	// Every collection walks the heap profile's records, which a binary of a thousand runs grows enough to cost
	// much of its CPU; nothing reads them unless a memory profile is asked for.
	flag.Parse()
	if flag.Lookup("test.memprofile").Value.String() == "" {
		runtime.MemProfileRate = 0
	}
	os.Exit(awayFromRepo(m))
}

// awayFromRepo runs the tests from a new directory outside the repository, so a run that stages where it stands,
// or makes a working copy there, never writes into the repository. The fuzz corpus is read from the working
// directory's testdata, so it is linked there.
func awayFromRepo(m *testing.M) int {
	testdata := "testdata"
	var err error
	// A fuzz worker starts where its coordinator moved to, so it goes back to the package directory first.
	if pkg := os.Getenv(packageDir); pkg != "" {
		err = os.Chdir(pkg)
	} else if wd, werr := os.Getwd(); werr == nil {
		os.Setenv(packageDir, wd)
	}
	for _, p := range []*string{&mockup, &pinnedPath, &slimPinnedPath, &vocabularyPath, &rulesDir, &accountSecurity, &testdata} {
		if err == nil {
			*p, err = filepath.Abs(*p)
		}
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	dir, err := os.MkdirTemp("", "sanitize-tests-")
	if err == nil {
		err = os.Symlink(testdata, filepath.Join(dir, "testdata"))
	}
	if err == nil {
		err = os.Chdir(dir)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer os.RemoveAll(dir)
	memoDir = dir
	return m.Run()
}

// runChild runs tyto capture sanitize in a process of its own.
func runChild(t *testing.T, args ...string) int {
	t.Helper()
	list, _ := json.Marshal(fileArgs(t, args))
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	cmd.Env = append(os.Environ(), childArgs+"="+string(list))
	err := cmd.Run()
	var ee *exec.ExitError
	switch {
	case err == nil:
		return 0
	case errors.As(err, &ee):
		return ee.ExitCode()
	}
	t.Fatal(err)
	return -1
}

// hookedCases are the cases that need the testhooks build, by a name; each runs inside the subtest that names it.
var hookedCases map[string]func(*testing.T)

// runHooked runs the hooked case of that name, if this build has one.
func runHooked(t *testing.T, name string) {
	t.Helper()
	if f := hookedCases[name]; f != nil {
		f(t)
	}
}

// gitAlone keeps the user's git configuration out of a test's repositories.
func gitAlone(t *testing.T) {
	t.Helper()
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
}

func gitInit(t *testing.T, dir string) {
	t.Helper()
	gitAlone(t)
	if out, err := exec.Command("git", "-C", dir, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("git init: %v %s", err, out)
	}
}

// runVerify runs tyto capture verify, which changes nothing in the tree it scans.
func runVerify(t *testing.T, args ...string) ran {
	t.Helper()
	in := flagValue(args, "--in")
	before := snapshot(t, in)
	r := runCommand(t, append([]string{"verify"}, args...)...)
	sameSnapshot(t, "the verified tree", before, snapshot(t, in))
	return r
}

// sanitized runs tyto capture sanitize on in with key and extra flags, and requires an output.
func sanitized(t *testing.T, in string, key []byte, extra ...string) (string, ran) {
	t.Helper()
	out := filepath.Join(t.TempDir(), "sanitized")
	r := runSanitize(t, append([]string{"--in", in, "--out", out, "--key", keyFile(t, key)}, extra...)...)
	if r.code != 0 && r.code != 1 {
		t.Fatalf("tyto capture sanitize exited %d, want an output (stderr %q)", r.code, r.stderr)
	}
	return out, r
}

// refused runs tyto capture sanitize and requires exit 2; runSanitize holds that nothing was written.
// canary marks the bytes a hostile input holds, so a message that quotes the input shows it.
const canary = "QUOTED-CANARY-7F3A"

// quotesInput says whether text holds a canary, or any notation of the default set's values.
func quotesInput(text string) bool {
	lower := strings.ToLower(text)
	words := []string{canary}
	for _, v := range fixtures.Default().Values {
		if n, err := identity.Notations(v.Class, v.Value); err == nil && v.Class != identity.Timestamp {
			words = append(words, n...)
		}
	}
	for _, w := range words {
		if strings.Contains(lower, strings.ToLower(w)) {
			return true
		}
	}
	return false
}

func refused(t *testing.T, what string, args ...string) {
	t.Helper()
	if r := runSanitize(t, args...); r.code != 2 {
		t.Errorf("%s: exited %d, want 2 (stderr %q)", what, r.code, r.stderr)
	}
}

// finding is one report finding, known by its place: file, pointer, offset in the value and matcher. Its sha256
// is of that place, never of the text matched.
type reportFinding struct {
	File    string `json:"file"`
	Pointer string `json:"pointer"`
	Offset  int    `json:"offset"`
	Matcher string `json:"matcher"`
	Kind    string `json:"kind"`
	SHA256  string `json:"sha256"`
	Context string `json:"context"`
	Waived  bool   `json:"waived"`
}

type waiverLine struct {
	File    string `json:"file"`
	Pointer string `json:"pointer"`
	Offset  int    `json:"offset"`
	Matcher string `json:"matcher"`
	Name    string `json:"name,omitempty"`
	Length  int    `json:"length,omitempty"`
	Reason  string `json:"reason"`
}

// waiverFor is the waiver of f's place.
func waiverFor(f reportFinding, reason string) waiverLine {
	return waiverLine{File: f.File, Pointer: f.Pointer, Offset: f.Offset, Matcher: f.Matcher, Reason: reason}
}

// credWaiverFor is the waiver of credential finding f, of a value of n bytes under the member name.
func credWaiverFor(f reportFinding, name string, n int) waiverLine {
	w := waiverFor(f, "a test")
	w.Name, w.Length = name, n
	return w
}

// wantPlaceSum is the hash a finding at a place carries: of its file, pointer (ordinal included), offset,
// matcher and kind, NUL-separated.
func wantPlaceSum(file, pointer string, offset int, matcher, kind string) string {
	return sum(file + "\x00" + pointer + "\x00" + strconv.Itoa(offset) + "\x00" + matcher + "\x00" + kind)
}

type ruleFile struct {
	Name    string `json:"name"`
	Version int    `json:"version"`
	SHA256  string `json:"sha256"`
}

type reviewLine struct {
	File    string `json:"file"`
	Pointer string `json:"pointer"`
}

type wantReport struct {
	Report int `json:"report"`
	Counts struct {
		Classes    map[string]int `json:"classes"`
		Types      map[string]int `json:"types"`
		Fallbacks  int            `json:"fallbacks"`
		Redacted   int            `json:"redacted"`
		ErrorPages int            `json:"errorPages"`
	} `json:"counts"`
	Drops []struct {
		URL string `json:"url"`
	} `json:"drops"`
	Findings      []reportFinding `json:"findings"`
	UnusedWaivers []waiverLine    `json:"unusedWaivers"`
	Rules         []ruleFile      `json:"rules"`
	OutputSHA256  string          `json:"outputSha256"`
	Review        []reviewLine    `json:"review"`
	Ignored       int             `json:"ignored"`
}

func reportOf(t *testing.T, out string) wantReport {
	t.Helper()
	data, err := os.ReadFile(defaultReport(out))
	if err != nil {
		t.Fatal(err)
	}
	var r wantReport
	if err := json.Unmarshal(data, &r); err != nil || r.Report != 2 {
		t.Fatalf("the report is not one JSON object of version 2: %v", err)
	}
	return r
}

func findingAt(r wantReport, file, pointer string) (reportFinding, bool) {
	for _, f := range r.Findings {
		if f.File == file && f.Pointer == pointer {
			return f, true
		}
	}
	return reportFinding{}, false
}

func sum(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

func waivers(lines ...waiverLine) string {
	var b strings.Builder
	b.WriteString(`{"waivers": 2}` + "\n")
	for _, l := range lines {
		data, _ := json.Marshal(l)
		b.Write(data)
		b.WriteByte('\n')
	}
	return b.String()
}

func openCapture(t *testing.T, dir string) *capdir.Dir {
	t.Helper()
	d, err := capdir.Open(dir)
	if err != nil {
		t.Fatalf("%s does not read back as a capture directory: %v", dir, err)
	}
	t.Cleanup(func() { d.Close() })
	return d
}

// lineOf is the place of the first line for url with a body.
func lineOf(t *testing.T, d *capdir.Dir, url string) int {
	t.Helper()
	for i, r := range d.Requests {
		if sameResource(r.URL, url) && r.Body != nil && r.Method == "GET" {
			return i
		}
	}
	t.Fatalf("no line for %s with a body", url)
	return -1
}

// sameResource says whether two URLs name one resource as capture reads them: the service root is read once, in its
// slashed form, whichever form a link writes.
func sameResource(a, b string) bool {
	const root = "/redfish/v1"
	return a == b || strings.TrimSuffix(a, "/") == root && strings.TrimSuffix(b, "/") == root
}

func bodyOf(t *testing.T, d *capdir.Dir, i int) []byte {
	t.Helper()
	b, err := d.Body(d.Requests[i])
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func decoded(t *testing.T, body []byte) any {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		t.Fatalf("a body does not parse: %v", err)
	}
	return v
}

// at is the value at a JSON pointer.
func valueAt(doc any, pointer string) (any, bool) {
	if pointer == "" {
		return doc, true
	}
	for _, step := range strings.Split(pointer[1:], "/") {
		step = strings.ReplaceAll(strings.ReplaceAll(step, "~1", "/"), "~0", "~")
		switch v := doc.(type) {
		case map[string]any:
			var ok bool
			if doc, ok = v[step]; !ok {
				return nil, false
			}
		case []any:
			i, err := strconv.Atoi(step)
			if err != nil || i < 0 || i >= len(v) {
				return nil, false
			}
			doc = v[i]
		default:
			return nil, false
		}
	}
	return doc, true
}

func stringAt(t *testing.T, doc any, pointer string) string {
	t.Helper()
	v, ok := valueAt(doc, pointer)
	s, isString := v.(string)
	if !ok || !isString {
		t.Fatalf("no string at %s", pointer)
	}
	return s
}

// bodyAt is the decoded body of the line at place i.
func bodyAt(t *testing.T, d *capdir.Dir, i int) any {
	t.Helper()
	return decoded(t, bodyOf(t, d, i))
}

// sameLines requires the output to hold the input's lines one for one, as a run with logs kept does.
func sameLines(t *testing.T, din, dout *capdir.Dir) {
	t.Helper()
	if len(din.Requests) != len(dout.Requests) {
		t.Fatalf("the output has %d lines, the input %d", len(dout.Requests), len(din.Requests))
	}
}

// files is every regular file under dir by its path relative to dir.
func files(t *testing.T, dir string) map[string][]byte {
	t.Helper()
	out := map[string][]byte{}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		data, err := os.ReadFile(p)
		rel, _ := filepath.Rel(dir, p)
		out[filepath.ToSlash(rel)] = data
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// texts is what a file is searched in: its bytes and, where it is JSON or JSON lines, each decoded string and
// member name, so an escape never hides a value.
func texts(data []byte) []string {
	out := []string{string(data)}
	dec := json.NewDecoder(bytes.NewReader(data))
	for {
		tok, err := dec.Token()
		if err != nil {
			return out
		}
		if s, ok := tok.(string); ok {
			out = append(out, s)
		}
	}
}

// withoutNames is each file with every member name left out, and every links.jsonl and volatile.json pointer,
// which names members: the output keeps member names as they are, and reports each original in one. A file
// that is not JSON stays whole.
func withoutNames(t *testing.T, all map[string][]byte) map[string][]byte {
	t.Helper()
	out := map[string][]byte{}
	for name, data := range all {
		d := jsontext.NewDecoder(bytes.NewReader(data), jsontext.AllowDuplicateNames(true), jsontext.AllowInvalidUTF8(true))
		var values []string
		member, ok := "", true
		for {
			tok, err := d.ReadToken()
			if err == io.EOF {
				break
			}
			if err != nil {
				ok = false
				break
			}
			if tok.Kind() != '"' {
				continue
			}
			k, n := d.StackIndex(d.StackDepth())
			switch {
			case k == '{' && n%2 == 1:
				member = tok.String()
			case member == "pointer" && (name == "links.jsonl" || name == "volatile.json"):
			default:
				values = append(values, tok.String())
			}
		}
		if !ok {
			out[name] = data
			continue
		}
		joined, err := json.Marshal(values)
		if err != nil {
			t.Fatal(err)
		}
		out[name] = joined
	}
	return out
}

// pinnedPath holds the planted fixture's own findings, by file, pointer, offset and matcher: what it is reported for with
// nothing planted in it, its keep properties' shapes, its bodies that are not JSON, the originals its member names
// and paths keep. A change to the tool that changes them shows as a change to this file.
var pinnedPath = "testdata/own-findings.jsonl"

// slimPinnedPath holds the slim fixture's own findings, as pinnedPath holds the planted fixture's.
var slimPinnedPath = "testdata/own-findings-slim.jsonl"

var updatePinned = flag.Bool("update-own-findings", false, "write the fixtures' own findings to "+pinnedPath+" and "+
	slimPinnedPath)

// pinned are the planted fixture's own findings as waivers, the file written anew under -update-own-findings.
func pinned(t *testing.T) []waiverLine {
	t.Helper()
	return ownFindings(t, pinnedPath, plantedBuild)
}

// ownFindings are the waivers held at pinnedPath for the fixture build makes, written anew under -update-own-findings.
func ownFindings(t *testing.T, pinnedPath string, build func(*testing.T) (string, fixtures.Manifest)) []waiverLine {
	t.Helper()
	if *updatePinned {
		in, _ := build(t)
		out, _ := sanitized(t, in, testKey)
		var lines []waiverLine
		for _, f := range reportOf(t, out).Findings {
			lines = append(lines, waiverFor(f, "the fixture's own"))
		}
		if err := os.WriteFile(pinnedPath, []byte(waivers(lines...)), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	data, err := os.ReadFile(pinnedPath)
	if err != nil {
		t.Fatal(err)
	}
	var out []waiverLine
	for i, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		var w waiverLine
		if i == 0 && line != `{"waivers": 2}` {
			t.Errorf("%s is not a waiver file of version 2: write it anew with -update-own-findings", pinnedPath)
		}
		if i > 0 {
			if err := json.Unmarshal([]byte(line), &w); err != nil {
				t.Fatal(err)
			}
			out = append(out, w)
		}
	}
	return out
}

// pinnedWaivers is a waiver file of the planted fixture's own findings.
func pinnedWaivers(t *testing.T) string {
	t.Helper()
	return writeTemp(t, "own.jsonl", waivers(pinned(t)...))
}

// unshifted is a links.jsonl finding's pointer with its line as it was before the line added at index added,
// which moved every line after it down one.
func unshifted(file, pointer string, added int) string {
	if file != "links.jsonl" || added < 0 {
		return pointer
	}
	line, rest, _ := strings.Cut(pointer[1:], "/")
	if n, err := strconv.Atoi(line); err == nil && n > added {
		return "/" + strconv.Itoa(n-1) + "/" + rest
	}
	return pointer
}

// keptNamesReported holds that each planted value the input holds as a member name, which the output keeps,
// is reported in the file that keeps it. A name the output rewrites, as capture.json's host state keys are, leaves
// nothing to report there.
func keptNamesReported(t *testing.T, m fixtures.Manifest, out string) {
	t.Helper()
	r := reportOf(t, out)
	have := files(t, out)
	for _, e := range m {
		for _, p := range e.Positions {
			data, ok := have[p.File]
			if !ok || !p.Key || !bytes.Contains(bytes.ToLower(data), []byte(strings.ToLower(e.Value))) {
				continue
			}
			if !slices.ContainsFunc(r.Findings, func(f reportFinding) bool { return f.File == p.File && keptOf(f, e) }) {
				t.Errorf("the member name %s in %s, which the output keeps, is not reported", p.Pointer, p.File)
			}
		}
	}
	// A pointer names members, so it keeps what they keep, and is reported in its own file.
	d := openCapture(t, out)
	var pointers [][2]string
	for n, l := range d.Links {
		pointers = append(pointers, [2]string{"links.jsonl", fmt.Sprintf("/%d/pointer %s", n, l.Pointer)})
	}
	for _, res := range d.Volatile.Resources {
		for _, c := range res.Changes {
			pointers = append(pointers, [2]string{"volatile.json", c.Pointer})
		}
	}
	for _, e := range m {
		for _, p := range pointers {
			if strings.Contains(strings.ToLower(p[1]), strings.ToLower(e.Value)) &&
				!slices.ContainsFunc(r.Findings, func(f reportFinding) bool { return f.File == p[0] && keptOf(f, e) }) {
				t.Errorf("%s keeps a planted value in a pointer, %s, with no finding there", p[0], p[1])
			}
		}
	}
}

// keptOf says whether f reports an original of e's class that the output keeps.
func keptOf(f reportFinding, e fixtures.Entry) bool {
	return f.Kind == "kept" && f.Matcher == "kept-"+string(e.Class)
}

// notations is every form a planted value is searched for in: the manifest's, and for a certificate its other
// fingerprints too, colon-separated and bare, and its first line of base64.
func notations(t *testing.T, e fixtures.Entry) []string {
	t.Helper()
	out := slices.Clone(e.Notations)
	if e.Class != identity.Cert {
		return out
	}
	block, _ := pem.Decode([]byte(e.Value))
	if block == nil {
		t.Fatal("the planted certificate is not PEM")
	}
	s1, s384, s512 := sha1.Sum(block.Bytes), sha512.Sum384(block.Bytes), sha512.Sum512(block.Bytes)
	for _, fp := range [][]byte{s1[:], s384[:], s512[:]} {
		bare := hex.EncodeToString(fp)
		out = append(out, bare, colonPairs(bare))
	}
	lines := strings.Split(e.Value, "\n")
	return append(out, lines[1])
}

func colonPairs(bare string) string {
	var pairs []string
	for i := 0; i+1 < len(bare); i += 2 {
		pairs = append(pairs, bare[i:i+2])
	}
	return strings.Join(pairs, ":")
}

// found lists, per planted value but timestamps, which the default run keeps, where any of its notations is
// found in files, case aside.
func found(t *testing.T, m fixtures.Manifest, files map[string][]byte) map[string][]string {
	t.Helper()
	out := map[string][]string{}
	for name, data := range files {
		var lowered []string
		for _, s := range texts(data) {
			lowered = append(lowered, strings.ToLower(s))
		}
		for _, e := range m {
			if e.Class == identity.Timestamp {
				continue
			}
			for _, n := range notations(t, e) {
				if slices.ContainsFunc(lowered, func(s string) bool { return strings.Contains(s, strings.ToLower(n)) }) {
					out[e.Value] = append(out[e.Value], name)
					break
				}
			}
		}
	}
	return out
}

// requireAllFound is the control for a search: every planted value but timestamps is found in the input.
func requireAllFound(t *testing.T, m fixtures.Manifest, in string) {
	t.Helper()
	hits := found(t, m, files(t, in))
	for _, e := range m {
		if e.Class != identity.Timestamp && len(hits[e.Value]) == 0 {
			t.Fatalf("the search does not find planted %s %q in the input", e.Class, e.Value)
		}
	}
}

// withReport is the output's files and its report, as one set to search.
func withReport(t *testing.T, out string) map[string][]byte {
	t.Helper()
	all := files(t, out)
	report, err := os.ReadFile(defaultReport(out))
	if err != nil {
		t.Fatal(err)
	}
	all["(report)"] = report
	return all
}

// positions are where the manifest put value.
func positions(t *testing.T, m fixtures.Manifest, value string) []fixtures.Position {
	t.Helper()
	for _, e := range m {
		if e.Value == value {
			return e.Positions
		}
	}
	t.Fatalf("%q is not planted", value)
	return nil
}

// fileLine is the place of the line whose body is file.
func fileLine(t *testing.T, d *capdir.Dir, file string) int {
	t.Helper()
	for i, r := range d.Requests {
		if r.Body != nil && r.Body.File == file {
			return i
		}
	}
	t.Fatalf("no line has the body %s", file)
	return -1
}

// bodyPosition is the first body position of value whose pointer ends with suffix.
func bodyPosition(t *testing.T, m fixtures.Manifest, value, suffix string) fixtures.Position {
	t.Helper()
	for _, p := range positions(t, m, value) {
		if strings.HasPrefix(p.File, "bodies/") && !p.Key && strings.HasSuffix(p.Pointer, suffix) {
			return p
		}
	}
	t.Fatalf("%q has no body position at a pointer ending %s", value, suffix)
	return fixtures.Position{}
}

// pair is the string at value's bodyPosition in the input and at the same place in an output that kept every
// line.
func pair(t *testing.T, m fixtures.Manifest, din, dout *capdir.Dir, value, suffix string) (in, out string) {
	t.Helper()
	sameLines(t, din, dout)
	p := bodyPosition(t, m, value, suffix)
	i := fileLine(t, din, p.File)
	return stringAt(t, bodyAt(t, din, i), p.Pointer), stringAt(t, bodyAt(t, dout, i), p.Pointer)
}

// sameShape holds when p has o's length, a letter of o's case where o has one, a digit where o has one, and
// o's byte elsewhere.
func sameShape(o, p string) bool {
	if len(o) != len(p) {
		return false
	}
	for i := range len(o) {
		a, b := o[i], p[i]
		switch {
		case a >= 'A' && a <= 'Z':
			if b < 'A' || b > 'Z' {
				return false
			}
		case a >= 'a' && a <= 'z':
			if b < 'a' || b > 'z' {
				return false
			}
		case a >= '0' && a <= '9':
			if b < '0' || b > '9' {
				return false
			}
		case a != b:
			return false
		}
	}
	return true
}

// sameHex holds when p has o's length and separators, a hex digit wherever o has one, and letters only in
// the case o's letters are written in.
func sameHex(o, p string) bool {
	if len(o) != len(p) {
		return false
	}
	isHex := func(c byte) bool { return strings.IndexByte("0123456789abcdefABCDEF", c) >= 0 }
	for i := range len(o) {
		if isHex(o[i]) != isHex(p[i]) || !isHex(o[i]) && o[i] != p[i] {
			return false
		}
	}
	lower, upper := strings.ContainsAny(o, "abcdef"), strings.ContainsAny(o, "ABCDEF")
	return (!lower || !strings.ContainsAny(p, "ABCDEF")) && (!upper || !strings.ContainsAny(p, "abcdef"))
}

func hexDigits(s string) string {
	return strings.Map(func(r rune) rune {
		if strings.ContainsRune("0123456789abcdefABCDEF", r) {
			return r
		}
		return -1
	}, s)
}

// unresolved lists each fetched link whose key no line requested, or whose pointer does not lead to its raw
// form in the body it came from.
func unresolved(t *testing.T, d *capdir.Dir) []string {
	t.Helper()
	return unresolvedBut(t, d, func(string) bool { return false })
}

// verbatimURL says whether url, sanitized or not, names a schema or registry document, which no rule reads and
// whose bytes change only where an original stands; the collections that hold them are swept like any resource.
func verbatimURL(url string) bool {
	return strings.HasSuffix(url, "/v1/$metadata") || strings.HasSuffix(url, "/v1/odata") ||
		strings.Contains(url, "/v1/Registries/") || strings.Contains(url, "/v1/JsonSchemas/") ||
		strings.Contains(url, "/v1/Schemas/")
}

// unresolvedBut is unresolved, but a link found in a body for which skip holds is held to its key alone.
func unresolvedBut(t *testing.T, d *capdir.Dir, skip func(from string) bool) []string {
	t.Helper()
	urls := map[string]int{}
	for i, r := range d.Requests {
		if _, seen := urls[r.URL]; !seen && r.Method == "GET" && r.Body != nil && strings.HasSuffix(r.Body.File, ".json") {
			urls[r.URL] = i
		}
	}
	requested := map[string]bool{}
	for _, r := range d.Requests {
		requested[r.URL] = true
		if sameResource(r.URL, "/redfish/v1") {
			requested["/redfish/v1"], requested["/redfish/v1/"] = true, true
		}
	}
	bodies := map[int]any{}
	var bad []string
	for n, l := range d.Links {
		if l.Action != "fetched" {
			continue
		}
		i, ok := urls[l.From]
		if !requested[l.Key] || !ok {
			bad = append(bad, fmt.Sprintf("link %d: %s from %s", n+1, l.Key, l.From))
			continue
		}
		if skip(l.From) {
			continue
		}
		if bodies[i] == nil {
			bodies[i] = bodyAt(t, d, i)
		}
		if v, ok := valueAt(bodies[i], l.Pointer); !ok || v != l.Raw {
			bad = append(bad, fmt.Sprintf("link %d: %s at %s in %s", n+1, l.Raw, l.Pointer, l.From))
		}
	}
	return bad
}

// copyTree copies a directory, modes kept.
func copyTree(t *testing.T, from string) string {
	t.Helper()
	to := filepath.Join(t.TempDir(), filepath.Base(from))
	err := filepath.WalkDir(from, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(from, p)
		info, err := d.Info()
		if err != nil {
			return err
		}
		if d.IsDir() {
			return os.Mkdir(filepath.Join(to, rel), info.Mode().Perm())
		}
		src, err := os.Open(p)
		if err != nil {
			return err
		}
		defer src.Close()
		dst, err := os.OpenFile(filepath.Join(to, rel), os.O_WRONLY|os.O_CREATE|os.O_EXCL, info.Mode().Perm())
		if err != nil {
			return err
		}
		_, err = io.Copy(dst, src)
		return errors.Join(err, dst.Close())
	})
	if err != nil {
		t.Fatal(err)
	}
	return to
}

// editLine rewrites line i of requests.jsonl with f.
func editLine(t *testing.T, dir string, i int, f func(string) string) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, "requests.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.SplitAfter(string(data), "\n")
	lines[i] = f(lines[i])
	if err := os.WriteFile(filepath.Join(dir, "requests.jsonl"), []byte(strings.Join(lines, "")), 0o600); err != nil {
		t.Fatal(err)
	}
}

// replaceOnce replaces old, which must occur, once.
func replaceOnce(t *testing.T, s, old, repl string) string {
	t.Helper()
	if !strings.Contains(s, old) {
		t.Fatalf("%q is not where it was written", old)
	}
	return strings.Replace(s, old, repl, 1)
}

// editBody rewrites the body of line i with f, and keeps the line's length, hash and Content-Length true to the
// new bytes, as capture would have written them.
func editBody(t *testing.T, dir string, i int, f func([]byte) []byte) {
	t.Helper()
	d := openCapture(t, dir)
	r := d.Requests[i]
	changed := string(f(bodyOf(t, d, i)))
	if err := os.WriteFile(filepath.Join(dir, r.Body.File), []byte(changed), 0o600); err != nil {
		t.Fatal(err)
	}
	editLine(t, dir, i, func(line string) string {
		line = replaceOnce(t, line, fmt.Sprintf(`"len":%d,"sha256":%q`, r.Body.Len, r.Body.SHA256),
			fmt.Sprintf(`"len":%d,"sha256":%q`, len(changed), sum(changed)))
		return replaceOnce(t, line, fmt.Sprintf(`["Content-Length",%q]`, strconv.Itoa(r.Body.Len)),
			fmt.Sprintf(`["Content-Length",%q]`, strconv.Itoa(len(changed))))
	})
}

// insertMembers adds members first in the body of the first line for url.
func insertMembers(t *testing.T, dir, url string, members ...[2]string) {
	t.Helper()
	var add []string
	for _, m := range members {
		v, _ := json.Marshal(m[1])
		add = append(add, strconv.Quote(m[0])+":"+string(v))
	}
	editBody(t, dir, lineOf(t, openCapture(t, dir), url), func(body []byte) []byte {
		after, ok := bytes.CutPrefix(bytes.TrimLeft(body, " \t\r\n"), []byte("{"))
		if !ok {
			t.Fatalf("the body of %s is not an object", url)
		}
		return []byte("{" + strings.Join(add, ",") + "," + string(after))
	})
}

// insertArray adds member, an array of values, first in the body of the first line for url.
func insertArray(t *testing.T, dir, url, member string, values []string) {
	t.Helper()
	raw, err := json.Marshal(values)
	if err != nil {
		t.Fatal(err)
	}
	editBody(t, dir, lineOf(t, openCapture(t, dir), url), func(body []byte) []byte {
		after, ok := bytes.CutPrefix(bytes.TrimLeft(body, " \t\r\n"), []byte("{"))
		if !ok {
			t.Fatalf("the body of %s is not an object", url)
		}
		return []byte("{" + strconv.Quote(member) + ":" + string(raw) + "," + string(after))
	})
}

// argAt is the pointer of element i of a residue array, as both tools show it.
func argAt(i int) string { return fmt.Sprintf("%q", "/"+residueArray+"/"+strconv.Itoa(i)) }

// headerAt is the place of the first response header of line i named name.
func headerAt(t *testing.T, r capdir.Request, name string) int {
	t.Helper()
	for k, h := range r.RespHeaders {
		if h[0] == name {
			return k
		}
	}
	t.Fatalf("line %d has no %s header", r.Seq, name)
	return -1
}

var segment = regexp.MustCompile(`[^/<>;#?\s"]+`)

// segmentMap pairs each path segment of an @odata.id in the input's bodies with the one at its place in the
// output, which kept every line; a segment given two pseudonyms is an error.
func segmentMap(t *testing.T, din, dout *capdir.Dir) map[string]string {
	t.Helper()
	sameLines(t, din, dout)
	m := map[string]string{}
	var walk func(a, b any)
	walk = func(a, b any) {
		switch a := a.(type) {
		case map[string]any:
			bm, _ := b.(map[string]any)
			for k, v := range a {
				if s, ok := v.(string); ok && k == "@odata.id" {
					o, _ := bm[k].(string)
					x, y := strings.Split(s, "/"), strings.Split(o, "/")
					for n := range x {
						if n < len(y) && x[n] != y[n] && len(x) == len(y) {
							if was, seen := m[x[n]]; seen && was != y[n] {
								t.Errorf("segment %q became %q and %q", x[n], was, y[n])
							}
							m[x[n]] = y[n]
						}
					}
				}
				walk(v, bm[k])
			}
		case []any:
			bl, _ := b.([]any)
			for n, v := range a {
				if n < len(bl) {
					walk(v, bl[n])
				}
			}
		}
	}
	for i, r := range din.Requests {
		if r.Body != nil && strings.HasSuffix(r.Body.File, ".json") && dout.Requests[i].Body != nil {
			walk(bodyAt(t, din, i), bodyAt(t, dout, i))
		}
	}
	return m
}

// linkSegments adds to m the path segments the links' keys rename, holding that each is renamed one way across
// the bodies and the links: a key may hold a segment no body's @odata.id does, as an action's target does.
func linkSegments(t *testing.T, m map[string]string, din, dout *capdir.Dir) map[string]string {
	t.Helper()
	if len(din.Links) != len(dout.Links) {
		t.Fatalf("%d links, want the input's %d", len(dout.Links), len(din.Links))
	}
	for i, l := range din.Links {
		x, y := strings.Split(l.Key, "/"), strings.Split(dout.Links[i].Key, "/")
		for n := range x {
			if len(x) != len(y) || x[n] == y[n] {
				continue
			}
			if was, seen := m[x[n]]; seen && was != y[n] {
				t.Errorf("segment %q became %q and %q", x[n], was, y[n])
			}
			m[x[n]] = y[n]
		}
	}
	return m
}

// mapped is s with each path segment the map holds replaced.
func mapped(m map[string]string, s string) string {
	return segment.ReplaceAllStringFunc(s, func(seg string) string {
		if v, ok := m[seg]; ok {
			return v
		}
		return seg
	})
}

// bodiesHolding are the output bodies with member at their top level.
func bodiesHolding(t *testing.T, out, member string) []string {
	t.Helper()
	d := openCapture(t, out)
	var files []string
	for i, r := range d.Requests {
		if r.Body == nil || !strings.HasSuffix(r.Body.File, ".json") {
			continue
		}
		if _, ok := valueAt(bodyAt(t, d, i), "/"+member); ok {
			files = append(files, r.Body.File)
		}
	}
	if len(files) == 0 {
		t.Fatalf("no output body holds %s", member)
	}
	return files
}
