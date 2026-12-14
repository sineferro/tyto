// SPDX-License-Identifier: BSD-3-Clause

package roost

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/sineferro/tyto/internal/yamlread"
)

// The refusals of a tool, after the yamlread kinds, each naming the file and quoting nothing of it. The last two are
// found only by a check of the whole roost.
var (
	ErrTool       = errors.New("is not a valid tool")
	ErrToolSource = errors.New("is a tool source directory outside its limits, or holding a link or a special file")
	ErrToolOrphan = errors.New("is a tool source directory no tool names")
	ErrNoSource   = errors.New("names a source directory the roost does not have")
)

// Tool is one tool file: a program the roost brings to be tested, how it is built or found, how one run of it is made,
// and the form of what it writes. Exactly one of Build and Prebuilt is given.
type Tool struct {
	APIVersion string        `yaml:"apiVersion"`
	Kind       string        `yaml:"kind"`
	Build      *ToolBuild    `yaml:"build"`
	Prebuilt   *ToolPrebuilt `yaml:"prebuilt"`
	Run        ToolRun       `yaml:"run"`
	// Output is "json": standard output is one JSON document; or "text": bytes.
	Output string `yaml:"output"`
}

// ToolBuild is how a tool is built from the sources under tools/ into tyto's cache.
type ToolBuild struct {
	// Src is the directory under tools/ copied for each build; the tool's own name where it has a directory, else none.
	Src string `yaml:"src"`
	// Steps are argvs run in order, the first element of each looked up on the build's PATH.
	Steps [][]string `yaml:"steps"`
	// Exe is the executable, a clean relative path under the installed directory.
	Exe string `yaml:"exe"`
	// Timeout bounds the whole build; absent, it is 15 minutes.
	Timeout *Duration `yaml:"timeout"`
}

// ToolPrebuilt is a tool already installed on the machine that runs the roost.
type ToolPrebuilt struct {
	Path   string `yaml:"path"`
	SHA256 string `yaml:"sha256"`
}

// ToolRun is how one run is made.
type ToolRun struct {
	// Argv are the arguments after the executable, with placeholders.
	Argv []string `yaml:"argv"`
	// Auth gives, by a step's authentication (basic, session or token), the arguments {auth} stands for.
	Auth map[string][]string `yaml:"auth"`
	// Env are variables set beside the fixed ones.
	Env map[string]string `yaml:"env"`
	// Timeout bounds one run; absent, it is 2 minutes.
	Timeout *Duration `yaml:"timeout"`
}

// tools is the layout's directory of tools: <name>.yaml each, and the sources of a tool in <name>/.
const tools = "tools"

// The limits on a directory of tools: bytes per file, files, and bytes in all; and on one file, its nodes, the entries of
// one mapping or sequence, and its nesting. Then what a tool holds: build steps, the arguments of one, of a run and of
// an authentication, the entries of an env and the bytes of one text. A tool's source directory holds at most so many
// entries (files and directories), bytes of files and levels of directories below it.
var (
	maxToolFile, maxTools, maxToolTotal               = 64 << 10, 64, 1 << 20
	maxToolNodes, maxToolWidth, maxToolDepth          = 8 << 10, 256, 8
	maxBuildSteps, maxToolArgv, maxToolFragment       = 16, 64, 16
	maxToolEnv, maxToolText                           = 32, 1 << 10
	maxSourceEntries, maxSourceBytes, maxSourceLevels = 8192, 64 << 20, 32
)

// The bounds of a tool's runs: the longest a build and a run may be given, and what each is without a timeout.
const (
	maxBuildTime, defaultBuildTime = time.Hour, 15 * time.Minute
	maxRunTime, defaultRunTime     = 15 * time.Minute, 2 * time.Minute
)

// Limit is the bound of the whole build.
func (b *ToolBuild) Limit() time.Duration {
	if b.Timeout == nil {
		return defaultBuildTime
	}
	return time.Duration(*b.Timeout)
}

// Limit is the bound of one run.
func (r *ToolRun) Limit() time.Duration {
	if r.Timeout == nil {
		return defaultRunTime
	}
	return time.Duration(*r.Timeout)
}

