// SPDX-License-Identifier: BSD-3-Clause

package layers

import (
	"cmp"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

const module = "github.com/sineferro/tyto"

// library is the module of the roost and what fills and reads it. A rule names its packages as library/...,
// such as roost/platform.
const library = "roost"

// files are the packages of the roost and of the files in it that say what a machine should answer or what is done to it.
var files = []string{"roost/format/roostdir", "roost/format/machinefile", "roost/format/scenariofile", "roost/format/toolfile",
	"roost/errobj"}

// relative is the name the rules have for an imported package, or "" for one of neither module.
func relative(imported string) string {
	if to, ok := strings.CutPrefix(imported, module+"/"); ok {
		return to
	}
	if to, ok := strings.CutPrefix(imported, "github.com/sineferro/"); ok && within(to, library) {
		return to
	}
	return ""
}

// within reports whether pkg is layer or below it, both module-relative.
func within(pkg, layer string) bool { return pkg == layer || strings.HasPrefix(pkg, layer+"/") }

// crossing names the layer rule an import of to by from breaks, or "" when it breaks none. Both are named as relative does.
func crossing(from, to string) string {
	switch {
	case within(to, "author") && !within(from, "author") && !within(from, "internal/command"):
		return "only the command line uses the authoring aids"
	case within(from, "view") && within(to, "machine"):
		return "a view reads the machine only through its controller"
	case within(from, "internal/jsonwalk") && !within(to, "internal/jsonwalk"):
		return "the JSON reader is a leaf that knows nothing else of the module"
	case within(from, "controller") && within(to, "view"):
		return "a controller knows no view"
	case within(from, "machine") && (within(to, "controller") || within(to, "view") || within(to, "operator") ||
		within(to, "node")):
		return "the machine knows nothing that observes or acts on it"
	case within(to, "machine/backend") && !within(from, "machine"):
		return "only the machine's own packages use the host port"
	case within(to, "machine/vm") && (within(from, "controller") || within(from, "view") || within(from, "operator") ||
		within(from, "machine") && !within(from, "machine/vm")):
		return "what runs a host in a virtual machine is known to its own package and to what composes a node"
	case within(to, "machine/software") && (within(from, "controller") || within(from, "view") || within(from, "operator") ||
		within(from, "machine")):
		return "what runs a program as a host's software is known to what composes a node, and to main for its reaper"
	case within(from, "machine") && (within(to, "roost/wire") || within(to, "roost/redfish") ||
		within(to, "internal/rfbody") || within(to, "roost/platform/registry")):
		return "the machine knows no protocol"
	// roost compare serves a set as serve does, in-process, so that the node it captures is the one serve would start.
	case within(to, "node") && !within(to, "node/nodetest") && from != "serve" && from != "compare" &&
		from != "internal/roostcheck" && from != "testing/roostrun" && !within(from, "node"):
		return "only serve, the roost's check and compare, and the scenario runner compose nodes"
	case within(from, "node/blueprint") && (within(to, "view/life") || within(to, "view/fault") || within(to, "machine/vm") ||
		within(to, "emulated") || within(to, "node/board")):
		return "what a node is made from knows nothing of how the node runs"
	case within(from, "node/board") && (within(to, "node") && !within(to, "node/board") || within(to, "operator") ||
		within(to, "admission") || within(to, "ingest")):
		return "an emulated controller's board knows of its node what it is handed"
	case within(to, "serve") && !within(from, "serve") && !within(from, "internal/command") && !within(from, "testing"):
		return "serve is a command's wiring, which only the command line and the harness call"
	case (within(from, "view/https") || within(from, "view/ipmi")) && within(to, "roost/platform"):
		return "a listener is told its caps, and reads no platform data"
	case (within(from, "machine") || within(from, "controller") || within(from, "view") || within(from, "operator")) &&
		(within(to, "ingest") || within(to, "roost/platform/answerer")):
		return "only the node reads a capture"
	case slices.Contains(files, to) && (within(from, "machine") || within(from, "controller") ||
		within(from, "view") || within(from, "operator") || within(from, "node") || within(from, "ingest")):
		return "the simulator reads no roost"
	case within(from, "admission") && (within(to, "machine") || within(to, "ingest/generate")):
		return "admission resolves what a node starts on, and knows no machine and no generator"
	case within(from, "admission") && within(to, "view"):
		return "admission holds a start to the caps that platform data states, and knows no view"
	case within(from, "author") && (to == "controller" || to == "machine"):
		return "the authoring aids write roosts, and use no more of the simulator than its leaf words"
	case within(from, "controller/literal") && within(to, "controller"):
		return "the forms of a number are a leaf that knows no controller"
	case within(from, "scenario") && (within(to, "testing") || within(to, "node") || within(to, "operator")):
		return "the scenario runner knows no test code and no node"
	}
	return ""
}

// runner names the rule a file breaks by importing the scenario runner, or "" when it breaks none: only test code and
// the client harness reach it, never the release tree.
func runner(from, to, file string) string {
	if within(to, "scenario") && !within(from, "scenario") && !within(from, "testing") && !strings.HasSuffix(file, "_test.go") {
		return "the release tree never imports the scenario runner"
	}
	return ""
}

// support are the directories whose code only tests link: the harness, the development tools, the doubles and what an
// author's or a program's tests share.
var support = append([]string{"testing", "internal/dev", "author/authortest", "internal/qemu/qemutest"}, doubles...)

// oracle names the rule a file breaks by importing to, or "" when it breaks none: a machine's fixture is built from its file
// alone, so only tests reach the builders and the rest of the roost module's test support, and the sanitizer reads a roost, so
// the simulator reaches no more of it than what its base rules class.
func oracle(from, to, file string) string {
	if strings.HasSuffix(file, "_test.go") {
		return ""
	}
	if within(to, "roost/testing") && !slices.ContainsFunc(support, func(dir string) bool { return within(from, dir) }) {
		return "the release tree uses no test support"
	}
	simulator := slices.ContainsFunc([]string{"machine", "controller", "view", "operator", "node", "ingest"},
		func(layer string) bool { return within(from, layer) })
	if simulator && within(to, "roost/sanitize") && !within(to, "roost/sanitize/classed") {
		return "the simulator knows no more of the sanitizer than what its base rules class"
	}
	return ""
}

// parsers are the command-line libraries, which the libraries never import.
var parsers = []string{"github.com/spf13/cobra", "github.com/spf13/pflag"}

// doubles are the scripted stand-ins for a layer, and the helpers its tests share.
var doubles = []string{"machine/machinetest", "controller/controllertest", "node/nodetest"}

// testOnly names the rule a file breaks by importing to, or "" when it breaks none.
func testOnly(to, file string) string {
	if slices.Contains(doubles, to) && !strings.HasSuffix(file, "_test.go") {
		return "a scripted double is for tests only"
	}
	return ""
}

func TestScenarioLayerRules(t *testing.T) {
	for _, c := range []struct {
		from, to, file string
		broken         bool
	}{
		{"internal/command", "author", "roost.go", false},
		{"author/e2e", "author", "aids_test.go", false},
		{"node", "author", "node.go", true},
		{"serve", "author", "serve.go", true},
		{"scenario", "testing/clients", "scenario.go", true},
		{"scenario", "testing/admitted", "scenario_test.go", true},
		{"scenario", "node", "scenario.go", true},
		{"scenario", "operator", "scenario.go", true},
		{"scenario", "roost/format/roostdir", "scenario.go", false},
		{"serve", "scenario", "serve.go", true},
		{"internal/command", "scenario", "cli.go", true},
		{"serve", "scenario", "serve_test.go", false},
		{"node", "scenario", "scenarios_test.go", false},
		{"testing/clients", "scenario", "replay.go", false},
		{"admission", "node", "admission.go", true},
		{"node", "admission", "node.go", false},
		{"serve", "admission", "check.go", false},
		{"testing/roostrun", "node", "engine.go", false},
		{"compare", "node", "compare.go", false},
		{"compare/sub", "node", "compare.go", true},
		{"internal/roostcheck", "node", "check.go", false},
		{"author", "serve", "propose.go", true},
		{"author", "controller", "shape.go", true},
		{"author", "machine", "shape.go", true},
		{"author", "controller/literal", "shape.go", false},
		{"author", "machine/signal", "shape.go", false},
		{"controller/literal", "controller", "literal.go", true},
		{"compare", "serve", "compare.go", true},
		{"internal/command", "serve", "serve.go", false},
		{"testing/clients", "node", "replay.go", true},
		{"admission", "machine", "resolve.go", true},
		{"admission", "ingest/generate", "resolve.go", true},
		{"admission", "view/https", "admit.go", true},
		{"internal/rmcp", "roost/ipmi", "setup.go", false},
		{"view/ipmi", "internal/rmcp", "setup.go", false},
		{"view/ipmi", "roost/platform", "settings.go", true},
		{"view/https", "roost/platform", "redfish.go", true},
		{"admission", "roost/platform", "admit.go", false},
		{"admission", "ingest/importer", "resolve.go", false},
		{"internal/jsonwalk", "machine", "jsonwalk.go", true},
		{"internal/jsonwalk", "roost/wire", "jsonwalk_test.go", true},
		{"internal/jsonwalk", "internal/jsonwalk", "jsonwalk_test.go", false},
		{"machine", "internal/jsonwalk", "snapio.go", false},
		{"controller", "internal/jsonwalk", "durable_form.go", false},
		{"node", "internal/jsonwalk", "snapshot_form.go", false},
		{"machine", "roost/platform/registry", "machine.go", true},
		{"machine", "internal/rfbody", "machine.go", true},
		{"controller", "roost/platform/registry", "errors.go", false},
		{"controller", "roost/platform/answerer", "pins.go", true},
		{"node", "roost/platform/answerer", "node.go", false},
		{"ingest/replica", "roost/sanitize", "replica.go", true},
		{"ingest/replica", "roost/sanitize", "replica_test.go", false},
		{"ingest/replica", "roost/sanitize/classed", "replica.go", false},
		{"compare", "roost/sanitize", "compare.go", false},
		{"machine", "roost/wire", "machine.go", true},
		{"machine", "roost/redfish", "machine.go", true},
		{"machine", "roost/platform", "machine.go", false},
		{"node", "roost/format/roostdir", "node.go", true},
		{"node/blueprint", "roost/format/roostdir", "blueprint.go", true},
		{"node/blueprint", "view/life", "composition.go", true},
		{"node/blueprint", "view/ipmi", "ipmi.go", false},
		{"node/blueprint", "node/board", "blueprint.go", true},
		{"node", "node/board", "emulated.go", false},
		{"compare/sub", "node/board", "compare.go", true},
		{"node/board", "emulated/forward", "forward.go", false},
		{"node/board", "machine/vm", "inband.go", false},
		{"node/board", "node/blueprint", "board.go", true},
		{"node/board", "operator", "board.go", true},
		{"node/board", "ingest/recorded", "board.go", true},
		{"node", "view/life", "compose.go", false},
		{"serve", "node/blueprint", "serve.go", false},
		{"scenario", "node/blueprint", "scenario.go", true},
		{"node", "roost/format/machinefile", "node.go", true},
		{"ingest/replica", "roost/errobj", "replica_test.go", true},
		{"admission", "roost/format/roostdir", "resolve.go", false},
		{"serve", "roost/testing/testkit", "serve.go", true},
		{"node", "roost/testing/machines", "node.go", true},
		{"node", "roost/testing/machines", "node_test.go", false},
		{"node/nodetest", "roost/testing/fixtures", "nodetest.go", false},
		{"testing/roostrun", "roost/testing/testkit", "engine.go", false},
	} {
		rule := cmp.Or(crossing(c.from, c.to), runner(c.from, c.to, c.file), oracle(c.from, c.to, c.file))
		if (rule != "") != c.broken {
			t.Errorf("%s/%s importing %s breaks %q, want broken %v", c.from, c.file, c.to, rule, c.broken)
		}
	}
}

// unwalked are the top-level directories that hold no package of the module.
var unwalked = []string{"captures", "docs", ".git"}

// kept returns the directories of the work tree at root that hold a file git tracks or would take, which leaves out every
// directory git ignores: raw data can sit at any ignored path. It is nil where root is no work tree, and then all are kept.
func kept(root string) (map[string]bool, error) {
	cmd := exec.Command("git", "-C", root, "ls-files", "-z", "--cached", "--others", "--exclude-standard")
	out, err := cmd.Output()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	dirs := map[string]bool{".": true}
	for _, f := range strings.Split(string(out), "\x00") {
		for d := path.Dir(f); !dirs[d]; d = path.Dir(d) {
			dirs[d] = true
		}
	}
	return dirs, nil
}

// skipped reports whether the walk from root leaves the directory dir out.
func skipped(root, dir string, keep map[string]bool) bool {
	rel, _ := filepath.Rel(root, dir)
	name := filepath.Base(dir)
	return dir != root && (slices.Contains(unwalked, name) && filepath.Dir(dir) == root || name == "testdata" ||
		strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") || keep != nil && !keep[filepath.ToSlash(rel)])
}

// goFiles calls visit with every Go file of the module at root that the walk reaches, and the module-relative directory it is
// in, which is "" for the module root.
func goFiles(root string, visit func(file, dir string) error) error {
	keep, err := kept(root)
	if err != nil {
		return err
	}
	return filepath.WalkDir(root, func(file string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if skipped(root, file, keep) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(file, ".go") {
			return nil
		}
		rel, _ := filepath.Rel(root, filepath.Dir(file))
		return visit(file, strings.TrimPrefix(filepath.ToSlash(rel), "."))
	})
}

// libraries are the third-party modules only the test harness links, and where each may be imported from: the Go client
// from any harness package and any test file, a client's own driver module from nowhere else.
var libraries = []struct{ prefix, from string }{
	{"github.com/stmcginnis/gofish", "testing"},
	{"github.com/bmc-toolbox/", "testing/clients/bmclib"},
	{"github.com/bougou/go-ipmi", "testing/clients/goipmi"},
}

// external names the rule a file breaks by importing a third-party module, or "" when it breaks none.
func external(from, imported, file string) string {
	if strings.HasPrefix(imported, "github.com/danielgtaylor/huma/") && !within(from, "operator") {
		return "the operator API framework is linked by the operator package alone"
	}
	for _, l := range libraries {
		testFile := l.from == "testing" && strings.HasSuffix(file, "_test.go")
		if strings.HasPrefix(imported, l.prefix) && !within(from, l.from) && !testFile {
			return "the module " + l.prefix + " is linked only by the test harness"
		}
	}
	return ""
}

func TestExternalRules(t *testing.T) {
	for _, c := range []struct {
		from, imported, file string
		broken               bool
	}{
		{"testing/clients", "github.com/stmcginnis/gofish", "gofish.go", false},
		{"testing/clients", "github.com/stmcginnis/gofish/schemas", "gofish.go", false},
		{"node", "github.com/stmcginnis/gofish", "scenarios_test.go", false},
		{"node", "github.com/stmcginnis/gofish", "node.go", true},
		{"serve", "github.com/stmcginnis/gofish/schemas", "serve.go", true},
		{"machine", "github.com/stmcginnis/gofish", "machine_test.go", false},
		{"scenario", "github.com/stmcginnis/gofish", "scenario.go", true},
		{"node", "github.com/stmcginnis/gofishy", "node.go", true},
		{"node", "github.com/stmcginnis/other", "node.go", false},
		{"operator", "github.com/danielgtaylor/huma/v2", "huma.go", false},
		{"operator", "github.com/danielgtaylor/huma/v2/adapters/humago", "huma.go", false},
		{"node", "github.com/danielgtaylor/huma/v2", "node.go", true},
		{"node", "github.com/danielgtaylor/huma/v2", "node_test.go", true},
		{"scenario", "github.com/danielgtaylor/huma/v2/adapters/humago", "scenario.go", true},
		{"testing/clients/bmclib", "github.com/bmc-toolbox/bmclib/v2", "main.go", false},
		{"testing/clients/bmclib", "github.com/bmc-toolbox/common", "main.go", false},
		{"testing/clients", "github.com/bmc-toolbox/bmclib/v2", "bmclib.go", true},
		{"testing/clients", "github.com/bmc-toolbox/bmclib/v2", "bmclib_test.go", true},
		{"node", "github.com/bmc-toolbox/bmclib/v2/providers", "scenarios_test.go", true},
		{"", "github.com/bmc-toolbox/common", "main.go", true},
		{"testing/clients/goipmi", "github.com/bougou/go-ipmi/pkg/types", "main.go", false},
		{"internal/rmcp", "github.com/bougou/go-ipmi/pkg/types", "goipmi_test.go", true},
	} {
		if rule := external(c.from, c.imported, c.file); (rule != "") != c.broken {
			t.Errorf("%s/%s importing %s breaks %q, want broken %v", c.from, c.file, c.imported, rule, c.broken)
		}
	}
}

// layers are the packages the walk must find, so that none goes unchecked.
var layers = []string{"machine", "machine/null", "machine/machinetest", "machine/signal", "machine/fw",
	"machine/backend", "controller", "controller/controllertest", "controller/pins", "controller/capability",
	"controller/ipmitable", "controller/literal", "controller/update", "view/https", "view/ipmi", "operator", "node", "serve",
	"compare", "internal/roostcheck", "node/nodetest", "scenario", "admission", "internal/jsonwalk",
	"ingest/placement", "ingest/recorded", "ingest/replica", "machine/vm", "internal/qemu/qmp", "machine/vm/efivars",
	"internal/rmcp", "internal/rfbody", "machine/software"}

// hostName names the rule a file breaks by holding the name of the program that runs a host, in any case, or "" when it
// breaks none: only the package that runs one, and what composes a node, know it.
func hostName(from string, src []byte) string {
	barred := within(from, "controller") || within(from, "view") || within(from, "operator") ||
		within(from, "machine") && !within(from, "machine/vm")
	if barred && strings.Contains(strings.ToLower(string(src)), "qemu") {
		return "only its own package knows it by name"
	}
	return ""
}

// walkLayers reads every Go file of the module at root and returns the layers it found and each import that breaks a rule.
func walkLayers(root string) (seen, broken []string, err error) {
	err = goFiles(root, func(path, from string) error {
		if slices.Contains(layers, from) && !slices.Contains(seen, from) {
			seen = append(seen, from)
		}
		src, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		f, err := parser.ParseFile(token.NewFileSet(), path, src, parser.ImportsOnly)
		if err != nil {
			return err
		}
		name := filepath.Base(path)
		if rule := hostName(from, src); rule != "" {
			broken = append(broken, path+" names the host's virtual machine: "+rule)
		}
		for _, imp := range f.Imports {
			imported, _ := strconv.Unquote(imp.Path.Value)
			if slices.Contains(parsers, imported) && !slices.Contains([]string{"internal/command"}, from) {
				broken = append(broken, path+" imports "+imported+": only the command package parses a command line")
			}
			if rule := external(from, imported, name); rule != "" {
				broken = append(broken, path+" imports "+imported+": "+rule)
			}
			to := relative(imported)
			if to == "" || from == "" { // the module root's own files are no layer, though they are the release command
				continue
			}
			if rule := cmp.Or(crossing(from, to), testOnly(to, name), oracle(from, to, name),
				runner(from, to, name)); rule != "" {
				broken = append(broken, path+" imports "+imported+": "+rule)
			}
		}
		return nil
	})
	return seen, broken, err
}

// Every file of every package, tagged or not, keeps to the layer rules. The module is walked rather than listed with the
// go tool, so that the test cache sees a file added to it.
func TestLayers(t *testing.T) {
	seen, broken, err := walkLayers("../../..")
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range broken {
		t.Error(b)
	}
	for _, layer := range layers {
		if !slices.Contains(seen, layer) {
			t.Errorf("package %s was not found, so its imports went unchecked", layer)
		}
	}
}

// The walk catches a file of a package that no rule names the layer of, by a third-party import alone: the rule is made
// before an import of this module is looked for.
func TestLayersPlanted(t *testing.T) {
	plant := func(t *testing.T, dir, file, imported string) []string {
		t.Helper()
		root := t.TempDir()
		if err := os.MkdirAll(filepath.Join(root, dir), 0o700); err != nil {
			t.Fatal(err)
		}
		src := "package p\n\nimport _ \"" + imported + "\"\n"
		if err := os.WriteFile(filepath.Join(root, dir, file), []byte(src), 0o600); err != nil {
			t.Fatal(err)
		}
		_, broken, err := walkLayers(root)
		if err != nil {
			t.Fatal(err)
		}
		return broken
	}
	if got := plant(t, "serve", "serve.go", "github.com/stmcginnis/gofish"); len(got) != 1 {
		t.Errorf("a release package importing gofish: %v", got)
	}
	if got := plant(t, "machine", "machine.go", "github.com/sineferro/roost/wire"); len(got) != 1 {
		t.Errorf("the machine importing a protocol of the roost module's: %v", got)
	}
	if got := plant(t, "node", "node.go", "github.com/sineferro/roost/format/roostdir"); len(got) != 1 {
		t.Errorf("the node importing the roost: %v", got)
	}
	if got := plant(t, ".", "main.go", "github.com/stmcginnis/gofish"); len(got) != 1 {
		t.Errorf("the release command importing gofish: %v", got)
	}
	if got := plant(t, "testing/clients", "gofish.go", "github.com/stmcginnis/gofish"); len(got) != 0 {
		t.Errorf("the harness importing gofish: %v", got)
	}
	if got := plant(t, "testing/clients", "bmclib.go", "github.com/bmc-toolbox/bmclib/v2"); len(got) != 1 {
		t.Errorf("the harness importing bmclib: %v", got)
	}
	if got := plant(t, "testing/clients/bmclib", "main.go", "github.com/bmc-toolbox/bmclib/v2"); len(got) != 0 {
		t.Errorf("the driver importing bmclib: %v", got)
	}
}

// importerCalls and platformCalls are the calls that start a read of a capture and of a platform tree.
var (
	importerCalls = []string{"Import", "ImportRecords"}
	platformCalls = []string{"Load", "LoadBundles"}
)

// calls lists the calls of names, of the package at path, that each non-test file under root makes, as file:call.
func calls(root, path string, names []string) (found []string, err error) {
	err = goFiles(root, func(file, _ string) error {
		if strings.HasSuffix(file, "_test.go") {
			return nil
		}
		f, err := parser.ParseFile(token.NewFileSet(), file, nil, 0)
		if err != nil {
			return err
		}
		local := ""
		for _, imp := range f.Imports {
			if p, _ := strconv.Unquote(imp.Path.Value); p == path {
				local = filepath.Base(p)
				if imp.Name != nil {
					local = imp.Name.Name
				}
			}
		}
		if local == "" {
			return nil
		}
		ast.Inspect(f, func(n ast.Node) bool {
			if sel, ok := n.(*ast.SelectorExpr); ok {
				if id, ok := sel.X.(*ast.Ident); ok && id.Name == local && slices.Contains(names, sel.Sel.Name) {
					rel, _ := filepath.Rel(root, file)
					found = append(found, filepath.ToSlash(rel)+":"+sel.Sel.Name)
				}
			}
			return true
		})
		return nil
	})
	return found, err
}

// reads says whether file may start a read of what a start is made of: admission resolves a start, the importer is what it
// reads with, and the node tests' double imports the captures that they make.
func reads(file string, allowed ...string) bool {
	return slices.ContainsFunc(allowed, func(dir string) bool { return strings.HasPrefix(file, dir+"/") })
}

func TestStartsAreResolvedNotRead(t *testing.T) {
	for _, c := range []struct {
		path    string
		names   []string
		allowed []string
	}{
		{module + "/ingest/importer", importerCalls, []string{"admission", "ingest/importer", "node/nodetest"}},
		{"github.com/sineferro/roost/platform", platformCalls, []string{"admission"}},
	} {
		found, err := calls("../../..", c.path, c.names)
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range found {
			if !reads(f, c.allowed...) {
				t.Errorf("%s calls into %s: a start is resolved by admission alone", f, c.path)
			}
		}
	}
}

// The walk leaves out a directory git ignores, since raw data can sit at any ignored path, and reads the rest of the tree.
func TestLayersIgnored(t *testing.T) {
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	root := t.TempDir()
	if out, err := exec.Command("git", "-C", root, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, out)
	}
	src := []byte("package p\n\nimport _ \"github.com/stmcginnis/gofish\"\n")
	for _, dir := range []string{"raw/serve", "serve"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, dir, "serve.go"), src, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, ".gitignore"), []byte("/raw/\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, broken, err := walkLayers(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(broken) != 1 || !strings.HasPrefix(broken[0], filepath.Join(root, "serve", "serve.go")+" ") {
		t.Errorf("the walk reported %v; want the tracked package's file alone, none of the ignored directory's", broken)
	}
}

