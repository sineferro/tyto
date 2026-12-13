// SPDX-License-Identifier: BSD-3-Clause

package roost

import (
	"fmt"
	"maps"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"
)

func invalidTool(why string) error { return fmt.Errorf("%w: %s", ErrTool, why) }

var (
	// braces is what a text holds in braces; a brace outside one is no placeholder.
	braces  = regexp.MustCompile(`\{[^{}]*\}`)
	sumForm = regexp.MustCompile(`^[0-9a-f]{64}$`)
	envName = regexp.MustCompile(`^[A-Z_][A-Z0-9_]{0,63}$`)
	// outputs are the forms of what a tool writes.
	outputs = []string{"json", "text"}
)

// valid checks what decoding cannot: the tool is found one way, its limits hold, its paths are clean, its texts hold no
// control byte, and every placeholder is of the closed set and in its place.
func (t *Tool) valid() error {
	switch {
	case (t.Build == nil) == (t.Prebuilt == nil):
		return invalidTool("both of build and prebuilt, or neither")
	case !slices.Contains(outputs, t.Output):
		return invalidTool("an output that is neither json nor text")
	}
	if err := t.found(); err != nil {
		return err
	}
	if err := t.Run.limits(); err != nil {
		return err
	}
	if err := t.controls(); err != nil {
		return err
	}
	return t.placed()
}

// found checks how the tool is found: what a build is made of, or where a prebuilt tool is and which it is.
func (t *Tool) found() error {
	if p := t.Prebuilt; p != nil {
		switch {
		case !path.IsAbs(p.Path) || path.Clean(p.Path) != p.Path || p.Path == "/" || len(p.Path) > maxToolText ||
			strings.ContainsAny(p.Path, "{}"):
			return invalidTool("a prebuilt path that is not absolute and clean")
		case !sumForm.MatchString(p.SHA256):
			return invalidTool("a sha256 that is not 64 lower-case hex digits")
		}
		return nil
	}
	b := t.Build
	switch {
	case b.Src != "" && !name.MatchString(b.Src):
		return invalidTool("a src that is not the name of a directory")
	case len(b.Steps) < 1 || len(b.Steps) > maxBuildSteps || slices.ContainsFunc(b.Steps, func(s []string) bool {
		return len(s) < 1 || len(s) > maxToolArgv || s[0] == "" || slices.ContainsFunc(s, tooLong)
	}):
		return invalidTool("a build step outside its limits")
	case !cleanRelative(b.Exe):
		return invalidTool("an exe that is not a clean relative path")
	case b.Timeout != nil && !within(time.Duration(*b.Timeout), maxBuildTime):
		return invalidTool("a timeout of no length, or over its bound")
	}
	return nil
}

func tooLong(s string) bool { return len(s) > maxToolText }

// within says whether d is more than nothing and at most most.
func within(d, most time.Duration) bool { return d > 0 && d <= most }

// cleanRelative says whether p is a path that stays under the directory it is relative to, as written clean.
func cleanRelative(p string) bool {
	return p != "" && len(p) <= maxToolText && !path.IsAbs(p) && path.Clean(p) == p && p != "." && p != ".." &&
		!strings.HasPrefix(p, "../") && !strings.ContainsAny(p, "{}")
}

// limits checks the bounds of a run: its arguments, the authentications and their arguments, the env and the timeout.
func (r *ToolRun) limits() error {
	switch {
	case len(r.Argv) < 1 || len(r.Argv) > maxToolArgv || slices.ContainsFunc(r.Argv, tooLong):
		return invalidTool("run arguments outside their limits")
	case len(r.Auth) < 1 || len(r.Auth) > len(auths) || slices.ContainsFunc(slices.Collect(maps.Keys(r.Auth)),
		func(w string) bool { return !slices.Contains(auths, w) }):
		return invalidTool("an authentication that is none of basic, session and token, or none at all")
	}
	for _, frag := range r.Auth {
		if len(frag) > maxToolFragment || slices.ContainsFunc(frag, tooLong) {
			return invalidTool("run arguments outside their limits")
		}
	}
	if len(r.Env) > maxToolEnv {
		return invalidTool("an env of more than 32 entries, a name outside its form, or a value over 1 KiB")
	}
	for n, v := range r.Env {
		if !envName.MatchString(n) || tooLong(v) {
			return invalidTool("an env of more than 32 entries, a name outside its form, or a value over 1 KiB")
		}
	}
	if r.Timeout != nil && !within(time.Duration(*r.Timeout), maxRunTime) {
		return invalidTool("a timeout of no length, or over its bound")
	}
	return nil
}

// controls refuses a text a program cannot be given: one with a control byte.
func (t *Tool) controls() error {
	var texts []string
	if b := t.Build; b != nil {
		texts = append(texts, b.Src, b.Exe)
		for _, s := range b.Steps {
			texts = append(texts, s...)
		}
	}
	if p := t.Prebuilt; p != nil {
		texts = append(texts, p.Path)
	}
	texts = append(texts, t.Run.Argv...)
	for _, frag := range t.Run.Auth {
		texts = append(texts, frag...)
	}
	for _, v := range t.Run.Env {
		texts = append(texts, v)
	}
	if slices.ContainsFunc(texts, controlled) {
		return invalidTool("a text holding a control byte")
	}
	return nil
}

// placed checks each placeholder is of the closed set, and is of the place it is written in: what a build step, a run's
// argument, an authentication and an env value may hold differ, and {args}, {auth} and {data} are whole arguments.
func (t *Tool) placed() error {
	built := []string{"{install}"}
	if b := t.Build; b != nil {
		for _, s := range b.Steps {
			if !holds(s, "{install}", "{src}") {
				return invalidTool(wordsOnly)
			}
		}
	} else {
		built = nil
	}
	r := t.Run
	if !holds(r.Argv, append([]string{"{args}", "{auth}", "{data}", "{addr}", "{url}"}, built...)...) {
		return invalidTool(wordsOnly)
	}
	for word, frag := range r.Auth {
		file := "{login-file}"
		if word == "token" {
			file = "{token-file}"
		}
		if !holds(frag, file) {
			return invalidTool(wordsOnly)
		}
	}
	for _, v := range r.Env {
		if !holds([]string{v}, append([]string{"{addr}", "{url}"}, built...)...) {
			return invalidTool(wordsOnly)
		}
	}
	if once(r.Argv, "{args}") != 1 || once(r.Argv, "{auth}") != 1 {
		return invalidTool("an args or auth placeholder missing, repeated or not a whole argument")
	}
	if n := once(r.Argv, "{data}"); n < 0 || n > 1 {
		return invalidTool("a data placeholder repeated or not a whole argument")
	}
	return nil
}

const wordsOnly = "a placeholder outside the set or outside its place, or a brace that is no placeholder"

// holds says whether every brace in the texts is part of a placeholder among allowed.
func holds(texts []string, allowed ...string) bool {
	for _, s := range texts {
		for _, p := range braces.FindAllString(s, -1) {
			if !slices.Contains(allowed, p) {
				return false
			}
		}
		if strings.ContainsAny(braces.ReplaceAllString(s, ""), "{}") {
			return false
		}
	}
	return true
}

// once is how often the placeholder is in the arguments, which is -1 where it is anywhere but as a whole argument.
func once(argv []string, p string) int {
	whole, all := 0, 0
	for _, a := range argv {
		all += strings.Count(a, p)
		if a == p {
			whole++
		}
	}
	if whole != all {
		return -1
	}
	return whole
}
