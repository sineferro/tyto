// SPDX-License-Identifier: BSD-3-Clause

package record

import (
	"errors"
	"fmt"
	"net"
	"slices"
	"strings"

	"github.com/sineferro/tyto/internal/config"
	"github.com/sineferro/tyto/internal/exit"
	"github.com/sineferro/tyto/internal/format/trace"
	"github.com/sineferro/tyto/internal/marker"
	"github.com/sineferro/tyto/sanitize"
)

// VerifyFlags are the record verify command's.
var VerifyFlags = []config.Flag{
	{Name: "denylist", Help: "a file of words that must not appear, one a line"},
	{Name: "waivers", Help: "a file of waived findings, each naming its file relative to the trace"},
}

// Verify is the record verify command, given the flags set, by name, and its one argument, the trace directory.
func Verify(env Env, set map[string]string, args []string) error {
	if len(args) != 1 {
		return exit.Usagef("verify takes one trace directory")
	}
	dir := args[0]
	deny, waive := set["denylist"], set["waivers"]
	ts, err := sanitize.ScanTrace(dir, deny, waive, isWrite)
	if err != nil {
		if e := (*exit.Error)(nil); errors.As(err, &e) {
			return err
		}
		return exit.Usagef("the trace cannot be read")
	}
	defer ts.Close()
	stamped := ts.Header.Sanitized != nil
	switch {
	case stamped && ts.Strays:
		return exit.Usagef("the stamped output holds an entry no line of its trace names")
	case stamped && ts.Header.Sanitized.Output != ts.Sum:
		return exit.Usagef("the output is not what its stamp hashed")
	}
	for _, f := range ts.Findings {
		fmt.Fprintf(env.Stderr, "%s record verify: %s finding in %q at %q\n", env.Program.Name, f.Matcher, f.File, f.Pointer)
	}
	var writes []int
	if ts.Header.Intent == string(IntentReadOnly) {
		writes = ts.Flagged
	}
	for _, seq := range writes {
		fmt.Fprintf(env.Stderr, "%s record verify: write finding at seq %d\n", env.Program.Name, seq)
	}
	if n := len(ts.Findings) + len(writes); n > 0 {
		word := "findings"
		if n == 1 {
			word = "finding"
		}
		return &exit.Error{Kind: exit.Findings, Err: fmt.Errorf("%d %s", n, word)}
	}
	// Only the sanitizer's own output loses its marker: its stamp, and a marker it wrote.
	if stamped && sanitizerMarked(ts) {
		return ts.Unmark()
	}
	return nil
}

// sanitizerMarked says whether the marker at the scanned directory's root is a file the sanitizer wrote.
func sanitizerMarked(ts *sanitize.TraceScan) bool {
	data, err := ts.Marker()
	return err == nil && marker.Sanitize.Made(data)
}

const sessionPath = "/redfish/v1/SessionService/Sessions"

// isWrite says whether a line's request is other than a GET, a HEAD, a session's create or its logout: a DELETE of
// one segment of unreserved characters, never . or .., below the session collection. An absolute-form target is
// judged by its path only when it names a loopback address, which the proxy's own listener alone may be.
func isWrite(l trace.Line) bool {
	if l.Status.Failure != "" || l.Status.Code < 200 || l.Status.Code > 299 {
		return false
	}
	path, ok := judgedPath(string(l.RawPath))
	switch string(l.Method) {
	case "GET", "HEAD":
		return false
	case "POST":
		return !ok || strings.TrimSuffix(path, "/") != sessionPath
	case "DELETE":
		m, under := strings.CutPrefix(path, sessionPath+"/")
		return !ok || !under || !plainSegment(m)
	}
	return true
}

// judgedPath is a target's path less its query, and whether it may name a session: false for an absolute form whose
// authority is not a loopback address.
func judgedPath(target string) (string, bool) {
	low := strings.ToLower(target)
	for _, scheme := range []string{"https://", "http://"} {
		if !strings.HasPrefix(low, scheme) {
			continue
		}
		auth, path := target[len(scheme):], "/"
		if i := strings.IndexByte(auth, '/'); i >= 0 {
			auth, path = auth[:i], auth[i:]
		}
		host, _, err := net.SplitHostPort(auth)
		if ip := net.ParseIP(host); err != nil || ip == nil || !ip.IsLoopback() {
			return "", false
		}
		target = path
		break
	}
	path, _, _ := strings.Cut(target, "?")
	return path, true
}

// plainSegment says whether s is one path segment of characters a URI never escapes, but not . or .. itself.
func plainSegment(s string) bool {
	return s != "" && s != "." && s != ".." && !slices.ContainsFunc([]byte(s), func(c byte) bool {
		return (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && (c < '0' || c > '9') && strings.IndexByte("-._~", c) < 0
	})
}
