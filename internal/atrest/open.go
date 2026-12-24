// SPDX-License-Identifier: BSD-3-Clause

//go:build unix

package atrest

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/internal/exit"
)

const (
	// maxLinks bounds the symlinks followed in one path, as the kernel does, so a loop ends.
	maxLinks = 40
	// maxName is the longest path element the filesystems tyto writes to take.
	maxName = 255
	// lockWait bounds the wait on a lock another holds. A brief foreign lock, such as a temp cleaner's as it walks the
	// tree, is not a capture holding the directory.
	lockWait = time.Second
)

// The directories under a root that a raw output is made in.
const (
	Captures = "captures"
	Staging  = "raw"
)

// ErrExists is the refusal of an output path that is already there.
var ErrExists = errors.New("exists")

// Lock takes a lock on the directory dir, exclusive or shared, waiting at most a second on clk while another holds it.
// The kernel drops it when the returned file is closed or the process ends.
func Lock(clk clock.Clock, dir string, exclusive bool) (*os.File, error) {
	f, err := os.Open(dir)
	if err != nil {
		return nil, err
	}
	fd, how := int(f.Fd()), syscall.LOCK_SH
	if exclusive {
		how = syscall.LOCK_EX
	}
	if err := syscall.Flock(fd, how|syscall.LOCK_NB); err != syscall.EWOULDBLOCK {
		if err != nil {
			f.Close()
			return nil, err
		}
		return f, nil
	}
	// Closing a file does not wake a flock blocked on it, so a lock given up on is let go of once granted.
	took, gaveUp := make(chan error), make(chan struct{})
	go func() {
		err := syscall.Flock(fd, how)
		for err == syscall.EINTR {
			err = syscall.Flock(fd, how)
		}
		granted(dir)
		select {
		case took <- err:
		case <-gaveUp:
			f.Close()
		}
	}()
	wait := clk.NewTimer(lockWait)
	defer wait.Stop()
	select {
	case err := <-took:
		if err != nil {
			f.Close()
			return nil, err
		}
		return f, nil
	case <-wait.C():
		close(gaveUp)
		return nil, syscall.EWOULDBLOCK
	}
}

// Kind is how a failure from the system is reported: one the operator can fix is a usage error, anything else
// internal.
func Kind(err error) exit.Kind { return kindOf(err) }

// Dir is an output directory made by Open.
type Dir struct {
	Path string
}

func fail(kind exit.Kind, format string, a ...any) error {
	return &exit.Error{Kind: kind, Err: fmt.Errorf(format, a...)}
}

// kindOf is how a failure from the system is reported: one the operator can fix (no permission, a read-only
// filesystem, a full disk or quota, an immutable directory, a name too long, an entry in the way) is a usage
// error, anything else internal.
func kindOf(err error) exit.Kind {
	for _, errno := range []error{syscall.EACCES, syscall.EROFS, syscall.ENOSPC, syscall.EDQUOT, syscall.EPERM,
		syscall.ENAMETOOLONG, syscall.EEXIST} {
		if errors.Is(err, errno) {
			return exit.Usage
		}
	}
	return exit.Internal
}

// Open makes the directory a raw output is written into: a new one, private to its owner, that git
// ignores. An empty out names captures/raw/<label>-<time> under base when one is given, else under the root of
// the git work tree holding the working directory, else under the working directory itself.
func Open(base, out, label string, now time.Time) (Dir, error) {
	if label == "" || label == "." || label == ".." || strings.ContainsAny(label, "/\x00") {
		return Dir{}, fail(exit.Usage, "label %q is not one path element", label)
	}
	if strings.Contains(out, "\x00") {
		return Dir{}, fail(exit.Usage, "out %q holds a NUL", out)
	}
	name := label + "-" + now.UTC().Format("20060102T150405Z")
	elems := strings.Split(out, "/")
	if out == "" {
		elems = []string{name}
	}
	for _, elem := range elems {
		if len(elem) > maxName {
			return Dir{}, fail(exit.Usage, "%q is longer than %d bytes", elem, maxName)
		}
	}
	wd, err := os.Getwd()
	if err != nil {
		return Dir{}, fail(kindOf(err), "working directory: %v", err)
	}
	if out == "" {
		root, err := rawRoot(base, wd)
		if err != nil {
			return Dir{}, err
		}
		out = filepath.Join(root, Captures, Staging, name)
	} else if !filepath.IsAbs(out) {
		out = wd + "/" + out
	}
	existing, missing, err := resolve(out)
	if err != nil {
		return Dir{}, err
	}
	if len(missing) == 0 {
		return Dir{}, fail(exit.Usage, "%s: %w", existing, ErrExists)
	}
	full := filepath.Join(existing, filepath.Join(missing...))
	root, err := os.OpenRoot(existing)
	if err != nil {
		return Dir{}, fail(kindOf(err), "%v", err)
	}
	defer root.Close()
	if tree := workTree(existing); tree != "" {
		if err := checkIgnored(tree, full+"/"); err != nil {
			return Dir{}, err
		}
	}
	if err := mkdirs(root, missing, full); err != nil {
		return Dir{}, err
	}
	return Dir{Path: full}, nil
}