// The scan finds a call made under any name the package is imported by, and none made of another package's function.
func TestCallsPlanted(t *testing.T) {
	plant := func(t *testing.T, src string) []string {
		t.Helper()
		root := t.TempDir()
		if err := os.MkdirAll(filepath.Join(root, "serve"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, "serve", "serve.go"), []byte(src), 0o600); err != nil {
			t.Fatal(err)
		}
		found, err := calls(root, module+"/ingest/importer", importerCalls)
		if err != nil {
			t.Fatal(err)
		}
		return found
	}
	const head = "package serve\n\nimport imp \"" + module + "/ingest/importer\"\n\n"
	call := head + "func f() { imp.Import(\"\", imp.Options{}) }\n"
	if got := plant(t, call); !slices.Equal(got, []string{"serve/serve.go:Import"}) {
		t.Errorf("a call made through an alias: %v", got)
	}
	if got := plant(t, head+"var _ imp.Options\nfunc f() { other.Import() }\n"); len(got) != 0 {
		t.Errorf("no call of the importer's: %v", got)
	}
}

// The host port is the machine's alone, and what runs a host in a VM is known by name to its own package and to what
// composes a node.
func TestHostPortRules(t *testing.T) {
	t.Run("T-HOST-005", func(t *testing.T) {
		for _, c := range []struct {
			from, imported, text string
			broken               bool
		}{
			{"machine", "machine/backend", "", false},
			{"machine/machinetest", "machine/backend", "", false},
			{"machine/vm", "machine/backend", "", false},
			{"controller", "machine/backend", "", true},
			{"controller/capability", "machine/backend", "", true},
			{"view/ipmi", "machine/backend", "", true},
			{"operator", "machine/backend", "", true},
			{"node", "machine/backend", "", true},
			{"serve", "machine/backend", "", true},
			{"node", "machine/vm", "", false},
			{"machine/vm", "machine/vm/efivars", "", false},
			{"machine", "machine/vm", "", true},
			{"machine/vm", "machine/software", "", true},
			{"controller", "machine/software", "", true},
			{"node", "machine/software", "", false},
			{"machine/machinetest", "machine/vm", "", true},
			{"controller", "machine/vm", "", true},
			{"view/https", "machine/vm", "", true},
			{"operator", "machine/vm/efivars", "", true},
			{"machine/vm", "", "qemu-system", false},
			{"machine/vm/efivars", "", "QEMU", false},
			{"node", "", "QEMU", false},
			{"machine", "", "qemu", true},
			{"machine/backend", "", "QEMU", true},
			{"machine/vmx", "", "QEMU", true},
			{"controller", "", "Qemu", true},
			{"view/ipmi", "", "qemu", true},
			{"operator", "", "QEMU", true},
			{"operator", "", "a virtual machine", false},
		} {
			root := t.TempDir()
			src := "package p\n\n// " + c.text + "\n"
			if c.imported != "" {
				src = "package p\n\nimport _ \"" + module + "/" + c.imported + "\"\n"
			}
			if err := os.MkdirAll(filepath.Join(root, c.from), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, c.from, "p.go"), []byte(src), 0o600); err != nil {
				t.Fatal(err)
			}
			_, broken, err := walkLayers(root)
			if err != nil {
				t.Fatal(err)
			}
			if len(broken) > 1 || (len(broken) == 1) != c.broken {
				t.Errorf("%s with import %q and text %q breaks %q, want broken %v", c.from, c.imported, c.text, broken, c.broken)
			}
		}
	})
}
