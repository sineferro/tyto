// SPDX-License-Identifier: BSD-3-Clause

package sanitize

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"slices"
	"strings"
	"syscall"

	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/internal/atrest"
	"github.com/sineferro/tyto/internal/config"
	"github.com/sineferro/tyto/internal/exit"
	"github.com/sineferro/tyto/internal/format/capdir"
	"github.com/sineferro/tyto/internal/rules"
	"github.com/sineferro/tyto/internal/yamlread"
)

func refusal(kind exit.Kind, msg string) error {
	return &exit.Error{Kind: kind, Err: errors.New(msg)}
}

// The commands' names, as the words of their runs begin once config.Program.Words names the program.
const (
	captureSanitize = "{program} capture sanitize"
	recordSanitize  = "{program} record sanitize"
	captureVerify   = "{program} capture verify"
)

const ruleHelp = "names of rule files, embedded in the binary or in the roost's sanitizer directory, comma-separated; " +
	"base is always applied"

// Flags are the capture sanitize command's settings, each read from its flag or the --config file, the key's path from
// {env}KEY too, and --config, read from the command line alone.
var Flags = []config.Flag{
	{Name: "in", Help: "a capture directory or directory of IPMI dumps; required"},
	{Name: "out", Help: "the output, in the input's form; default: staged in the roost and moved into it when clean"},
	{Name: "roost", Env: "{env}ROOST", Help: "the roost a default output goes into, required without --out, and whose " +
		"sanitizer directory holds the rule files --rules names"},
	{Name: "key", Env: "{env}KEY", Help: "a file of 32 random bytes, private to its owner, outside any git work tree; " +
		"optional: without it the run draws a key and throws it away, so its pseudonyms cannot be matched later"},
	{Name: "rules", Help: ruleHelp},
	{Name: "denylist", Where: config.Config, Help: "a file of words the residual scan reports, one per line"},
	{Name: "waivers", Where: config.Config, Help: "a file of waivers for residual findings"},
	{Name: "report", Help: "the report file; default <output name>.sanitize-report.json beside the output"},
	{Name: "keep-logs", Where: config.Config, Default: "false", Kind: config.Bool,
		Help: "keep log entries, swept in place, instead of dropping them"},
	{Name: "replace-oui", Where: config.Config, Default: "false", Kind: config.Bool,
		Help: "replace each MAC's OUI with 02:5A:5A"},
	{Name: "time-shift", Where: config.Config, Default: "0s", Kind: config.Duration,
		Help: "shift every timestamp by this duration"},
	{Name: "drop-etags", Where: config.Config, Default: "false", Kind: config.Bool,
		Help: "drop the ETag of each body the run changed, which hashes the original values"},
	{Name: "emit-map", Help: "a new directory for the identity map, which holds originals: git-ignored, outside the output"},
	{Name: "map-in", Help: "a directory holding the identity map of an earlier run, whose originals join the sweep"},
	{Name: "max-input", Where: config.Config, Default: maxInputDefault,
		Help: "the most bytes a capture directory's files and bodies may total; raises 4 GiB"},
	{Name: "max-body", Where: config.Config, Default: maxBodyDefault,
		Help: "the most bytes of one body of a capture directory; raises 64 MiB, up to 1 GiB"},
	{Name: "trace", Help: "a recorded trace directory taken with the input, sanitized with the same mapping"},
	{Name: "trace-out", Help: "the trace's output, a new directory; required with --trace"},
	{Name: "metrics", Help: "an exporter /metrics file taken with the input, sanitized with the same mapping"},
	{Name: "metrics-out", Help: "the metrics file's output, a new file; required with --metrics"},
	{Name: "config", Where: config.Alone, Help: "YAML file of flag values"},
}

// PairedFlags are the settings of a run on a trace or metrics file alone, each read as Flags' are.
var PairedFlags = append([]config.Flag{
	{Name: "trace", Help: "a recorded trace directory"},
	{Name: "trace-out", Help: "the trace's output, a new directory; required with --trace"},
	{Name: "metrics", Help: "an exporter /metrics file"},
	{Name: "metrics-out", Help: "the metrics file's output, a new file; required with --metrics"},
	{Name: "roost", Env: "{env}ROOST", Help: "the roost whose sanitizer directory holds the rule files --rules names"},
}, only("key", "rules", "denylist", "waivers", "report", "keep-logs", "replace-oui", "time-shift", "emit-map", "map-in",
	"max-input", "max-body", "config")...)

// only is the rows of Flags named, in the order of Flags.
func only(names ...string) []config.Flag {
	return slices.DeleteFunc(slices.Clone(Flags), func(f config.Flag) bool { return !slices.Contains(names, f.Name) })
}

