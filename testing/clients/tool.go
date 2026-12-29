// SPDX-License-Identifier: BSD-3-Clause

package clients

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/sineferro/roost/format/roostdir"
	"github.com/sineferro/roost/format/toolfile"
	"github.com/sineferro/tyto/scenario"
)

// The reasons a tool is refused or fails, each fixed: an error names the tool and one of these, and holds nothing a
// BMC, the tool or the call said.
var (
	// ErrToolBuild is the reason a tool's build failed, ran too long or was cut off.
	ErrToolBuild = errors.New("the tool's build failed")
	// ErrToolPin is the reason a prebuilt tool is not the file its definition pins.
	ErrToolPin      = errors.New("a tool that is not the one its pin names")
	errNoExe        = errors.New("no executable where the tool's definition puts it")
	errSource       = errors.New("a source directory the roost lacks, or one past its limits or holding a link or a special file")
	errToolFile     = errors.New("a tool file the roost lacks, or one that is not a valid tool")
	errToolSize     = errors.New("a tool file past its size bound")
	errStart        = errors.New("the tool could not be started, or its run failed")
	errHeld         = errors.New("a child of the tool outlived it, holding its outputs")
	errAuth         = errors.New("an authentication the tool's definition does not give, or the call cannot")
	errSubstitute   = errors.New("an address or a datum a placeholder cannot take")
	errNotInstalled = errors.New("a tool that was never installed")
	errLeft         = errors.New("a directory of the tool's run or build that could not be removed")
	errChanged      = errors.New("sources that changed while the build copied them")
)

// toolFail is err as it concerns the tool called name.
func toolFail(name string, err error) error { return fmt.Errorf("clients: tool %q: %w", name, err) }

// Tool is an installed roost tool: where its executable is, and how one run of it is made.
type Tool struct {
	name, exe, install string
	sum                string // the hash a prebuilt executable must still have; empty for a built one
	argv               []string
	auth               map[string][]string
	env                map[string]string
	limit              time.Duration
}

// The bounds on what a tool's build is given, which the roost's own check holds a roost to as well: an executor
// reached without that check must not be made to exhaust memory or disk by a source directory.
const (
	maxSrcEntries = 8192
	maxSrcBytes   = 64 << 20
	maxSrcLevels  = 32
	maxToolFile   = 64 << 10
	maxPrebuilt   = 1 << 30
)

// keyPrefix versions what a cache key is made of, and what a cache entry holds.
const keyPrefix = "tyto-tool 3"

// stamp is the file of a cache entry that its build writes last: an entry without it is one a build never finished.
const stamp = "complete"

// InstallTool makes the tool the roost at roostDir holds as name ready to run, read from the bytes of its file that
// are also its cache key. A prebuilt tool is checked against its pin. A built one is built into cacheRoot, once for
// each hash of its file and its sources, which is where a later install finds it. A build runs in place, under the
// entry's lock and within the build's timeout, so that the {install} it is given is where the tool stays.
func InstallTool(ctx context.Context, roostDir, name, cacheRoot string) (Tool, error) {
	if !filepath.IsLocal(name) || strings.ContainsRune(name, '/') {
		return Tool{}, toolFail(name, errToolFile)
	}
	r, err := roostdir.Open(roostDir)
	if err != nil {
		return Tool{}, toolFail(name, errToolFile)
	}
	defer r.Close()
	file, err := readCapped(r.Dir(), "tools/"+name+".yaml", maxToolFile)
	switch {
	case errors.Is(err, errToolSize):
		return Tool{}, toolFail(name, errToolSize)
	case err != nil:
		return Tool{}, toolFail(name, errToolFile)
	}
	t, err := toolfile.Read(file)
	if err != nil {
		return Tool{}, toolFail(name, errToolFile)
	}
	tool := Tool{name: name, argv: t.Run.Argv, env: t.Run.Env, auth: t.Run.Auth, limit: t.Run.Limit()}
	if t.Prebuilt != nil {
		tool.exe, tool.sum = t.Prebuilt.Path, t.Prebuilt.SHA256
		if err := checkSum(tool.exe, tool.sum); err != nil {
			return Tool{}, toolFail(name, err)
		}
		return tool, nil
	}
	dir, err := installBuilt(ctx, r, name, t, file, cacheRoot)
	if err != nil {
		return Tool{}, toolFail(name, err)
	}
	tool.install, tool.exe = filepath.Join(dir, "install"), filepath.Join(dir, "install", t.Build.Exe)
	return tool, nil
}

