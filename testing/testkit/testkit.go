// SPDX-License-Identifier: BSD-3-Clause

// Package testkit holds what the tests of several packages would otherwise each write for themselves.
package testkit

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Must fails the test at once when err is not nil.
func Must(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// Isolated runs the tests with the user's home, git configuration and repository out of reach of every git they run,
// the child processes' included, and without the TYTO_ variables of the user's own environment that tyto reads or
// refuses (those of the test lanes, which begin TYTO_TEST_, are kept), and returns their exit code. TestMain passes it
// testing.M's Run, or a function that runs it and then checks more.
func Isolated(run func() int) int {
	tmp, err := filepath.EvalSymlinks(os.TempDir())
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	home, err := os.MkdirTemp(tmp, "home-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer os.RemoveAll(home)
	for k, v := range map[string]string{"HOME": home, "XDG_CONFIG_HOME": home, "GIT_CONFIG_GLOBAL": os.DevNull,
		"GIT_CONFIG_SYSTEM": os.DevNull, "GIT_CEILING_DIRECTORIES": tmp, "LC_ALL": "C"} {
		os.Setenv(k, v)
	}
	for _, k := range []string{"GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_COMMON_DIR", "GIT_NAMESPACE",
		"GIT_CONFIG_PARAMETERS", "GIT_CONFIG_COUNT"} {
		os.Unsetenv(k)
	}
	for _, kv := range os.Environ() {
		if name, _, _ := strings.Cut(kv, "="); strings.HasPrefix(name, "TYTO_") && !strings.HasPrefix(name, "TYTO_TEST_") {
			os.Unsetenv(name)
		}
	}
	return run()
}

// OpenFiles are the process's descriptors, each with what it is open on; the test is skipped where they cannot be
// read. A test that checks it left no file open compares them as a set, not a count: a file an earlier test left to
// the collector may be closed at any moment.
func OpenFiles(t testing.TB) map[string]string {
	t.Helper()
	entries, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		t.Skip("no /proc/self/fd")
	}
	open := map[string]string{}
	for _, e := range entries {
		// The directory read is closed by now, and reads as nothing.
		if target, err := os.Readlink(filepath.Join("/proc/self/fd", e.Name())); err == nil {
			open[e.Name()] = target
		}
	}
	return open
}

// SocketDir is a directory short enough for a unix socket under it, whatever TMPDIR is: a socket path is limited to
// about a hundred bytes, so it is made under /tmp and not under TMPDIR.
func SocketDir(t testing.TB) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "t")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}