// VerifyFlags are the capture verify command's, read from the command line alone.
var VerifyFlags = []config.Flag{
	{Name: "in", Help: "the sanitized output: a capture directory or directory of IPMI dumps; required"},
	{Name: "roost", Env: "{env}ROOST", Help: "the roost whose sanitizer directory holds the rule files the output was made with"},
	{Name: "rules", Help: ruleHelp + "; default: those the output's report lists"},
	{Name: "denylist", Help: "a file of words the residual scan reports, one per line"},
	{Name: "waivers", Help: "a file of waivers for residual findings"},
	{Name: "max-input", Default: maxInputDefault, Type: "bytes",
		Help: "the most bytes a capture directory's files and bodies may total; raises 4 GiB"},
	{Name: "max-body", Default: maxBodyDefault, Type: "bytes",
		Help: "the most bytes of one body of a capture directory; raises 64 MiB, up to 1 GiB"},
}

// Env is what the commands take from their process.
type Env = config.Env

// Main is the capture sanitize command, the run on a capture directory, given the flags set, by name. Its error carries the
// exit code (exit.Code).
func Main(env Env, set map[string]string) error {
	return sanitize(env, captureSanitize, set, clock.Real(), Flags, func(r *runner, s *settings) error {
		return r.capture(s, nil)
	})
}

// Paired is the record sanitize command, the run on a trace or metrics file alone, given the flags set, by name.
func Paired(env Env, set map[string]string) error {
	return sanitize(env, recordSanitize, set, clock.Real(), PairedFlags, (*runner).pairedOnly)
}

// Verify is the capture verify command, given the flags set, by name.
func Verify(env Env, set map[string]string) error {
	eff, err := env.Settings(VerifyFlags, set)
	if err != nil {
		return notRequired(env.Program.Words(captureVerify))
	}
	return verify(env, verification{Output{In: eff["in"].Val, Roost: eff["roost"].Val, Denylist: eff["denylist"].Val,
		Waivers: eff["waivers"].Val}, eff["rules"].Val, eff["max-input"].Val, eff["max-body"].Val})
}

// Output is a sanitized output and what it is verified with, each a path and, but for In, empty for none.
type Output struct {
	// In is a capture directory or directory of IPMI dumps.
	In string
	// Roost is the roost whose sanitizer directory holds the rule files the output's report lists.
	Roost string
	// Denylist and Waivers are a file of words to report and one of findings to pass.
	Denylist, Waivers string
}

// VerifyOutput scans o as Verify does with no more set, and prints nothing. Its error's kind is exit.Findings
// for a finding and exit.Usage for input it cannot use.
func VerifyOutput(o Output) error {
	return verify(Env{Stderr: io.Discard}, verification{Output: o, maxInput: maxInputDefault, maxBody: maxBodyDefault})
}

// verification is a verify with its settings resolved.
type verification struct {
	Output
	rules, maxInput, maxBody string
}

// ruleSet is base and the rule files named, comma-separated. A file is one embedded in the binary or one in the sanitizer
// directory of the roost at roostPath, never both; the roost is opened only when a file is named.
func ruleSet(names, roostPath string) (*rules.Set, error) {
	base, err := rules.Embedded("base")
	if err != nil {
		return nil, refusal(exit.Internal, "internal error")
	}
	files := []rules.File{base}
	if names != "" {
		named, err := namedFiles(strings.Split(names, ","), roostPath)
		if err != nil {
			return nil, err
		}
		files = append(files, named...)
	}
	set, err := rules.New(files...)
	if err != nil {
		return nil, exit.Usagef("rule file %s is refused", culprit(files))
	}
	return set, nil
}

// culprit is the name of the file that keeps files from loading together. A file is refused for itself and the files
// before it alone, so the shortest run of files that does not load ends with it.
func culprit(files []rules.File) string {
	for i := range files {
		if _, err := rules.New(files[:i+1]...); err != nil {
			return files[i].Name
		}
	}
	return files[len(files)-1].Name
}

func namedFiles(names []string, roostPath string) ([]rules.File, error) {
	var held fs.FS
	if roostPath != "" {
		r, _, err := openRoost(roostPath)
		if err != nil {
			return nil, err
		}
		defer r.Close()
		if held, err = r.Sanitizer(); err != nil {
			return nil, exit.Usagef("the roost's sanitizer directory is refused")
		}
	}
	for i := range names {
		names[i] = strings.TrimSpace(names[i])
	}
	var files []rules.File
	for i, n := range names {
		switch {
		case !rules.ValidName(n):
			return nil, exit.Usagef("a rule file is unknown")
		case n == "base":
			return nil, exit.Usagef("rule file base is always applied and cannot be named")
		case slices.Contains(names[:i], n):
			return nil, exit.Usagef("rule file %s is named twice", n)
		}
		f, err := resolveFile(n, held)
		if err != nil {
			return nil, err
		}
		files = append(files, f)
	}
	return files, nil
}

// resolveFile is the rule file name, from the binary or from held, the roost's sanitizer directory if it has one.
func resolveFile(name string, held fs.FS) (rules.File, error) {
	emb, errEmb := rules.Embedded(name)
	var rf rules.File
	errRoost := yamlread.ErrMissing
	if held != nil {
		rf, errRoost = rules.Read(held, name)
	}
	embMissing, roostMissing := errors.Is(errEmb, yamlread.ErrMissing), errors.Is(errRoost, yamlread.ErrMissing)
	switch {
	case embMissing && roostMissing:
		return rules.File{}, exit.Usagef("rule file %s is unknown", name)
	case !embMissing && !roostMissing:
		return rules.File{}, exit.Usagef("rule file %s is in the binary and in the roost", name)
	case embMissing && errRoost != nil, !embMissing && errEmb != nil:
		return rules.File{}, exit.Usagef("rule file %s is refused", name)
	case embMissing:
		return rf, nil
	}
	return emb, nil
}