// Retake is the directory out, which an earlier Open made and its caller left with nothing begun in it: it is still one
// private to its owner, that git ignores. What it holds is the caller's to judge.
func Retake(out string) (Dir, error) {
	path, err := filepath.Abs(out)
	if err != nil {
		return Dir{}, fail(kindOf(err), "working directory: %v", err)
	}
	if path, err = filepath.EvalSymlinks(path); err != nil {
		return Dir{}, fail(kindOf(err), "%v", err)
	}
	info, err := os.Lstat(path)
	if err != nil {
		return Dir{}, fail(kindOf(err), "%v", err)
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.IsDir() || info.Mode().Perm() != 0o700 || int(st.Uid) != os.Geteuid() {
		return Dir{}, fail(exit.Usage, "%s: %w", path, ErrExists)
	}
	if err := CheckIgnored(path); err != nil {
		return Dir{}, err
	}
	return Dir{Path: path}, nil
}

// rawRoot is the directory captures/raw is under: the base, which must be there, else the root of the git work tree
// holding the working directory, else the working directory.
func rawRoot(base, wd string) (string, error) {
	if base != "" {
		if !filepath.IsAbs(base) {
			base = wd + "/" + base
		}
		root, missing, err := resolve(base)
		if err != nil {
			return "", err
		}
		if len(missing) > 0 {
			return "", fail(exit.Usage, "%s: not there", root)
		}
		return root, nil
	}
	root, _, err := resolve(wd)
	if err != nil {
		return "", err
	}
	if tree := workTree(root); tree != "" {
		root = tree
	}
	return root, nil
}

// mkdirs makes the missing directories through root, opened before git judged them, so a link swapped in
// for that directory cannot move them. The last one is recorded at once, by a handle where one opens, and
// undoing a failure removes only it, while still the same: a parent may be one another run has begun to use.
func mkdirs(root *os.Root, missing []string, full string) error {
	type dir struct {
		name string
		info fs.FileInfo
	}
	var made *dir
	undo := func(err error) error {
		if made != nil {
			if info, lerr := root.Lstat(made.name); lerr == nil && os.SameFile(info, made.info) {
				_ = root.Remove(made.name)
			}
		}
		return err
	}
	var name string
	var info fs.FileInfo
	for i, elem := range missing {
		name = filepath.Join(name, elem)
		path := filepath.Join(root.Name(), name)
		err := root.Mkdir(name, 0o700)
		mine := err == nil
		switch {
		case mine:
			// A umask can leave the owner unable to open it; then its entry is the identity to go by.
			if info, err = handleInfo(root, name); err != nil {
				info, err = root.Lstat(name)
			}
		case i < len(missing)-1 && errors.Is(err, fs.ErrExist):
			info, err = root.Lstat(name)
		}
		if errors.Is(err, fs.ErrExist) {
			return undo(fail(exit.Usage, "%s: %w", path, ErrExists))
		}
		if err != nil {
			return undo(fail(kindOf(err), "%s: %v", path, errors.Unwrap(err)))
		}
		if !info.IsDir() {
			return undo(fail(exit.Usage, "%s: not a directory", path))
		}
		if mine && i == len(missing)-1 {
			made = &dir{name, info}
		}
	}
	got, _, _ := resolve(full)
	there, _ := os.Lstat(full)
	if got != full || !os.SameFile(there, info) {
		return undo(fail(exit.Internal, "%s moved while it was made", full))
	}
	return nil
}

func handleInfo(root *os.Root, name string) (fs.FileInfo, error) {
	f, err := root.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return f.Stat()
}

// resolve follows path as the kernel would: a ".." after a symlink goes to the parent of its target,
// so the path is never cleaned as text first. It returns the longest part that exists, absolute with
// its symlinks resolved, and the elements below it that do not; a ".." among those, a dangling link,
// a loop, or a file in the middle is refused.
func resolve(path string) (existing string, missing []string, err error) {
	elems := strings.Split(path, "/")
	cur, linked, links := "/", 0, 0
	isDir := true
	refuse := func(kind exit.Kind, why string) (string, []string, error) {
		return "", nil, fail(kind, "%s: %s", path, why)
	}
	for len(elems) > 0 {
		elem := elems[0]
		elems = elems[1:]
		fromLink := linked > 0
		if fromLink {
			linked--
		}
		if elem == "" || elem == "." {
			continue
		}
		if !isDir {
			return refuse(exit.Usage, "runs through a file")
		}
		if elem == ".." {
			if missing != nil {
				return refuse(exit.Usage, "has .. after a part that does not exist")
			}
			cur = filepath.Dir(cur)
			continue
		}
		if missing != nil {
			missing = append(missing, elem)
			continue
		}
		next := filepath.Join(cur, elem)
		info, err := os.Lstat(next)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			if fromLink {
				return refuse(exit.Usage, "runs through a dangling link")
			}
			missing = []string{elem}
		case err != nil:
			return refuse(kindOf(err), err.Error())
		case info.Mode()&fs.ModeSymlink != 0:
			if links++; links > maxLinks {
				return refuse(exit.Usage, "has too many links")
			}
			target, err := os.Readlink(next)
			if err != nil {
				return refuse(kindOf(err), err.Error())
			}
			if filepath.IsAbs(target) {
				cur = "/"
			}
			parts := strings.Split(target, "/")
			elems = append(parts, elems...)
			linked += len(parts)
		default:
			cur, isDir = next, info.IsDir()
		}
	}
	return cur, missing, nil
}

