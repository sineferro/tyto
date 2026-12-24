// SPDX-License-Identifier: BSD-3-Clause

package machines

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"

	"github.com/sineferro/tyto/internal/marker"
)

// RackmountName is the machine made from the vendored DMTF public-rackmount1 mockup. Its file is not kept in the test
// roost: Own is a copy of the roost with it added.
const RackmountName = "public-rackmount1"

const rackmountHead = `# The DMTF public-rackmount1 mockup as a machine: one resource per index.json, each body as the
# mockup holds it, and $metadata as text. Generated from the vendored mockup (testing/testdata/dmtf) for the
# tests, and not committed: do not edit. Each body is one line, so the file stays under the machine-file cap.
# The mockup was written by hand, so a reading it copies into another resource may disagree with its source sensor, and
# a round trip of it is held to the rules a real capture gets, not to every byte.
apiVersion: tyto/v1
kind: Machine
family: dmtf
platformId: public-rackmount1
styles:
  bmc:
    contentType: application/json
    headers:
      - [Content-Type, "${type}"]
      - [Content-Length, "${length}"]
      - [Allow, "${allow}"]
      - [OData-Version, "4.0"]
      - [Date, "${date}"]
errors:
  error:
    contentType: application/json
    headers: [[Content-Type, "${type}"], [Content-Length, "${length}"], [OData-Version, "4.0"], [Date, "${date}"]]
answers:
  missing: [{under: "", form: error}]
resources:
`

var versioned = regexp.MustCompile(`^#([A-Za-z0-9]+)\.(v[0-9]+_[0-9]+_[0-9]+)\.([A-Za-z0-9]+)$`)

// rackmount is the machine file of the mockup in dir: one resource for each index.json, in path order, and its
// $metadata as text. A body that names a versioned schema is built as it; a message registry file is a document, so it
// is not.
func rackmount(dir string) ([]byte, error) {
	files := map[string]string{}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		rel = filepath.ToSlash(rel)
		if d.Name() == "index.json" || rel == "$metadata/index.xml" {
			at := "/redfish/v1"
			if d := path.Dir(rel); d != "." {
				at += "/" + d
			}
			files[at] = p
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	var out bytes.Buffer
	out.WriteString(rackmountHead)
	paths := make([]string, 0, len(files))
	for p := range files {
		paths = append(paths, p)
	}
	slices.Sort(paths)
	for _, p := range paths {
		raw, err := os.ReadFile(files[p])
		if err != nil {
			return nil, err
		}
		fmt.Fprintf(&out, "  - path: %q\n    style: bmc\n    allow: GET\n", p)
		if strings.HasSuffix(files[p], ".xml") {
			text, _ := quote(string(raw))
			fmt.Fprintf(&out, "    contentType: application/xml\n    text: %s\n", text)
			continue
		}
		var head struct {
			Type string `json:"@odata.type"`
		}
		if err := json.Unmarshal(raw, &head); err != nil {
			return nil, fmt.Errorf("%s: %w", p, err)
		}
		if m := versioned.FindStringSubmatch(head.Type); m != nil && m[1] == m[3] && m[1] != "MessageRegistry" {
			fmt.Fprintf(&out, "    build: %s\n    version: %s\n", m[1], m[2])
		}
		out.WriteString("    body: ")
		if err := oneLine(&out, raw); err != nil {
			return nil, fmt.Errorf("%s: %w", p, err)
		}
		out.WriteByte('\n')
	}
	return out.Bytes(), nil
}

func quote(s string) (string, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	err := enc.Encode(s)
	return strings.TrimSuffix(b.String(), "\n"), err
}

// oneLine writes the JSON in raw on one line, its members in order and its numbers as written.
func oneLine(w *bytes.Buffer, raw []byte) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := value(w, dec); err != nil {
		return err
	}
	if _, err := dec.Token(); err != io.EOF {
		return errors.New("more than one value")
	}
	return nil
}

func value(w *bytes.Buffer, dec *json.Decoder) error {
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	switch v := tok.(type) {
	case json.Delim:
		closing := map[json.Delim]string{'{': "}", '[': "]"}[v]
		w.WriteString(v.String())
		for i := 0; dec.More(); i++ {
			if i > 0 {
				w.WriteString(", ")
			}
			if v == '{' {
				key, err := dec.Token()
				if err != nil {
					return err
				}
				q, _ := quote(key.(string))
				w.WriteString(q + ": ")
			}
			if err := value(w, dec); err != nil {
				return err
			}
		}
		if _, err := dec.Token(); err != nil {
			return err
		}
		w.WriteString(closing)
	case string:
		q, err := quote(v)
		w.WriteString(q)
		return err
	case json.Number:
		w.WriteString(v.String())
	case bool:
		fmt.Fprint(w, v)
	case nil:
		w.WriteString("null")
	}
	return nil
}

// roostPrefix names the directories testRoost makes, each followed by the pid of the process that made it.
const roostPrefix = "tyto-test-roost-"