// checkSum hashes the file at path, which it reads once and at most maxPrebuilt bytes of, and compares the hash with
// want.
func checkSum(path, want string) error {
	f, err := os.Open(path)
	if err != nil {
		return errNoExe
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(f, maxPrebuilt+1))
	switch {
	case err != nil:
		return errNoExe
	case n > maxPrebuilt || hex.EncodeToString(h.Sum(nil)) != want:
		return ErrToolPin
	}
	return nil
}

// installBuilt is the directory holding the install of the tool t, built if the cache does not hold it complete. Its
// key is made from file, which t was read from, and from the sources; a build checks that its copy of the sources has
// that key as well.
func installBuilt(ctx context.Context, r *roostdir.Roost, name string, t *toolfile.Tool, file []byte, cacheRoot string) (
	_ string, err error) {
	var files []source
	var sub *os.Root
	switch src, err := r.ToolSource(name, t); {
	case err != nil:
		return "", errSource
	case src != "":
		if sub, err = r.Dir().OpenRoot("tools/" + src); err != nil {
			return "", errSource
		}
		defer sub.Close()
		if files, err = list(sub); err != nil {
			return "", errSource
		}
	}
	key, err := sourceKey(sub, files, file)
	if err != nil {
		return "", errSource
	}
	if cacheRoot, err = filepath.Abs(cacheRoot); err != nil {
		return "", errStart
	}
	if err := os.MkdirAll(cacheRoot, 0o700); err != nil {
		return "", errStart
	}
	lock, err := lockKey(filepath.Join(cacheRoot, key+".lock"))
	if err != nil {
		return "", errStart
	}
	defer lock.Close()
	final := filepath.Join(cacheRoot, key)
	if _, err := os.Stat(filepath.Join(final, stamp)); err == nil {
		return final, hasExe(final, t.Build.Exe)
	}
	if RemoveTree(final) != nil {
		return "", errLeft
	}
	done := false
	defer func() {
		if !done && RemoveTree(final) != nil && err == nil {
			err = errLeft
		}
	}()
	sourcesHashed()
	if err := os.Mkdir(final, 0o700); err != nil {
		return "", errStart
	}
	src := filepath.Join(final, "src")
	if err := copySources(sub, files, src); err != nil {
		return "", errSource
	}
	switch again, err := copiedKey(src, files, file); {
	case err != nil:
		return "", errSource
	case again != key:
		return "", errChanged
	}
	if log, err := build(ctx, final, t.Build); err != nil {
		if !errors.Is(err, ErrToolBuild) {
			return "", err
		}
		return "", fmt.Errorf("%w (log %s)", err, keepLog(log, filepath.Join(cacheRoot, key+".build.log")))
	}
	if err := hasExe(final, t.Build.Exe); err != nil {
		return "", err
	}
	if RemoveTree(src) != nil {
		return "", errLeft
	}
	if err := os.WriteFile(filepath.Join(final, stamp), nil, 0o600); err != nil {
		return "", errStart
	}
	done = true
	return final, nil
}

// lockKey takes the lock of a cache entry, alone, which a build holds while it makes the entry and an install holds
// while it reads whether the entry is complete.
func lockKey(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil { //nolint:gosec // a descriptor is an int
		f.Close()
		return nil, err
	}
	return f, nil
}

// RemoveTree removes dir and everything in it, and where that fails, again once every directory in it is the owner's
// to change: a tool or a build may take that away from its own.
func RemoveTree(dir string) error {
	if os.RemoveAll(dir) == nil {
		return nil
	}
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, _ error) error {
		if d != nil && d.IsDir() {
			_ = os.Chmod(p, 0o700) //nolint:gosec // a directory the owner must change to empty
		}
		return nil
	})
	return os.RemoveAll(dir)
}

// hasExe checks that the build in dir made the executable exe.
func hasExe(dir, exe string) error {
	fi, err := os.Stat(filepath.Join(dir, "install", exe))
	if err != nil || !fi.Mode().IsRegular() || fi.Mode().Perm()&0o100 == 0 || !filepath.IsLocal(exe) {
		return errNoExe
	}
	return nil
}

// keepLog writes a failed build's log where the cache keeps it, and returns where that is, or what there is to say of
// it where that failed.
func keepLog(log []byte, to string) string {
	if os.WriteFile(to, log, 0o600) != nil {
		return "not kept"
	}
	return to
}

// readCapped reads the file at path under root, which must be at most most bytes.
func readCapped(root *os.Root, path string, most int64) ([]byte, error) {
	f, err := root.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, most+1))
	if err == nil && int64(len(b)) > most {
		err = errToolSize
	}
	return b, err
}

