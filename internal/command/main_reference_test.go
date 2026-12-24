// SPDX-License-Identifier: BSD-3-Clause

package command

import (
	"bytes"
	"context"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/sineferro/roost/program/cli"
	"github.com/sineferro/roost/program/config"
	"github.com/sineferro/roost/program/exit"
)

var update = flag.Bool("update", false, "rewrite the generated references in docs/reference")

const referenceDir = "../../docs/reference"

// documented is a command of the tree and the tables its help is drawn from, which the references render.
type documented struct {
	path  string
	exits []exit.Row
	flags []config.Flag
}

var documentedCommands = documentedIn(Program.Name, tools())

// documentedIn is each command of tools, under the command at parent, in the order of their paths.
func documentedIn(parent string, tools []cli.Tool) (out []documented) {
	for _, t := range tools {
		name, _, _ := strings.Cut(t.Use, " ")
		path := parent + " " + name
		out = append(append(out, documented{path, t.Exits, Program.Flags(t.Flags)}), documentedIn(path, t.Sub)...)
	}
	slices.SortFunc(out, func(a, b documented) int { return strings.Compare(a.path, b.path) })
	return out
}

// runnable is every command of the tree a user can run, in the order its help lists them.
func runnable(cmd *cobra.Command) []*cobra.Command {
	out := []*cobra.Command{cmd}
	for _, c := range cmd.Commands() {
		if c.IsAvailableCommand() {
			out = append(out, runnable(c)...)
		}
	}
	return out
}

func onCommandLine(f config.Flag) bool {
	return !f.Secret && (f.Where == config.Anywhere || f.Where == config.Alone)
}

func header(title, intro string) string {
	return "<!-- Generated from the code by go test ./internal/command -run '^TestReferences$' -update. " +
		"Do not edit. -->\n\n# " + title + "\n\n" + intro + "\n"
}

// cell is text as one cell of a Markdown table: on one line, its pipes and angle brackets shown as written.
func cell(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	return strings.NewReplacer("|", `\|`, "<", `\<`, ">", `\>`).Replace(s)
}

const cliIntro = `Every command's ` + "`--help`" + `, as the binary prints it. Flags are command-line spellings; the
settings each command also reads from its ` + "`--config`" + ` file and the environment are in [config.md](config.md),
and its exit codes in [exit-codes.md](exit-codes.md).

The commands ` + "`capture`, `record` and `roost init`" + ` are those of [roost](https://github.com/sineferro/roost), where their
code and their guides are.`

// helpOf is cmd's help, as --help prints it.
func helpOf(cmd *cobra.Command) (string, error) {
	var b bytes.Buffer
	cmd.SetOut(&b)
	cmd.Root().InitDefaultHelpCmd()
	cmd.InitDefaultHelpFlag()
	err := cmd.Help()
	return b.String(), err
}

// cliReference is the help of every command under root.
func cliReference(root *cobra.Command) (string, error) {
	var b strings.Builder
	b.WriteString(header("CLI reference", cliIntro))
	for _, cmd := range runnable(root) {
		help, err := helpOf(cmd)
		if err != nil {
			return "", err
		}
		fmt.Fprintf(&b, "\n## `%s`\n\n```text\n%s```\n", cmd.CommandPath(), help)
	}
	return b.String(), nil
}

func TestHelpIsWhatTheBinaryPrints(t *testing.T) {
	for _, cmd := range runnable(newRoot(nil)) {
		var stdout, stderr bytes.Buffer
		args := slices.Concat(strings.Fields(cmd.CommandPath())[1:], []string{"--help"})
		code := Run(context.Background(), args, nil, nil, &stdout, &stderr)
		help, err := helpOf(cmd)
		if code != 0 || err != nil || help != stdout.String() {
			t.Errorf("%s --help exited %d, printing\n%s\nnot the help the reference shows\n%s", cmd.CommandPath(), code,
				stdout.String(), help)
		}
	}
	t.Run("another command's help differs", func(t *testing.T) {
		root := newRoot(nil)
		var stdout bytes.Buffer
		Run(context.Background(), []string{"capture", "--help"}, nil, nil, &stdout, &bytes.Buffer{})
		if help, _ := helpOf(root); help == stdout.String() {
			t.Error("tyto's help reads as tyto capture's")
		}
	})
}

const exitIntro = `A command's exit code says how its run ended. Codes 0 to 5 mean the same for every command: 0 success,
1 findings in what the run examined, 2 a usage error, 3 the upstream unreachable, 4 a refusal on a safety rule, 5 an
internal error. Codes 6 to 9 are only ever the code of a program a command runs. Codes from 10 are each command's own.
A command's ` + "`--help`" + ` lists the same codes.`

