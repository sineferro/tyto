// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/internal/command"
)

// root is the checkout the guide's commands run from.
var root = filepath.Join("..", "..", "..")

// guide is the walk-through of the characterization loop, whose commands TestLoop runs.
var guide = filepath.Join(root, "docs", "guides", "characterize.md")

// TestLoop runs the guide's commands in order, as a shell would, and holds each to the output and the exit the guide
// shows, so that the guide and the tools cannot drift apart. It proves that the steps compose; each tool's own behaviour
// is its own tests'.
func TestLoop(t *testing.T) {
	t.Parallel()
	t.Run("T-ROOST-039", func(t *testing.T) {
		data, err := os.ReadFile(guide)
		if err != nil {
			t.Fatal(err)
		}
		steps, err := transcript(string(data))
		if err != nil {
			t.Fatal(err)
		}
		if missing := unwalked(steps); missing != "" {
			t.Fatalf("the guide does not show the loop's step %q after the steps before it", missing)
		}
		// The home is named as the tools print it, where a temporary directory is behind a link.
		home, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		checkout, err := filepath.Abs(root)
		if err != nil {
			t.Fatal(err)
		}
		sh := &shell{t: t, home: home, checkout: checkout, addrs: map[string]string{}}
		t.Cleanup(func() { sh.stop() })
		for i, s := range steps {
			got := sh.run(s)
			if !matches(s.want, sh.shown(got)) {
				t.Fatalf("$ %s\nprinted:\n%s\nthe guide shows:\n%s\nand it wrote to stderr:\n%s", s.line,
					strings.Join(sh.shown(got), "\n"), strings.Join(s.want, "\n"), sh.stderr.String())
			}
			if sh.code != 0 && (i+1 == len(steps) || steps[i+1].line != "echo $?") {
				t.Fatalf("$ %s\nexited %d, and the guide does not show it; it wrote to stderr:\n%s", s.line, sh.code,
					sh.stderr.String())
			}
		}
	})
}

// loop is the steps of the characterization loop, in order, each by the start of its command in the guide.
var loop = []string{"tyto roost init", "tyto capture --", "tyto capture sanitize", "tyto capture verify",
	"tyto roost scaffold", "tyto roost gaps", "tyto roost check", "tyto serve --roost ~/", "make scenarios",
	"make gate", "tyto roost compare"}

// unwalked is the first step of the loop the guide's commands do not show in order, or "" when they show them all.
func unwalked(steps []step) string {
	i := 0
	for _, want := range loop {
		for i < len(steps) && !strings.HasPrefix(bare(steps[i].line), want) {
			i++
		}
		if i == len(steps) {
			return want
		}
	}
	return ""
}

// split is a command line's words: the variables it sets for the command, then the command's own.
func split(line string) (env, words []string) {
	words = strings.Fields(line)
	for len(words) > 0 && strings.HasPrefix(words[0], "TYTO_") && strings.Contains(words[0], "=") {
		env, words = append(env, words[0]), words[1:]
	}
	return env, words
}

// bare is the command line without the variables it sets for the command.
func bare(line string) string {
	_, words := split(line)
	return strings.Join(words, " ")
}

// step is one command of the guide, its continuation lines joined, with the here-document it reads and the lines the
// guide shows it printing.
type step struct {
	line, input string
	want        []string
}