// source is a file of a tool's source directory, as it was listed.
type source struct {
	path string
	exec bool
	size int64
}

// list reads the layout of a source directory within its bounds, a batch of entries at a time, refusing a link and any
// special file. Its files come in path order.
func list(root *os.Root) ([]source, error) {
	var files []source
	var entries int
	var total int64
	var walk func(dir string, level int) error
	walk = func(dir string, level int) error {
		d, err := root.Open(dir)
		if err != nil {
			return err
		}
		defer d.Close()
		for {
			es, err := d.ReadDir(256)
			for _, e := range es {
				if entries++; entries > maxSrcEntries {
					return errSource
				}
				p := path.Join(dir, e.Name())
				switch {
				case e.IsDir():
					if level+1 > maxSrcLevels {
						return errSource
					}
					if err := walk(p, level+1); err != nil {
						return err
					}
				case e.Type().IsRegular():
					fi, err := e.Info()
					if err != nil {
						return err
					}
					if total += fi.Size(); total > maxSrcBytes {
						return errSource
					}
					files = append(files, source{p, fi.Mode().Perm()&0o100 != 0, fi.Size()})
				default:
					return errSource
				}
			}
			switch {
			case errors.Is(err, io.EOF):
				return nil
			case err != nil:
				return err
			}
		}
	}
	if err := walk(".", 0); err != nil {
		return nil, err
	}
	slices.SortFunc(files, func(a, b source) int { return strings.Compare(a.path, b.path) })
	return files, nil
}

// sourceKey is the cache key of a build of the files of root by the tool file: the hash of the file and of each
// source file, read only as far as it was listed, as the first 32 hex digits. Every field is length-prefixed, so no
// two different inputs read alike.
func sourceKey(root *os.Root, files []source, file []byte) (string, error) {
	h := sha256.New()
	field := func(b []byte) {
		h.Write(binary.AppendUvarint(nil, uint64(len(b))))
		h.Write(b)
	}
	field([]byte(keyPrefix))
	field([]byte(runtime.GOOS + "/" + runtime.GOARCH))
	field(file)
	for _, f := range files {
		field([]byte(f.path))
		field([]byte{map[bool]byte{false: 0, true: 1}[f.exec]})
		_ = binary.Write(h, binary.BigEndian, f.size)
		if err := stream(root, f, h); err != nil {
			return "", err
		}
	}
	return hex.EncodeToString(h.Sum(nil))[:32], nil
}

// copiedKey is the cache key of the copy in dir of the files.
func copiedKey(dir string, files []source, file []byte) (string, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return "", err
	}
	defer root.Close()
	return sourceKey(root, files, file)
}

// stream writes the bytes of f to w, exactly as many as it was listed with.
func stream(root *os.Root, f source, w io.Writer) error {
	in, err := root.Open(f.path)
	if err != nil {
		return err
	}
	defer in.Close()
	if n, err := io.Copy(w, io.LimitReader(in, f.size)); err != nil || n != f.size {
		return errSource
	}
	return nil
}

