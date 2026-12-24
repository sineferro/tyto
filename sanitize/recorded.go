// SPDX-License-Identifier: BSD-3-Clause

package sanitize

import (
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"syscall"

	"github.com/sineferro/tyto/internal/exit"
	"github.com/sineferro/tyto/internal/rules"
)

// maxReport bounds what is read of a report, for the rule files it lists. The list comes after the findings, which
// the read streams past, so the bound is what a run writes: at most maxFindings findings, each well under a KiB as
// the report holds it.
const maxReport = maxFindings << 10

// maxRecorded is base and the most files a run may name.
const maxRecorded = 17

var (
	errReport = errors.New("the report is not usable")
	hexSum    = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// recordedRules are the rule files the report beside the output at in lists, base first, and whether there is one. An
// output made with its report elsewhere has none beside it.
func recordedRules(in string) ([]rules.Info, bool, error) {
	abs, err := filepath.Abs(in)
	if err != nil {
		return nil, false, errReport
	}
	f, err := os.OpenFile(abs+reportSuffix, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, errReport
	}
	defer f.Close()
	if info, err := f.Stat(); err != nil || !info.Mode().IsRegular() {
		return nil, false, errReport
	}
	files, err := readRecorded(io.LimitReader(f, maxReport))
	return files, err == nil, err
}

// readRecorded is the rule files of the report r holds, if it lists them as a run does.
func readRecorded(r io.Reader) ([]rules.Info, error) {
	files, err := listedRules(json.NewDecoder(r))
	if err != nil || !plausible(files) {
		return nil, errReport
	}
	return files, nil
}

// listedRules is the value of the report's rules member, found without holding the members around it.
func listedRules(dec *json.Decoder) ([]rules.Info, error) {
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return nil, errReport
	}
	var files []rules.Info
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return nil, err
		}
		if key == "rules" {
			files = nil
			err = dec.Decode(&files)
		} else {
			err = skipValue(dec)
		}
		if err != nil {
			return nil, err
		}
	}
	return files, nil
}

// skipValue reads the next value of dec and drops it.
func skipValue(dec *json.Decoder) error {
	for depth := 0; ; {
		tok, err := dec.Token()
		if err != nil {
			return err
		}
		if d, ok := tok.(json.Delim); ok {
			if d == '{' || d == '[' {
				depth++
			} else {
				depth--
			}
		}
		if depth == 0 {
			return nil
		}
	}
}

// plausible says whether files are as a run lists them: base first, then files of valid names, each once, with a version
// and the digest of its bytes.
func plausible(files []rules.Info) bool {
	if len(files) == 0 || len(files) > maxRecorded || files[0].Name != "base" {
		return false
	}
	for i, f := range files {
		if !rules.ValidName(f.Name) || f.Version < 1 || !hexSum.MatchString(f.SHA256) ||
			slices.ContainsFunc(files[:i], func(o rules.Info) bool { return o.Name == f.Name }) {
			return false
		}
	}
	return true
}

// heldTo refuses a set whose named files are not the ones the report lists, in its order, each with the digest listed,
// naming the first file that differs. Base is not held to it: a tyto upgrade changes base, and base cannot be named.
func heldTo(set *rules.Set, recorded []rules.Info) error {
	named, listed := set.Files()[1:], recorded[1:]
	for i := range max(len(named), len(listed)) {
		switch {
		case i >= len(named):
			return exit.Usagef("rule file %s is left out of --rules, though the report lists it", listed[i].Name)
		case i >= len(listed) || listed[i].Name != named[i].Name:
			return exit.Usagef("rule file %s is not the one the report lists there", named[i].Name)
		case listed[i].SHA256 != named[i].SHA256:
			return exit.Usagef("rule file %s differs from the one the report lists", named[i].Name)
		}
	}
	return nil
}