func exitReference(root *cobra.Command, docs []documented) string {
	var b strings.Builder
	b.WriteString(header("Exit codes", exitIntro))
	for _, cmd := range runnable(root) {
		i := slices.IndexFunc(docs, func(d documented) bool { return d.path == cmd.CommandPath() })
		if i < 0 {
			continue
		}
		fmt.Fprintf(&b, "\n## `%s`\n\n| Code | Meaning |\n| ---- | ------- |\n", cmd.CommandPath())
		for _, r := range docs[i].exits {
			code := "any other"
			if r.Kind >= 0 {
				code = strconv.Itoa(int(r.Kind))
			}
			fmt.Fprintf(&b, "| %s | %s |\n", code, cell(Program.Words(r.Words)))
		}
	}
	return b.String()
}

const configIntro = `Each setting of a command, and where it may be given. A value is taken from the command line first,
then the environment, then the ` + "`--config`" + ` file, then the default. The file is one YAML mapping of setting names
to values, at most 1 MiB, and an unknown or repeated key is refused. A credential is read from the environment alone.
A fixed setting is no setting: its default always stands. A ` + "`TYTO_`" + ` variable whose name no command
reads is refused, naming it, except those that begin ` + "`TYTO_TEST_`" + `, which belong to the tests. The program
roost has the commands of ` + "`capture`, `record` and `roost`" + ` too, but for ` + "`roost check`" + ` and
` + "`roost compare`" + `, and reads ` + "`ROOST_`" + ` variables: where one is set, and nothing gives tyto the same
setting, those commands say so on standard error and go on without it.`

// sources are where a command whose table is flags reads f from.
func sources(f config.Flag, flags []config.Flag) string {
	hasFile := slices.ContainsFunc(flags, func(g config.Flag) bool { return g.Name == "config" && g.Where == config.Alone })
	var from []string
	if onCommandLine(f) {
		from = append(from, "flag")
	}
	if f.Env != "" && f.Where != config.Alone && f.Where != config.Default {
		from = append(from, "`"+f.Env+"`")
	}
	if hasFile && !f.Secret && (f.Where == config.Anywhere || f.Where == config.Config) {
		from = append(from, "file")
	}
	if f.Where == config.Default {
		from = append(from, "fixed")
	}
	return strings.Join(from, ", ")
}

func configReference(root *cobra.Command, docs []documented) string {
	var b strings.Builder
	b.WriteString(header("Settings", configIntro))
	for _, cmd := range runnable(root) {
		i := slices.IndexFunc(docs, func(d documented) bool { return d.path == cmd.CommandPath() })
		if i < 0 || len(docs[i].flags) == 0 {
			continue
		}
		fmt.Fprintf(&b, "\n## `%s`\n\n| Setting | Given by | Default | Meaning |\n| ------- | -------- | ------- | ------- |\n",
			cmd.CommandPath())
		for _, f := range docs[i].flags {
			def, help := "", f.Help
			if f.Default != "" {
				def = "`" + f.Default + "`"
			}
			if f.Secret {
				help = "a credential"
			}
			fmt.Fprintf(&b, "| `%s` | %s | %s | %s |\n", f.Name, sources(f, docs[i].flags), def, cell(help))
		}
	}
	return b.String()
}

// references are the generated pages, each by file name, and a change to the code that must change it.
var references = []struct {
	file    string
	render  func(root *cobra.Command, docs []documented) (string, error)
	changed func(root *cobra.Command, docs []documented) (string, error)
}{
	{"cli.md",
		func(root *cobra.Command, _ []documented) (string, error) { return cliReference(root) },
		func(root *cobra.Command, _ []documented) (string, error) {
			root.Commands()[0].Short = "another summary"
			return cliReference(root)
		}},
	{"exit-codes.md",
		func(root *cobra.Command, docs []documented) (string, error) { return exitReference(root, docs), nil },
		func(root *cobra.Command, docs []documented) (string, error) {
			docs[0].exits = slices.Concat(docs[0].exits, []exit.Row{{Kind: 14, Words: "a new row"}})
			return exitReference(root, docs), nil
		}},
	{"config.md",
		func(root *cobra.Command, docs []documented) (string, error) { return configReference(root, docs), nil },
		func(root *cobra.Command, docs []documented) (string, error) {
			flags := slices.Clone(docs[0].flags)
			flags[0].Help = "another meaning"
			docs[0].flags = flags
			return configReference(root, docs), nil
		}},
}

func TestReferences(t *testing.T) {
	for _, ref := range references {
		t.Run(ref.file, func(t *testing.T) {
			path := filepath.Join(referenceDir, ref.file)
			got, err := ref.render(newRoot(nil), slices.Clone(documentedCommands))
			if err != nil {
				t.Fatal(err)
			}
			if *update {
				if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			want, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if got != string(want) {
				t.Errorf("%s is not what the code generates: if the change is meant, rerun with -update and commit it", path)
			}
			other, err := ref.changed(newRoot(nil), slices.Clone(documentedCommands))
			if err != nil {
				t.Fatal(err)
			}
			if other == string(want) {
				t.Errorf("%s does not change when the code it is drawn from does", path)
			}
		})
	}
}