// testRoost is the test roost with the rackmount machine in it, made once for the process in a directory of its own
// under the temp directory, and made read-only so that no case changes what the next one reads. Each process makes its
// own, which is removed once it has ended, and removes those that ended processes still left.
var testRoost = sync.OnceValues(func() (string, error) {
	prune(os.TempDir())
	dir, err := made(os.TempDir(), own(), filepath.Join(own(), "..", "testdata", "dmtf", RackmountName))
	if err != nil {
		return "", err
	}
	if err := reap(dir); err != nil {
		return "", errors.Join(err, removeTree(dir))
	}
	return dir, nil
})

// reaper is held open for the life of the process: its closing is what starts the removal.
var reaper io.Closer

// reap has dir removed once this process has ended, however it ends, since not every test binary that reads it has a
// TestMain to do so. The reaper has the process's standard error, so that whoever reads that to its end waits for the
// removal, and a session of its own, so that an interrupt of the run does not end it first.
func reap(dir string) error {
	//nolint:gosec // a fixed script, its one argument a directory this process made
	cmd := exec.Command("/bin/sh", "-c", `read -r _; chmod -R u+w "$1"; rm -rf "$1"`, "sh", dir)
	cmd.Env = []string{"PATH=/usr/bin:/bin"}
	cmd.Stderr = os.Stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	held, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	reaper = held
	return nil
}

// made is a new directory under parent holding the files of the roost at roostDir that git does not ignore and the
// machine made of the mockup, every file and directory in it read-only. Ignored files are left out, since tyto treats
// them as raw data; a raw capture directory or a marker the listing holds anyway is refused.
func made(parent, roostDir, mockup string) (string, error) {
	machine, err := rackmount(mockup)
	if err != nil {
		return "", err
	}
	//nolint:gosec // a fixed command, its one argument the test roost's directory
	list, err := exec.Command("git", "-C", roostDir, "ls-files", "-z", "--cached", "--others", "--exclude-standard").Output()
	if err != nil {
		return "", fmt.Errorf("machines: git cannot list the test roost: %w", err)
	}
	src, err := os.OpenRoot(roostDir)
	if err != nil {
		return "", err
	}
	defer src.Close()
	dir, err := os.MkdirTemp(parent, fmt.Sprintf("%s%d-", roostPrefix, os.Getpid()))
	if err != nil {
		return "", err
	}
	dir = filepath.Clean(dir)
	files := map[string][]byte{"machines/" + RackmountName + ".yaml": machine}
	for rel := range strings.SplitSeq(strings.TrimSuffix(string(list), "\x00"), "\x00") {
		if rel == "" {
			continue
		}
		if strings.Contains("/"+rel, "/captures/raw/") || path.Base(rel) == marker.Name {
			err = fmt.Errorf("machines: the test roost holds raw data at %s", rel)
			break
		}
		body, rerr := src.ReadFile(rel)
		if errors.Is(rerr, fs.ErrNotExist) {
			continue // tracked, and deleted from the work tree
		}
		if err = rerr; err != nil {
			break
		}
		files[rel] = body
	}
	if err == nil {
		err = written(dir, files)
	}
	if err != nil {
		return "", errors.Join(err, removeTree(dir))
	}
	return dir, nil
}

// written writes files under dir, then makes each read-only, directories last. It reaches them through dir opened as a
// root, so that no name, and no way of writing dir, has it change a mode outside dir.
func written(dir string, files map[string][]byte) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	dirs := map[string]bool{".": true}
	for rel, body := range files {
		if !fs.ValidPath(rel) {
			return fmt.Errorf("machines: %q names no file of the test roost", rel)
		}
		if err := root.MkdirAll(path.Dir(rel), 0o700); err != nil {
			return err
		}
		if err := root.WriteFile(rel, body, 0o400); err != nil {
			return err
		}
		for d := path.Dir(rel); !dirs[d]; d = path.Dir(d) {
			dirs[d] = true
		}
	}
	for d := range dirs {
		if err := root.Chmod(d, 0o500); err != nil {
			return err
		}
	}
	return nil
}

// prune removes the roosts under parent that testRoost made in processes that have ended.
func prune(parent string) {
	found, _ := filepath.Glob(filepath.Join(parent, roostPrefix+"*"))
	for _, dir := range found {
		pid, _, _ := strings.Cut(strings.TrimPrefix(filepath.Base(dir), roostPrefix), "-")
		if n, err := strconv.Atoi(pid); err == nil && n > 0 && errors.Is(syscall.Kill(n, 0), syscall.ESRCH) {
			_ = removeTree(dir)
		}
	}
}

// removeTree removes a read-only tree testRoost made.
func removeTree(dir string) error {
	//nolint:gosec // a directory testRoost made
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err == nil && d.IsDir() {
			err = os.Chmod(p, 0o700) //nolint:gosec // its owner must write it to remove what it holds
		}
		return err
	})
	return os.RemoveAll(dir) //nolint:gosec // as above
}