// copySources copies the files of root under dir, with the owner's modes alone.
func copySources(root *os.Root, files []source, dir string) error {
	if err := os.Mkdir(dir, 0o700); err != nil {
		return err
	}
	for _, f := range files {
		to := filepath.Join(dir, filepath.FromSlash(f.path))
		if err := os.MkdirAll(filepath.Dir(to), 0o700); err != nil {
			return err
		}
		mode := os.FileMode(0o600)
		if f.exec {
			mode = 0o700
		}
		out, err := os.OpenFile(to, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
		if err != nil {
			return err
		}
		err = stream(root, f, out)
		if cerr := out.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// heldBack are the environment variables that a build is given none of, nor any that begins with testVars: those that name
// or carry the credentials and keys of tyto and of roost.
var heldBack = []string{"TYTO_ROOST", "TYTO_KEY", "TYTO_USER", "TYTO_PASSWORD", "TYTO_ADMIN_TOKEN", "TYTO_ADMIN_READ_TOKEN",
	"ROOST_ROOST", "ROOST_KEY", "ROOST_USER", "ROOST_PASSWORD"}

const testVars = "TYTO_TEST_"

// buildEnv is the caller's own environment without what is held back, and with no Go workspace: a tool is a module of its
// own, and one of a directory above the sources would refuse it.
func buildEnv() []string {
	env := slices.DeleteFunc(os.Environ(), func(kv string) bool {
		name, _, _ := strings.Cut(kv, "=")
		return slices.Contains(heldBack, name) || strings.HasPrefix(name, testVars)
	})
	return append(env, "GOWORK=off")
}

// build runs the steps of b in dir, which holds the copy of the sources in src and gets an install directory, and
// returns the log of the steps. A build the caller ended is the caller's context error, not a failure of the build.
func build(ctx context.Context, dir string, b *toolfile.Build) ([]byte, error) {
	src, install := filepath.Join(dir, "src"), filepath.Join(dir, "install")
	if err := os.Mkdir(install, 0o700); err != nil {
		return nil, errStart
	}
	bctx, cancel := context.WithTimeout(ctx, b.Limit())
	defer cancel()
	sub := strings.NewReplacer("{src}", src, "{install}", install)
	var log capped
	err := func() error {
		for _, step := range b.Steps {
			argv := make([]string, len(step))
			for i, a := range step {
				argv[i] = sub.Replace(a)
			}
			cmd := groupCmd(bctx, argv[0], argv[1:]...)
			cmd.Dir, cmd.Env = src, buildEnv()
			cmd.Stdout, cmd.Stderr = &log, &log
			err := cmd.Run()
			_ = killGroup(cmd)
			if err != nil {
				return err
			}
		}
		return nil
	}()
	switch {
	case err == nil:
		return nil, nil
	case ctx.Err() != nil:
		return nil, ctx.Err()
	}
	return log.Bytes(), ErrToolBuild
}

// groupCmd is a command in a process group of its own, which its context's end kills whole, and which gives up the
// outputs a child holds open after waitAfterKill.
func groupCmd(ctx context.Context, name string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, name, args...) //nolint:gosec // the roost's own tool, and the steps that build it
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return cancelRun(cmd) }
	cmd.WaitDelay = waitAfterKill
	return cmd
}

// cancelRun ends a command whose context ended; a test replaces it to let the command run on.
var cancelRun = killGroup

// killGroup kills every process of the command's group, which a child that outlives its parent is one of. Called once
// the command was waited for, it may name a group with no process left, whose number the system then frees. That is
// safe: process numbers are handed out in turn, so a freed one comes back only once the count has gone round its
// whole range, which no system does between the wait and this call.
func killGroup(cmd *exec.Cmd) error {
	if cmd.Process == nil {
		return nil
	}
	if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
		return err
	}
	return nil
}

// authWord is the word a call's authentication goes by in a tool's definition.
func authWord(c scenario.Call) string {
	switch {
	case c.Token != "":
		return "token"
	case strings.EqualFold(c.Auth, "Basic"):
		return "basic"
	case strings.EqualFold(c.Auth, "Session"):
		return "session"
	}
	return ""
}

// Run runs the tool once as c says, with args after the template's own, and implements scenario.Client. The login or
// the token reaches it only as a file of mode 0600 in a directory of mode 0700 that is also its working directory,
// HOME and TMPDIR. The files and then the directory are removed when the run ends, by a panic as well, and a run whose
// directory could not be removed fails. The call's data goes where the template has {data}; a tool without it takes
// none.
func (t Tool) Run(ctx context.Context, c scenario.Call, args ...string) (ran scenario.Ran, err error) {
	if t.exe == "" {
		return scenario.Ran{}, toolFail(t.name, errNotInstalled)
	}
	var data *string
	if c.Data != "" {
		if !slices.Contains(t.argv, "{data}") {
			return scenario.Ran{}, toolFail(t.name, errSubstitute)
		}
		data = &c.Data
	}
	if c.Addr == "" {
		return scenario.Ran{}, toolFail(t.name, errSubstitute)
	}
	frag, ok := t.auth[authWord(c)]
	if !ok {
		return scenario.Ran{}, toolFail(t.name, errAuth)
	}
	if t.sum != "" {
		if err := checkSum(t.exe, t.sum); err != nil {
			return scenario.Ran{}, toolFail(t.name, err)
		}
	}
	dir, err := os.MkdirTemp("", "tyto-tool-")
	if err != nil {
		return scenario.Ran{}, toolFail(t.name, errStart)
	}
	defer func() {
		if RemoveTree(dir) != nil && err == nil {
			ran, err = scenario.Ran{}, toolFail(t.name, errLeft)
		}
	}()
	var secrets []string
	defer func() {
		for _, f := range secrets {
			_ = os.Remove(f)
		}
	}()
	files, err := credentials(dir, c, frag, &secrets)
	if err != nil {
		return scenario.Ran{}, toolFail(t.name, err)
	}
	auth := make([]string, len(frag))
	for i, a := range frag {
		auth[i] = files.Replace(a)
	}
	argv, err := expandArgv(t.argv, args, auth, data, c.Addr, t.install)
	if err != nil {
		return scenario.Ran{}, toolFail(t.name, err)
	}
	runCtx, cancel := context.WithTimeout(ctx, t.limit)
	defer cancel()
	cmd := groupCmd(runCtx, t.exe, argv...)
	cmd.Dir, cmd.Env = dir, t.environ(dir, c.Addr)
	var out, stderr capped
	cmd.Stdout, cmd.Stderr = &out, &stderr
	err = cmd.Run()
	_ = killGroup(cmd)
	ran = scenario.Ran{Out: out.Bytes(), Err: stderr.Bytes(), Cut: out.over || stderr.over}
	var exit *exec.ExitError
	switch {
	case ctx.Err() != nil && err != nil:
		return scenario.Ran{}, ctx.Err()
	case runCtx.Err() != nil && ctx.Err() == nil:
		return scenario.Ran{}, scenario.ErrTimeout
	case err == nil:
		return ran, nil
	case errors.As(err, &exit):
		ran.Exit = exit.ExitCode()
		return ran, nil
	case errors.Is(err, exec.ErrWaitDelay):
		return scenario.Ran{}, toolFail(t.name, errHeld)
	}
	return scenario.Ran{}, toolFail(t.name, errStart)
}

