// SPDX-License-Identifier: BSD-3-Clause

package command

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/sineferro/tyto/capture"
	"github.com/sineferro/tyto/compare"
	"github.com/sineferro/tyto/internal/config"
	"github.com/sineferro/tyto/internal/exit"
	"github.com/sineferro/tyto/record"
	"github.com/sineferro/tyto/sanitize"
	"github.com/sineferro/tyto/serve"
)

var update = flag.Bool("update", false, "rewrite the generated references in docs/reference")

const referenceDir = "../../../docs/reference"

// documented is a command of the tree and the tables its help is drawn from, which the references render.
type documented struct {
	path  string
	exits []exit.Row
	flags []config.Flag
}

var documentedCommands = []documented{
	{"tyto capture", capture.Exits, capture.Flags},
	{"tyto capture sanitize", sanitizeExits, sanitize.Flags},
	{"tyto capture tag", tagExits, capture.TagFlags},
	{"tyto capture verify", verifyExits, sanitize.VerifyFlags},
	{"tyto fw", fwExits, nil},
	{"tyto fw probe", probeExits, probeFlags},
	{"tyto record", recordExits, record.Flags},
	{"tyto record ipmi", recordShimExits, record.ShimFlags},
	{"tyto record sanitize", recordSanitizeExits, sanitize.PairedFlags},
	{"tyto record summarize", recordSummarizeExits, nil},
	{"tyto record verify", recordVerifyExits, record.VerifyFlags},
	{"tyto roost", roostExits, nil},
	{"tyto roost check", roostExits, checkFlags},
	{"tyto roost compare", compare.Exits, compareFlags},
	{"tyto roost gaps", gapsExits, gapsFlags},
	{"tyto roost init", roostExits, nil},
	{"tyto roost scaffold", scaffoldExits, scaffoldFlag},
	{"tyto serve", serveExits, serve.Flags},
}

// commands is every command of the tree a user can run, in the order its help lists them.
func commands(cmd *cobra.Command) []*cobra.Command {
	out := []*cobra.Command{cmd}
	for _, c := range cmd.Commands() {
		if c.IsAvailableCommand() {
			out = append(out, commands(c)...)
		}
	}
	return out
}

// checkDocumented says how docs and the tree under root disagree: a command whose help has an exit block that docs
// lacks, or the reverse, or a pairing whose rows or flags are not the ones the command's help is drawn from.
func checkDocumented(root *cobra.Command, docs []documented) error {
	var errs []error
	seen := map[string]bool{}
	for _, cmd := range commands(root) {
		path := cmd.CommandPath()
		i := slices.IndexFunc(docs, func(d documented) bool { return d.path == path })
		hasBlock := strings.Contains(cmd.Long, "\n\nExit codes:")
		if i < 0 {
			if hasBlock {
				errs = append(errs, fmt.Errorf("%s has an exit block and is not documented", path))
			}
			continue
		}
		d := docs[i]
		seen[path] = true
		if !strings.HasSuffix(cmd.Long, "\n\n"+exit.Block(d.exits)) {
			errs = append(errs, fmt.Errorf("%s: its help's exit block is not drawn from the rows paired with it", path))
		}
		var bound, want []string
		cmd.LocalFlags().VisitAll(func(f *pflag.Flag) {
			if f.Name != "help" {
				bound = append(bound, f.Name)
			}
		})
		for _, f := range d.flags {
			if onCommandLine(f) {
				want = append(want, f.Name)
			}
		}
		slices.Sort(bound)
		slices.Sort(want)
		if !slices.Equal(bound, want) {
			errs = append(errs, fmt.Errorf("%s: its flags %v are not the table paired with it, %v", path, bound, want))
		}
	}
	for _, d := range docs {
		if !seen[d.path] {
			errs = append(errs, fmt.Errorf("%s is documented and is no command of the tree", d.path))
		}
	}
	return errors.Join(errs...)
}

func onCommandLine(f config.Flag) bool {
	return !f.Secret && (f.Where == config.Anywhere || f.Where == config.Alone)
}

func TestDocumentedCommands(t *testing.T) {
	if err := checkDocumented(newRoot(nil), documentedCommands); err != nil {
		t.Error(err)
	}
	t.Run("a wrong pairing is caught", func(t *testing.T) {
		for name, docs := range map[string][]documented{
			"rows":    swap(func(d *documented) { d.exits = sanitizeExits }),
			"flags":   swap(func(d *documented) { d.flags = sanitize.Flags }),
			"missing": documentedCommands[1:],
			"extra":   append(slices.Clone(documentedCommands), documented{path: "tyto nothing"}),
		} {
			if checkDocumented(newRoot(nil), docs) == nil {
				t.Errorf("%s: a wrong pairing passes", name)
			}
		}
	})
}

// swap is documentedCommands with change made to capture's pairing.
func swap(change func(*documented)) []documented {
	docs := slices.Clone(documentedCommands)
	change(&docs[0])
	return docs
}

func header(title, intro string) string {
	return "<!-- Generated from the code by go test ./internal/cli/command -run '^TestReferences$' -update. " +
		"Do not edit. -->\n\n# " + title + "\n\n" + intro + "\n"
}

// cell is text as one cell of a Markdown table: on one line, its pipes and angle brackets shown as written.
func cell(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	return strings.NewReplacer("|", `\|`, "<", `\<`, ">", `\>`).Replace(s)
}

const cliIntro = `Every command's ` + "`--help`" + `, as the binary prints it. Flags are command-line spellings; the
settings each command also reads from its ` + "`--config`" + ` file and the environment are in [config.md](config.md),
and its exit codes in [exit-codes.md](exit-codes.md).`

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
	for _, cmd := range commands(root) {
		help, err := helpOf(cmd)
		if err != nil {
			return "", err
		}
		fmt.Fprintf(&b, "\n## `%s`\n\n```text\n%s```\n", cmd.CommandPath(), help)
	}
	return b.String(), nil
}

func TestHelpIsWhatTheBinaryPrints(t *testing.T) {
	for _, cmd := range commands(newRoot(nil)) {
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
	for _, cmd := range commands(root) {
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
			fmt.Fprintf(&b, "| %s | %s |\n", code, cell(r.Words))
		}
	}
	return b.String()
}

const configIntro = `Each setting of a command, and where it may be given. A value is taken from the command line first,
then the environment, then the ` + "`--config`" + ` file, then the default. The file is one YAML mapping of setting names
to values, at most 1 MiB, and an unknown or repeated key is refused. A credential is read from the environment alone.
A fixed setting is no setting: its default always stands. Any ` + "`TYTO_`" + ` variable a command does not read is
refused, naming it, except those that begin ` + "`TYTO_TEST_`" + `, which belong to the tests.`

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
	for _, cmd := range commands(root) {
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