// WorkTree is the nearest directory from dir upward that holds a .git entry, or "" for none.
func WorkTree(dir string) string { return workTree(dir) }

// workTree is the nearest directory from dir upward that holds a .git entry, or "" for none. An entry
// that cannot be looked at is taken as one, so git is asked and fails rather than the check being skipped.
func workTree(dir string) string {
	for d := dir; ; d = filepath.Dir(d) {
		if _, err := os.Lstat(filepath.Join(d, ".git")); !errors.Is(err, fs.ErrNotExist) {
			return d
		}
		if d == filepath.Dir(d) {
			return ""
		}
	}
}

// checkIgnored refuses a path that git, run in root, does not ignore, and a root git does not take for its
// work tree. A directory's path ends in a slash, so a pattern for directories matches one not yet made.
func checkIgnored(root, path string) error {
	top, err := git(exec.Command("git", "rev-parse", "--show-toplevel"), root, "")
	if err != nil {
		return err
	}
	if top = strings.TrimSuffix(top, "\n"); top != root {
		return fail(exit.Internal, "git in %s takes %s for its work tree", root, top)
	}
	_, err = git(exec.Command("git", "check-ignore", "-q", "-z", "--stdin"), root, path+"\x00")
	var ee *exec.ExitError
	if errors.As(err, &ee) && ee.ExitCode() == 1 {
		return fail(exit.Usage, "%s is not ignored by git", strings.TrimSuffix(path, "/"))
	}
	return err
}

// git runs cmd in root with stdin and returns its output. No git to run is a usage error, since the
// operator can put one on PATH; any other failure is internal, keeping git's first line and exit status.
func git(cmd *exec.Cmd, root, stdin string) (string, error) {
	var stdout, stderr strings.Builder
	cmd.Stdin, cmd.Stdout, cmd.Stderr, cmd.Dir, cmd.Env = strings.NewReader(stdin), &stdout, &stderr, root, gitEnv(root)
	err := cmd.Run()
	switch {
	case err == nil:
		return stdout.String(), nil
	case errors.Is(err, exec.ErrNotFound):
		return "", fail(exit.Usage, "no git to judge %s by: %v", root, err)
	default:
		reason, _, _ := strings.Cut(stderr.String(), "\n")
		return "", fail(exit.Internal, "git %s in %s: %w: %s", cmd.Args[1], root, err, reason)
	}
}

// gitEnv is the caller's environment without what would point git at another repository or add
// configuration, and with a ceiling above root, so the repository asked is the one whose .git is in
// root and a .git there that git will not read is a failure, not a question for a work tree above.
func gitEnv(root string) []string {
	var env []string
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		switch {
		case slices.Contains([]string{"GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_COMMON_DIR", "GIT_NAMESPACE",
			"GIT_CONFIG_PARAMETERS", "GIT_CONFIG_COUNT"}, k):
		case strings.HasPrefix(k, "GIT_CONFIG_KEY_"), strings.HasPrefix(k, "GIT_CONFIG_VALUE_"):
		default:
			env = append(env, kv)
		}
	}
	return append(env, "GIT_CEILING_DIRECTORIES="+filepath.Dir(root))
}

// CheckIgnored refuses the absolute path of a directory, which need not exist, that the git work tree holding it does
// not ignore. A path outside any work tree passes.
func CheckIgnored(path string) error { return checkIgnoredAt(path, "/") }

// CheckIgnoredFile is CheckIgnored for a file, which a pattern for directories alone does not ignore.
func CheckIgnoredFile(path string) error { return checkIgnoredAt(path, "") }

func checkIgnoredAt(path, suffix string) error {
	existing, missing, err := resolve(path)
	if err != nil {
		return err
	}
	if tree := workTree(existing); tree != "" {
		return checkIgnored(tree, filepath.Join(existing, filepath.Join(missing...))+suffix)
	}
	return nil
}
