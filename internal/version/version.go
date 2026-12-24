// SPDX-License-Identifier: BSD-3-Clause

// Package version names the source a binary was built from.
package version

import "runtime/debug"

var stamped string

// Set makes stamp, unless it is empty, the version of this build. A program calls it once, before anything reads the
// version, with a variable of its own main package, which -ldflags -X sets from git at build time; see scripts/version.sh.
// The variable is not here because -X drops the name of one that is not there without a word, as this package's would
// be once a program of another module uses it.
func Set(stamp string) { stamped = stamp }

// String is the version of this build: its stamp, else what Go's build information gives.
func String() string {
	if stamped != "" {
		return hooked(stamped)
	}
	info, _ := debug.ReadBuildInfo()
	return hooked(fromBuild(info))
}

// fromBuild is the version info gives: the VCS revision cut to seven characters, -dirty when the tree
// was modified; else a module version, as go install of a tagged module records; else unknown.
func fromBuild(info *debug.BuildInfo) string {
	if info == nil {
		return "unknown"
	}
	var rev, modified string
	for _, s := range info.Settings {
		switch s.Key {
		case "vcs.revision":
			rev = s.Value
		case "vcs.modified":
			modified = s.Value
		}
	}
	if len(rev) >= 7 {
		if modified == "true" {
			return rev[:7] + "-dirty"
		}
		return rev[:7]
	}
	if v := info.Main.Version; v != "" && v != "(devel)" {
		return v
	}
	return "unknown"
}