// credentials writes the files the authentication fragment names, which only the user reads, in dir, adding each to
// written as it is made, and returns the replacer that puts their paths where the fragment has them. A file the call
// has no content for is an error.
func credentials(dir string, c scenario.Call, frag []string, written *[]string) (*strings.Replacer, error) {
	login, token := filepath.Join(dir, "login.json"), filepath.Join(dir, "token")
	uses := func(ph string) bool {
		return slices.ContainsFunc(frag, func(a string) bool { return strings.Contains(a, ph) })
	}
	if uses("{login-file}") {
		b, err := json.Marshal(map[string]string{"user": c.Login.User, "password": c.Login.Password})
		if err != nil || c.Login.User == "" {
			return nil, errAuth
		}
		*written = append(*written, login)
		if err := writeSecret(login, b); err != nil {
			return nil, errStart
		}
	}
	if uses("{token-file}") {
		if c.Token == "" {
			return nil, errAuth
		}
		*written = append(*written, token)
		if err := writeSecret(token, []byte(c.Token)); err != nil {
			return nil, errStart
		}
	}
	return strings.NewReplacer("{login-file}", login, "{token-file}", token), nil
}

// writeSecret writes b to a new file at path that only the user reads.
func writeSecret(path string, b []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(b)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

// environ is the environment of a run, which is the fixed one and the tool's own variables, and nothing of the
// caller's, in the order of their names.
func (t Tool) environ(dir, addr string) []string {
	sub := strings.NewReplacer("{addr}", addr, "{url}", "https://"+addr, "{install}", t.install)
	env := map[string]string{"PATH": "/usr/local/bin:/usr/bin:/bin", "HOME": dir, "TMPDIR": dir, "NO_PROXY": "*", "LC_ALL": "C"}
	for k, v := range t.env {
		env[k] = sub.Replace(v)
	}
	out := make([]string, 0, len(env))
	for _, k := range slices.Sorted(maps.Keys(env)) {
		out = append(out, k+"="+env[k])
	}
	return out
}

// expandArgv is the template's arguments with the placeholders of its places replaced, in a single pass: {args}, {auth}
// and {data} as whole elements, which stand for the step's arguments, the authentication's and the data, and {data}
// for nothing where the step has none; and {addr}, {url} and {install} anywhere. What is spliced in is not read for
// placeholders again. A template element that does not begin with a dash never comes out beginning with one: a
// value that would make it so is refused, so that none becomes an option.
func expandArgv(argv, args, auth []string, data *string, addr, install string) ([]string, error) {
	sub := strings.NewReplacer("{addr}", addr, "{url}", "https://"+addr, "{install}", install)
	out := make([]string, 0, len(argv)+len(args)+len(auth))
	for _, e := range argv {
		switch e {
		case "{args}":
			out = append(out, args...)
		case "{auth}":
			out = append(out, auth...)
		case "{data}":
			if data == nil {
				continue
			}
			if strings.HasPrefix(*data, "-") {
				return nil, errSubstitute
			}
			out = append(out, *data)
		default:
			s := sub.Replace(e)
			if strings.HasPrefix(s, "-") && !strings.HasPrefix(e, "-") {
				return nil, errSubstitute
			}
			out = append(out, s)
		}
	}
	return out, nil
}