// lists reads the denylist and the waivers, when given.
func lists(denylist, waiverFile string) (deny []string, waivers []Waiver, err error) {
	if deny, err = list(denylist, "denylist", ParseDenylist); err != nil {
		return nil, nil, err
	}
	waivers, err = list(waiverFile, "waiver file", ParseWaivers)
	return deny, waivers, err
}

func list[T any](path, what string, parse func([]byte) ([]T, error)) ([]T, error) {
	if path == "" {
		return nil, nil
	}
	data, err := atrest.ReadFile(path, maxList)
	if err != nil {
		return nil, exit.Usagef("the %s cannot be read", what)
	}
	out, err := parse(data)
	if err != nil {
		return nil, exit.Usagef("the %s is not as required", what)
	}
	return out, nil
}

func verify(env Env, v verification) (err error) {
	// A panic says no more than that the run failed.
	defer func() {
		if recover() != nil {
			err = refusal(exit.Internal, "internal error")
		}
	}()
	step("verify", v.In)
	if v.In == "" {
		return exit.Usagef("--in is required")
	}
	deny, waivers, err := lists(v.Denylist, v.Waivers)
	if err != nil {
		return err
	}
	lim, err := ceilings(v.maxInput, v.maxBody)
	if err != nil {
		return err
	}
	recorded, found, err := recordedRules(v.In)
	if err != nil {
		return exit.Usagef("the report beside --in is not usable")
	}
	names := v.rules
	if names == "" && found {
		var listed []string
		for _, f := range recorded[1:] {
			listed = append(listed, f.Name)
		}
		names = strings.Join(listed, ",")
	}
	set, err := ruleSet(names, v.Roost)
	if err != nil {
		return err
	}
	if found {
		if err := heldTo(set, recorded); err != nil {
			return err
		}
	}
	inR, err := resolve(v.In)
	if err != nil {
		return exit.Usagef("--in is not usable")
	}
	frm, err := detect(inR)
	if err != nil {
		return exit.Usagef("--in is no capture directory or IPMI directory")
	}
	// Said only once the input is one verify scans, so a refusal of --in stays the run's one line.
	name := env.Program.Words(captureVerify)
	if !found {
		fmt.Fprintf(env.Stderr, "%s: no report beside --in, so no rule file is held to its digest\n", name)
	}
	res, err := verifyScan(frm, inR, lim, set, deny, waivers)
	if errors.Is(err, errTooFindings) {
		return exit.Usagef("the input holds too many residual findings")
	}
	if errors.Is(err, capdir.ErrLimit) {
		return exit.Usagef("the input passes a limit")
	}
	var e *exit.Error
	if errors.As(err, &e) {
		return err
	}
	if err != nil {
		return exit.Usagef("the input is not an output it can scan")
	}
	open := 0
	for _, f := range res.findings {
		if !f.Waived {
			open++
			fmt.Fprintf(env.Stderr, "%s: finding in %q at %q\n", name, f.File, f.Pointer)
		}
	}
	if open > 0 {
		return refusal(exit.Findings, fmt.Sprintf("%d residual findings", open))
	}
	return nil
}

// verifyScan scans an output of form frm as sanitize scans what it writes.
func verifyScan(frm form, inR string, lim limits, set *rules.Set, deny []string, waivers []Waiver) (*scanResult, error) {
	if frm == formCapture {
		return scanTree(inR, lim, "output", set, deny, waivers, scanOptions{})
	}
	files, _, err := readIPMI(inR)
	if err != nil {
		return nil, err
	}
	return scanIPMI(files, deny, waivers, scanOptions{})
}

type reportDoc struct {
	Report int `json:"report"`
	Counts struct {
		Classes    map[string]int `json:"classes"`
		Types      map[string]int `json:"types"`
		Fallbacks  int            `json:"fallbacks"`
		Redacted   int            `json:"redacted"`
		ErrorPages int            `json:"errorPages"`
	} `json:"counts"`
	Drops         []map[string]string `json:"drops"`
	DroppedETags  []map[string]string `json:"droppedETags"`
	Findings      []finding           `json:"findings"`
	UnusedWaivers []Waiver            `json:"unusedWaivers"`
	Rules         []rules.Info        `json:"rules"`
	OutputSHA256  string              `json:"outputSha256"`
	Review        []reviewEntry       `json:"review"`
	Ignored       int                 `json:"ignored"`
}

// writableDir says whether dir is a directory this process may make files in.
func writableDir(dir string) bool {
	info, err := os.Stat(dir)
	return err == nil && info.IsDir() && syscall.Access(dir, 2) == nil
}