// toolFile is the name of a tool's file: a name, which a client step names it by, and .yaml.
var toolFile = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}\.yaml$`)

// ReadTool reads one tool file within its limits, refusing one that is not a valid tool.
func ReadTool(data []byte) (*Tool, error) {
	return readTool(data, nil)
}

// readTool is ReadTool charging the file's nodes to shared, when given.
func readTool(data []byte, shared *yamlread.Reader) (*Tool, error) {
	doc, err := yamlread.New(yamlread.Limits{Bytes: maxToolFile, Nodes: maxToolNodes, Width: maxToolWidth,
		Depth: maxToolDepth, KeyWork: 2 * maxToolWidth * maxToolWidth}).Parse(data)
	if err != nil {
		return nil, err
	}
	if shared != nil {
		if err := shared.Walk(doc); err != nil {
			return nil, err
		}
	}
	if err := yamlread.Header(doc, yamlread.APIVersion, "Tool"); err != nil {
		return nil, err
	}
	var t Tool
	if err := yamlread.DecodeText(data, &t); err != nil {
		return nil, err
	}
	if err := t.valid(); err != nil {
		return nil, err
	}
	return &t, nil
}

// Tool is the tool named name, read from its file.
func (r *Roost) Tool(name string) (*Tool, error) {
	label := tools + "/" + name + ".yaml"
	if !toolFile.MatchString(name + ".yaml") {
		return nil, refused(tools, yamlread.ErrMissing)
	}
	switch ok, err := kind(r.root, tools, tools); {
	case err != nil:
		return nil, err
	case !ok:
		return nil, refused(label, yamlread.ErrMissing)
	}
	d, err := r.root.OpenRoot(tools)
	if err != nil {
		return nil, refused(label, yamlread.ErrMissing)
	}
	defer d.Close()
	data, err := yamlread.New(yamlread.Limits{Bytes: maxToolFile, Files: 1, Total: maxToolFile}).File(d.FS(), name+".yaml")
	if err != nil {
		return nil, refused(label, err)
	}
	t, err := ReadTool(data)
	if err != nil {
		return nil, refused(label, err)
	}
	return t, nil
}

// EachTool reads the roost's tools one at a time, in name order, giving each to f, which may keep it or let it go. Their
// files share the directory's limits, and their nodes the roost-wide budget. A roost with no tools directory has none;
// dotfiles are not read. A source directory no tool names is refused here as by a check.
func (r *Roost) EachTool(f func(name string, t *Tool) error) error {
	files, _, err := r.toolLayout()
	if err != nil || len(files) == 0 {
		return err
	}
	d, err := r.root.OpenRoot(tools)
	if err != nil {
		return refused(tools, yamlread.ErrRead)
	}
	defer d.Close()
	names := make([]string, len(files))
	for i, n := range files {
		names[i] = n + ".yaml"
	}
	return eachFile(d, tools, names, maxTools, maxToolFile, maxToolTotal, nodeReader(maxRoostNodes, maxToolWidth, maxToolDepth),
		readTool, f)
}

// toolLayout lists the directory of tools: the names of its tool files, and of its source directories, each sorted and
// without its extension. Anything else but a dotfile is refused, and so is a source directory no tool file names.
func (r *Roost) toolLayout() (files, dirs []string, err error) {
	switch ok, err := kind(r.root, tools, tools); {
	case err != nil:
		return nil, nil, err
	case !ok:
		return nil, nil, nil
	}
	d, err := r.root.Open(tools)
	if err != nil {
		return nil, nil, refused(tools, yamlread.ErrRead)
	}
	defer d.Close()
	for {
		es, err := d.ReadDir(maxTools + 1)
		for _, e := range es {
			if strings.HasPrefix(e.Name(), ".") {
				continue
			}
			stem, yaml := strings.CutSuffix(e.Name(), ".yaml")
			switch {
			case e.Type().IsRegular() && yaml && toolFile.MatchString(e.Name()):
				files = append(files, stem)
			case e.IsDir() && name.MatchString(e.Name()):
				dirs = append(dirs, e.Name())
			default:
				return nil, nil, refused(tools, fmt.Errorf("%w: an entry outside the layout", ErrLayout))
			}
			if len(files) > maxTools || len(dirs) > maxTools {
				return nil, nil, refused(tools, ErrTooMany)
			}
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, nil, refused(tools, yamlread.ErrRead)
		}
	}
	slices.Sort(files)
	slices.Sort(dirs)
	for _, dir := range dirs {
		if !slices.Contains(files, dir) {
			return nil, nil, refused(tools+"/"+dir, ErrToolOrphan)
		}
	}
	return files, dirs, nil
}

// ToolSource is the directory under tools/ that the build of the tool called name copies as its sources: the one its
// src names, which must be there, else the one of its own name where it has one, else none, as is a prebuilt tool's.
func (r *Roost) ToolSource(name string, t *Tool) (string, error) {
	if t.Build == nil {
		return "", nil
	}
	dir, explicit := t.Build.Src, t.Build.Src != ""
	if !explicit {
		dir = name
	}
	fi, err := r.root.Lstat(tools + "/" + dir)
	switch {
	case errors.Is(err, fs.ErrNotExist) || err == nil && !fi.IsDir():
		if explicit {
			return "", refused(tools+"/"+name+".yaml", ErrNoSource)
		}
		return "", nil
	case err != nil:
		return "", refused(tools+"/"+name+".yaml", yamlread.ErrRead)
	}
	return dir, nil
}

// checkTools reads every tool and holds it to the roost: the source directory it names is there, every source directory
// is one a build copies, and each is within its limits and holds nothing but files and directories.
func (r *Roost) checkTools() (map[string]*Tool, error) {
	_, dirs, err := r.toolLayout()
	if err != nil {
		return nil, err
	}
	held, copied := map[string]*Tool{}, map[string]bool{}
	err = r.EachTool(func(name string, t *Tool) error {
		held[name] = t
		dir, err := r.ToolSource(name, t)
		copied[dir] = true
		return err
	})
	if err != nil {
		return nil, err
	}
	for _, dir := range dirs {
		if !copied[dir] {
			return nil, refused(tools+"/"+dir, ErrToolOrphan)
		}
		if err := r.walkSource(dir); err != nil {
			return nil, err
		}
	}
	return held, nil
}

// walkSource holds the source directory tools/dir to its limits, reading nothing of its files: its entries, the bytes of
// its files and its levels, and only files and directories in it.
func (r *Roost) walkSource(dir string) error {
	label := tools + "/" + dir
	top, err := r.root.OpenRoot(label)
	if err != nil {
		return refused(label, yamlread.ErrRead)
	}
	defer top.Close()
	var entries int
	var size int64
	var walk func(in *os.Root, level int) error
	walk = func(in *os.Root, level int) error {
		d, err := in.Open(".")
		if err != nil {
			return refused(label, yamlread.ErrRead)
		}
		defer d.Close()
		for {
			es, err := d.ReadDir(256)
			for _, e := range es {
				if entries++; entries > maxSourceEntries {
					return refused(label, ErrToolSource)
				}
				switch {
				case e.IsDir():
					if level+1 > maxSourceLevels {
						return refused(label, ErrToolSource)
					}
					sub, err := in.OpenRoot(e.Name())
					if err != nil {
						return refused(label, yamlread.ErrRead)
					}
					err = walk(sub, level+1)
					sub.Close()
					if err != nil {
						return err
					}
				case e.Type().IsRegular():
					fi, err := e.Info()
					if err != nil {
						return refused(label, yamlread.ErrRead)
					}
					if size += fi.Size(); size > int64(maxSourceBytes) {
						return refused(label, ErrToolSource)
					}
				default:
					return refused(label, ErrToolSource)
				}
			}
			if errors.Is(err, io.EOF) {
				return nil
			}
			if err != nil {
				return refused(label, yamlread.ErrRead)
			}
		}
	}
	return walk(top, 0)
}