// transcript is the commands of the guide's fenced blocks: a line that starts "$ " and the lines after it up to the next
// such line or the block's end. A block whose fence names a language, such as ```yaml, is shown and never run; any other
// block must start with a command, or it would be a step nothing runs.
func transcript(doc string) ([]step, error) {
	var out []step
	var cur *step
	fenced, shown := false, false
	lines := strings.Split(doc, "\n")
	for i := 0; i < len(lines); i++ {
		l := lines[i]
		switch {
		case strings.HasPrefix(l, "```"):
			fenced, cur = !fenced, nil
			shown = fenced && l != "```"
		case !fenced || shown:
		case strings.HasPrefix(l, "$ "):
			cmd := strings.TrimPrefix(l, "$ ")
			for strings.HasSuffix(cmd, `\`) && i+1 < len(lines) {
				i++
				cmd = strings.TrimSuffix(cmd, `\`) + strings.TrimSpace(lines[i])
			}
			s := step{line: cmd}
			if strings.HasSuffix(cmd, "<<'EOF'") {
				for i++; i < len(lines) && lines[i] != "EOF"; i++ {
					s.input += lines[i] + "\n"
				}
			}
			out = append(out, s)
			cur = &out[len(out)-1]
		case cur == nil:
			return nil, fmt.Errorf("line %d: a block of the guide does not start with a command", i+1)
		default:
			cur.want = append(cur.want, l)
		}
	}
	return out, nil
}

// matches says whether got is the lines want shows, where a line "..." stands for any lines, none included.
func matches(want, got []string) bool {
	if len(want) == 0 {
		return len(got) == 0
	}
	if want[0] == "..." {
		return matches(want[1:], got) || len(got) > 0 && matches(want, got[1:])
	}
	return len(got) > 0 && want[0] == got[0] && matches(want[1:], got[1:])
}

// shell runs the guide's commands from the checkout. The test's own directory stands in for the reader's home, for ~
// and $HOME. A node listens where the system puts it, and the address the guide gives it stands for that one in the
// commands after it and in what they print.
type shell struct {
	t              *testing.T
	home, checkout string
	addrs          map[string]string      // the guide's address of a node, by the node's own
	code           int                    // the exit of the last command
	job            func() ([]string, int) // stops the node in the background, if one is, for what it printed and its exit
	tools          string                 // the directory of the make targets' tools, once built
	stderr         bytes.Buffer           // what the last command wrote to its stderr, which the guide does not show
}

// private is a line written to a file only its owner reads, as the guides write an accounts file.
var private = regexp.MustCompile(`^\(umask 077; echo '([^']*)' > (\S+)\)$`)

// shownHome is the home directory the guide's output shows.
const shownHome = "/home/you"

func (sh *shell) run(s step) []string {
	sh.t.Helper()
	if s.line == "echo $?" {
		code := sh.code
		sh.code = 0
		return []string{strconv.Itoa(code)}
	}
	sh.code = 0
	sh.stderr.Reset()
	if m := private.FindStringSubmatch(s.line); m != nil {
		sh.must(os.WriteFile(sh.expand(m[2]), []byte(m[1]+"\n"), 0o600))
		return nil
	}
	env, words := split(strings.TrimSuffix(s.line, " <<'EOF'"))
	for i, w := range words {
		words[i] = sh.expand(w)
	}
	var out bytes.Buffer
	switch {
	case len(words) > 1 && words[0] == "tyto" && words[len(words)-1] == "&":
		return sh.background(words[1:len(words)-1], env)
	case len(words) > 0 && words[0] == "tyto":
		sh.code = command.Run(sh.t.Context(), words[1:], env, strings.NewReader(""), &out, &sh.stderr)
	case s.line == "kill %1" && sh.job != nil:
		return sh.stop()
	case len(words) == 3 && words[0] == "cp":
		sh.must(copyInto(words[1], words[2]))
	case len(words) == 2 && words[0] == "mkdir":
		sh.must(os.Mkdir(words[1], 0o750))
	case len(words) == 3 && words[0] == "cat" && words[1] == ">" && strings.HasSuffix(s.line, "<<'EOF'"):
		sh.must(os.WriteFile(words[2], []byte(s.input), 0o600))
	case len(words) == 3 && words[0] == "make" && words[1] == "scenarios" && strings.HasPrefix(words[2], "ROOST="):
		sh.code = sh.scenarios(strings.TrimPrefix(words[2], "ROOST="), &out)
	case len(words) == 4 && words[0] == "make" && words[1] == "gate" && strings.HasPrefix(words[2], "ROOST=") &&
		strings.HasPrefix(words[3], "GATES="):
		sh.code = sh.gate(strings.TrimPrefix(words[2], "ROOST="), strings.TrimPrefix(words[3], "GATES="), &out)
	default:
		sh.t.Fatalf("the guide runs a command the test does not know: $ %s", s.line)
	}
	return lines(out.String())
}

// expand is the word w as the shell makes it, run from the checkout.
func (sh *shell) expand(w string) string {
	for _, p := range []struct{ from, to string }{{"~/", sh.home + "/"}, {"ROOST=$HOME/", "ROOST=" + sh.home + "/"},
		{"GATES=$HOME/", "GATES=" + sh.home + "/"}, {"testing/", sh.checkout + "/testing/"}} {
		if rest, ok := strings.CutPrefix(w, p.from); ok {
			return p.to + rest
		}
	}
	for own, shown := range sh.addrs {
		w = strings.ReplaceAll(w, shown, own)
	}
	return w
}

// shown is what the guide would show of lines: the guide's home and node addresses for the test's.
func (sh *shell) shown(lines []string) []string {
	out := make([]string, len(lines))
	for i, l := range lines {
		l = strings.ReplaceAll(l, sh.home, shownHome)
		for own, shown := range sh.addrs {
			l = strings.ReplaceAll(l, own, shown)
		}
		out[i] = l
	}
	return out
}

// background starts tyto serve on addresses of the system's choosing in place of the guide's, and returns what it prints
// until it listens. What it prints after that, and its exit, are kill's.
func (sh *shell) background(args, env []string) []string {
	sh.t.Helper()
	if sh.job != nil {
		sh.t.Fatal("the guide starts a node while another runs")
	}
	shownAt := map[string]string{} // the guide's address of each listener, by the word serve prints before it
	for i := 1; i < len(args); i++ {
		if name, ok := map[string]string{"--addr": "redfish", "--admin-addr": "admin"}[args[i-1]]; ok {
			shownAt[name], args[i] = args[i], testkit.Loopback()
		}
	}
	if len(shownAt) != 2 {
		sh.t.Fatal("the guide starts a node without both of its addresses")
	}
	ctx, cancel := context.WithCancel(sh.t.Context())
	r, w := io.Pipe()
	code := make(chan int, 1)
	go func() {
		code <- command.Run(ctx, args, env, strings.NewReader(""), w, io.Discard)
		w.Close()
	}()
	sc := bufio.NewScanner(r)
	var said []string
	for len(sh.addrs) < len(shownAt) && sc.Scan() {
		said = append(said, sc.Text())
		name, addr, _ := strings.Cut(sc.Text(), " ")
		if shown, ok := shownAt[name]; ok {
			sh.addrs[addr] = shown
		}
	}
	rest := make(chan []string, 1)
	go func() {
		var more []string
		for sc.Scan() {
			more = append(more, sc.Text())
		}
		_, _ = io.Copy(io.Discard, r) // a line past the scanner's bound must not block the node
		rest <- more
	}()
	sh.job = func() ([]string, int) {
		cancel()
		return <-rest, <-code
	}
	if len(sh.addrs) < len(shownAt) {
		sh.stop()
		sh.t.Fatalf("tyto %s did not start", strings.Join(args, " "))
	}
	return said
}

// stop stops the node in the background, and returns what it printed since it listened, as the guide would show it.
// Its addresses then stand for nothing. An exit other than 0 fails the test, since kill in the guide shows none.
func (sh *shell) stop() []string {
	if sh.job == nil {
		return nil
	}
	more, code := sh.job()
	sh.job = nil
	more = sh.shown(more)
	clear(sh.addrs)
	if code != 0 {
		sh.t.Errorf("the node exited %d", code)
	}
	return more
}

func (sh *shell) must(err error) {
	sh.t.Helper()
	if err != nil {
		sh.t.Fatal(err)
	}
}

// scenarios is make scenarios ROOST=dir: roost check, then the scenario runner the target runs.
func (sh *shell) scenarios(dir string, out io.Writer) int {
	if command.Run(sh.t.Context(), []string{"roost", "check", dir}, nil, strings.NewReader(""), out, &sh.stderr) != 0 {
		return 2
	}
	return exitOf(sh.tool("gaterun", out, "-roost", dir))
}

// gate is make gate ROOST=dir GATES=file, as the target runs it: the scenarios the file's case lines name, run on the
// roost and judged against the file, then the survey of the roost's scenarios.
func (sh *shell) gate(dir, file string, out io.Writer) int {
	var names bytes.Buffer
	if sh.tool("gatecheck", &names, "-names", file) != nil {
		return 2
	}
	if command.Run(sh.t.Context(), []string{"roost", "check", dir}, nil, strings.NewReader(""), out, &sh.stderr) != 0 ||
		names.Len() == 0 {
		return 2
	}
	results := filepath.Join(sh.t.TempDir(), "scen.jsonl")
	f, err := os.Create(results)
	sh.must(err)
	err = sh.tool("gaterun", f, append([]string{"-json", "-roost", dir}, strings.Fields(names.String())...)...)
	sh.must(f.Close())
	if err != nil {
		return 2
	}
	judged := sh.tool("gatecheck", out, "-external", "-scenarios", results, file)
	surveyed := sh.tool("gatecheck", out, "-survey", "-roost", dir, "-scenarios", results, file)
	return exitOf(errors.Join(judged, surveyed))
}

// exitOf is the exit make gives for a recipe whose last tools ended with err.
func exitOf(err error) int {
	if err != nil {
		return 2
	}
	return 0
}

// tool runs the make targets' tool name from the checkout, with no variable of tyto's set, as the targets run it. The
// tools are built once, as go run would build them, so that the test links each once and not at each step.
func (sh *shell) tool(name string, out io.Writer, args ...string) error {
	sh.t.Helper()
	if sh.tools == "" {
		sh.tools = sh.t.TempDir()
		build := exec.CommandContext(sh.t.Context(), "go", "build", "-o", sh.tools, "./internal/dev/gaterun",
			"./internal/dev/gatecheck")
		build.Dir, build.Env = sh.checkout, unread()
		if said, err := build.CombinedOutput(); err != nil {
			sh.t.Fatalf("the make targets' tools did not build: %v\n%s", err, said)
		}
	}
	var stderr bytes.Buffer
	cmd := exec.CommandContext(sh.t.Context(), filepath.Join(sh.tools, name), args...)
	cmd.Dir, cmd.Env, cmd.Stdout, cmd.Stderr = sh.checkout, unread(), out, &stderr
	err := cmd.Run()
	if _, exited := errors.AsType[*exec.ExitError](err); err != nil && !exited {
		sh.t.Fatalf("%s did not run: %v", name, err)
	}
	if err != nil {
		sh.t.Logf("%s: %v\n%s", name, err, stderr.String())
	}
	return err
}

// unread is the test's environment without tyto's variables, which the make targets unset.
func unread() []string {
	var env []string
	for _, v := range os.Environ() {
		if !strings.HasPrefix(v, "TYTO_") {
			env = append(env, v)
		}
	}
	return env
}

func copyInto(src, dir string) error {
	data, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, filepath.Base(src)), data, 0o600)
}

func lines(s string) []string {
	if s == "" {
		return nil
	}
	return strings.Split(strings.TrimSuffix(s, "\n"), "\n")
}
