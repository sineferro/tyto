// SPDX-License-Identifier: BSD-3-Clause

package roost_test

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sineferro/tyto/internal/yamlread"
	"github.com/sineferro/tyto/roost"
)

const (
	tlBad  = "is not a valid tool: "
	tlHead = "apiVersion: tyto/v1\nkind: Tool\n"
	tlBld  = "build:\n  steps:\n    - [go, build, -o, \"{install}/probe\", .]\n  exe: probe\n"
	tlRun  = "run:\n  argv: [\"{auth}\", --url, \"{url}\", \"{args}\"]\n  auth: {basic: [--login-file, \"{login-file}\"]}\n"
	tlOK   = tlHead + tlBld + tlRun + "output: json\n"

	tlSum = "3f2a3f2a3f2a3f2a3f2a3f2a3f2a3f2a3f2a3f2a3f2a3f2a3f2a3f2a3f2a3f2a"
	tlPre = tlHead + "prebuilt:\n  path: /opt/site/bin/sometool\n  sha256: " + tlSum + "\n" +
		"run:\n  argv: [--host, \"{addr}\", --insecure, \"{auth}\", \"{args}\"]\n" +
		"  auth: {basic: [--credentials, \"{login-file}\"]}\noutput: text\n"

	tlFull = tlHead + `build:
  src: probe
  steps:
    - [go, build, -trimpath, -o, "{install}/probe", .]
    - [cp, "{src}/extra", "{install}/extra"]
  exe: probe
  timeout: 5m
run:
  argv: ["{auth}", -k, --url, "{url}", "{data}", "{args}"]
  auth:
    basic: [--login-file, "{login-file}", --auth, basic]
    session: [--login-file, "{login-file}", --auth, session]
    token: [--token-file, "{token-file}"]
  env: {LC_ALL: C, HERE: "{install}", WHERE: "{addr}"}
  timeout: 1m
output: json
`

	oneWayBad  = tlBad + "both of build and prebuilt, or neither"
	wordBad    = tlBad + "a placeholder outside the set or outside its place, or a brace that is no placeholder"
	whereBad   = tlBad + "an args or auth placeholder missing, repeated or not a whole argument"
	dataBad    = tlBad + "a data placeholder repeated or not a whole argument"
	stepsBad   = tlBad + "a build step outside its limits"
	runBad     = tlBad + "run arguments outside their limits"
	timeoutBad = tlBad + "a timeout of no length, or over its bound"
	envBad     = tlBad + "an env of more than 32 entries, a name outside its form, or a value over 1 KiB"
	exeBad     = tlBad + "an exe that is not a clean relative path"
	srcBad     = tlBad + "a src that is not the name of a directory"
	tlPathBad  = tlBad + "a prebuilt path that is not absolute and clean"
	shaBad     = tlBad + "a sha256 that is not 64 lower-case hex digits"
	ctlBad     = tlBad + "a text holding a control byte"
)

// tlWith is body with the first old replaced by new; an old it lacks is a mistake in the row.
func tlWith(body, old, new string) string {
	if !strings.Contains(body, old) {
		panic("the row replaces " + old + ", which the tool lacks")
	}
	return strings.Replace(body, old, new, 1)
}

// tlRow is a tool and what reading it is refused with.
type tlRow struct{ name, body, why string }

func tlArgv(args string) string { return tlWith(tlOK, `["{auth}", --url, "{url}", "{args}"]`, args) }

func tlBuildPart(p string) string { return tlWith(tlOK, tlBld, "build:\n"+p) }

func tlStep(step string) string {
	return tlBuildPart("  steps:\n    - " + step + "\n  exe: probe\n")
}

var tlRefusals = []tlRow{
	{"both build and prebuilt", tlWith(tlOK, tlBld, tlBld+"prebuilt:\n  path: /bin/x\n  sha256: "+tlSum+"\n"),
		oneWayBad},
	{"neither build nor prebuilt", tlWith(tlOK, tlBld, ""), oneWayBad},
	{"an output of neither word", tlWith(tlOK, "output: json", "output: HUNTER2"),
		tlBad + "an output that is neither json nor text"},
	{"an output in capitals", tlWith(tlOK, "output: json", "output: JSON"), tlBad + "an output that is neither json nor text"},
	{"no output", tlWith(tlOK, "output: json\n", ""), tlBad + "an output that is neither json nor text"},
	{"a key tyto does not know", tlOK + "HUNTER2: x\n", "has an unknown field"},
	{"the key that once made a tool tyto itself", tlWith(tlOK, tlBld, "self: true\n"), "has an unknown field"},
	{"the run key that once kept a directory", tlWith(tlOK, "output:", "  dir: scenario\noutput:"), "has an unknown field"},
	{"a key of the build that tyto does not know", tlWith(tlOK, "  exe: probe", "  exe: probe\n  HUNTER2: x"),
		"has an unknown field"},
	{"a machine's kind", tlWith(tlOK, "kind: Tool", "kind: Machine"), "is of another kind"},
	{"another version", tlWith(tlOK, "tyto/v1", "tyto/v2"), "has an unknown version"},
	{"a steps value of the wrong type", tlWith(tlOK, "    - [go, build, -o, \"{install}/probe\", .]\n", "    - HUNTER2\n"),
		"has a value of the wrong type"},
	{"an anchor", tlWith(tlOK, "output: json", "output: &a json"), "has an anchor"},
	{"a key twice", tlOK + "output: text\n", "has a key twice"},

	{"no build step", tlBuildPart("  steps: []\n  exe: probe\n"), stepsBad},
	{"17 build steps", tlBuildPart("  steps:\n" + strings.Repeat("    - [true]\n", 17) + "  exe: probe\n"), stepsBad},
	{"a build step of no arguments", tlStep("[]"), stepsBad},
	{"a build step of 65 arguments", tlStep("[" + strings.Join(each(65, "a"), ", ") + "]"), stepsBad},
	{"a build step argument of 1025 bytes", tlStep("[go, " + strings.Repeat("a", 1025) + "]"), stepsBad},
	{"a build step of an empty command", tlStep("[\"\", x]"), stepsBad},
	{"a build of no exe", tlBuildPart("  steps:\n    - [true]\n"), exeBad},
	{"an exe that is absolute", tlWith(tlOK, "exe: probe", "exe: /bin/probe"), exeBad},
	{"an exe that escapes", tlWith(tlOK, "exe: probe", "exe: ../probe"), exeBad},
	{"an exe that is unclean", tlWith(tlOK, "exe: probe", "exe: a/../probe"), exeBad},
	{"an exe of a dot segment", tlWith(tlOK, "exe: probe", "exe: ./probe"), exeBad},
	{"an exe of a double slash", tlWith(tlOK, "exe: probe", "exe: a//probe"), exeBad},
	{"an exe of a trailing slash", tlWith(tlOK, "exe: probe", "exe: probe/"), exeBad},
	{"an exe that is a dot", tlWith(tlOK, "exe: probe", "exe: ."), exeBad},
	{"an exe of a placeholder", tlWith(tlOK, "exe: probe", "exe: \"{install}/probe\""), exeBad},
	{"an exe that is two dots", tlWith(tlOK, "exe: probe", "exe: .."), exeBad},
	{"an exe over 1 KiB", tlWith(tlOK, "exe: probe", "exe: "+strings.Repeat("a", 1025)), exeBad},
	{"a src of a path", tlWith(tlOK, "build:\n", "build:\n  src: a/b\n"), srcBad},
	{"a src that escapes", tlWith(tlOK, "build:\n", "build:\n  src: ..\n"), srcBad},
	{"a src that is a dot", tlWith(tlOK, "build:\n", "build:\n  src: .\n"), srcBad},
	{"a src that is absolute", tlWith(tlOK, "build:\n", "build:\n  src: /tmp\n"), srcBad},
	{"a src with a space", tlWith(tlOK, "build:\n", "build:\n  src: \"a b\"\n"), srcBad},
	{"a build timeout of nothing", tlWith(tlOK, "  exe: probe\n", "  exe: probe\n  timeout: 0s\n"), timeoutBad},
	{"a build timeout below nothing", tlWith(tlOK, "  exe: probe\n", "  exe: probe\n  timeout: -1s\n"), timeoutBad},
	{"a build timeout past an hour", tlWith(tlOK, "  exe: probe\n", "  exe: probe\n  timeout: 1h0m0.000000001s\n"), timeoutBad},
	{"a build timeout that is no duration", tlWith(tlOK, "  exe: probe\n", "  exe: probe\n  timeout: HUNTER2\n"),
		"has a value of the wrong type"},

	{"a prebuilt path that is relative", tlWith(tlPre, "/opt/site/bin/sometool", "bin/sometool"), tlPathBad},
	{"a prebuilt path that is unclean", tlWith(tlPre, "/opt/site/bin/sometool", "/opt/../bin/sometool"), tlPathBad},
	{"a prebuilt path of a trailing slash", tlWith(tlPre, "/opt/site/bin/sometool", "/opt/sometool/"), tlPathBad},
	{"a prebuilt path of the root", tlWith(tlPre, "/opt/site/bin/sometool", "/"), tlPathBad},
	{"a prebuilt path of nothing", tlWith(tlPre, "path: /opt/site/bin/sometool", "path: \"\""), tlPathBad},
	{"a prebuilt path with a brace", tlWith(tlPre, "/opt/site/bin/sometool", "/opt/{install}/x"), tlPathBad},
	{"a prebuilt path over 1 KiB", tlWith(tlPre, "/opt/site/bin/sometool", "/"+strings.Repeat("a", 1024)), tlPathBad},
	{"a sha256 in capitals", tlWith(tlPre, "3f2a3f2a", "3F2A3F2A"), shaBad},
	{"a sha256 of 63 digits", tlWith(tlPre, "3f2a3f2a3f2a3f2a3f2a3f2a3f2a3f2a3f2a3f2a3f2a3f2a3f2a3f2a3f2a3f2a\n",
		"3f2a3f2a3f2a3f2a3f2a3f2a3f2a3f2a3f2a3f2a3f2a3f2a3f2a3f2a3f2a3f2\n"), shaBad},
	{"a sha256 of 65 digits", tlWith(tlPre, "3f2a\n", "3f2a0\n"), shaBad},
	{"a sha256 that is not hex", tlWith(tlPre, "3f2a3f2a", "3f2a3f2g"), shaBad},
	{"no sha256", tlWith(tlPre, "  sha256: 3f2a3f2a3f2a3f2a3f2a3f2a3f2a3f2a3f2a3f2a3f2a3f2a3f2a3f2a3f2a3f2a\n", ""), shaBad},

	{"no run arguments", tlWith(tlOK, `  argv: ["{auth}", --url, "{url}", "{args}"]`, "  argv: []"), runBad},
	{"65 run arguments", tlArgv("[\"{auth}\", \"{args}\", " + strings.Join(each(63, "a"), ", ") + "]"), runBad},
	{"a run argument of 1025 bytes", tlArgv("[\"{auth}\", \"{args}\", " + strings.Repeat("a", 1025) + "]"), runBad},
	{"an auth fragment of 17 arguments", tlWith(tlOK, "[--login-file, \"{login-file}\"]",
		"["+strings.Join(each(17, "a"), ", ")+"]"), runBad},
	{"an auth fragment argument of 1025 bytes", tlWith(tlOK, "[--login-file, \"{login-file}\"]",
		"["+strings.Repeat("a", 1025)+"]"), runBad},
	{"an auth map of no entry", tlWith(tlOK, "  auth: {basic: [--login-file, \"{login-file}\"]}\n", "  auth: {}\n"),
		tlBad + "an authentication that is none of basic, session and token, or none at all"},
	{"no auth map", tlWith(tlOK, "  auth: {basic: [--login-file, \"{login-file}\"]}\n", ""),
		tlBad + "an authentication that is none of basic, session and token, or none at all"},
	{"an authentication of another word", tlWith(tlOK, "{basic: [", "{digest: ["),
		tlBad + "an authentication that is none of basic, session and token, or none at all"},
	{"an authentication in capitals", tlWith(tlOK, "{basic: [", "{Basic: ["),
		tlBad + "an authentication that is none of basic, session and token, or none at all"},
	{"33 env entries", tlWith(tlOK, "  auth:", "  env: {"+strings.Join(each(33, "A%d: x"), ", ")+"}\n  auth:"), envBad},
	{"an env name in lower case", tlWith(tlOK, "  auth:", "  env: {lc_all: C}\n  auth:"), envBad},
	{"an env name that starts with a digit", tlWith(tlOK, "  auth:", "  env: {1A: C}\n  auth:"), envBad},
	{"an env name with a dash", tlWith(tlOK, "  auth:", "  env: {A-B: C}\n  auth:"), envBad},
	{"an env name of 65 bytes", tlWith(tlOK, "  auth:", "  env: {"+strings.Repeat("A", 65)+": C}\n  auth:"), envBad},
	{"an env value of 1025 bytes", tlWith(tlOK, "  auth:", "  env: {A: "+strings.Repeat("x", 1025)+"}\n  auth:"), envBad},
	{"a run timeout of nothing", tlWith(tlOK, "output:", "  timeout: 0s\noutput:"), timeoutBad},
	{"a run timeout below nothing", tlWith(tlOK, "output:", "  timeout: -1m\noutput:"), timeoutBad},
	{"a run timeout past 15 minutes", tlWith(tlOK, "output:", "  timeout: 15m0.000000001s\noutput:"), timeoutBad},

	{"a placeholder outside the set", tlArgv("[\"{auth}\", \"{args}\", \"{HUNTER2}\"]"), wordBad},
	{"the fingerprint placeholder that once was", tlArgv("[\"{auth}\", \"{args}\", \"{fingerprint}\"]"), wordBad},
	{"the key file placeholder that once was", tlArgv("[\"{auth}\", \"{args}\", \"{key-file}\"]"), wordBad},
	{"a user placeholder", tlArgv("[\"{auth}\", \"{args}\", \"{user}\"]"), wordBad},
	{"a password placeholder", tlArgv("[\"{auth}\", \"{args}\", \"{password}\"]"), wordBad},
	{"a token placeholder", tlArgv("[\"{auth}\", \"{args}\", \"{token}\"]"), wordBad},
	{"a placeholder with a space", tlArgv("[\"{auth}\", \"{args}\", \"{ addr}\"]"), wordBad},
	{"a placeholder in capitals", tlArgv("[\"{auth}\", \"{args}\", \"{ADDR}\"]"), wordBad},
	{"an opening brace alone", tlArgv("[\"{auth}\", \"{args}\", \"a{b\"]"), wordBad},
	{"a closing brace alone", tlArgv("[\"{auth}\", \"{args}\", \"a}b\"]"), wordBad},
	{"a doubled brace", tlArgv("[\"{auth}\", \"{args}\", \"{{addr}}\"]"), wordBad},
	{"a login file in the argv", tlArgv("[\"{auth}\", \"{args}\", \"{login-file}\"]"), wordBad},
	{"a token file in the argv", tlArgv("[\"{auth}\", \"{args}\", \"{token-file}\"]"), wordBad},
	{"a src in the argv", tlArgv("[\"{auth}\", \"{args}\", \"{src}\"]"), wordBad},
	{"an install in the argv of a prebuilt tool", tlWith(tlPre, "--insecure", "\"{install}\""), wordBad},
	{"an install in the env of a prebuilt tool", tlWith(tlPre, "  auth:", "  env: {A: \"{install}\"}\n  auth:"), wordBad},
	{"an args in a build step", tlStep("[go, \"{args}\"]"), wordBad},
	{"an addr in a build step", tlStep("[go, \"{addr}\"]"), wordBad},
	{"a url in a build step", tlStep("[go, \"{url}\"]"), wordBad},
	{"a login file in a build step", tlStep("[go, \"{login-file}\"]"), wordBad},
	{"a data placeholder in the env", tlWith(tlOK, "  auth:", "  env: {A: \"{data}\"}\n  auth:"), wordBad},
	{"an args placeholder in the env", tlWith(tlOK, "  auth:", "  env: {A: \"{args}\"}\n  auth:"), wordBad},
	{"a login file in the env", tlWith(tlOK, "  auth:", "  env: {A: \"{login-file}\"}\n  auth:"), wordBad},
	{"an addr in an auth fragment", tlWith(tlOK, "\"{login-file}\"]", "\"{login-file}\", \"{addr}\"]"), wordBad},
	{"an install in an auth fragment", tlWith(tlOK, "\"{login-file}\"]", "\"{login-file}\", \"{install}\"]"), wordBad},
	{"an args in an auth fragment", tlWith(tlOK, "\"{login-file}\"]", "\"{login-file}\", \"{args}\"]"), wordBad},
	{"a token file in a basic fragment", tlWith(tlOK, "\"{login-file}\"]", "\"{token-file}\"]"), wordBad},
	{"a token file in a session fragment", tlWith(tlOK, "{basic: [--login-file, \"{login-file}\"]}",
		"{session: [\"{token-file}\"]}"), wordBad},
	{"a login file in a token fragment", tlWith(tlOK, "{basic: [--login-file, \"{login-file}\"]}",
		"{token: [\"{login-file}\"]}"), wordBad},
	{"a data placeholder in an auth fragment", tlWith(tlOK, "\"{login-file}\"]", "\"{data}\"]"), wordBad},

	{"no args placeholder", tlArgv("[\"{auth}\", --url, \"{url}\"]"), whereBad},
	{"two args placeholders", tlArgv("[\"{auth}\", \"{args}\", \"{args}\"]"), whereBad},
	{"an args placeholder in the middle of an argument", tlArgv("[\"{auth}\", \"{args}\", \"x{args}\"]"), whereBad},
	{"no auth placeholder", tlArgv("[\"{args}\"]"), whereBad},
	{"two auth placeholders", tlArgv("[\"{auth}\", \"{auth}\", \"{args}\"]"), whereBad},
	{"an auth placeholder in the middle of an argument", tlArgv("[\"--x={auth}\", \"{args}\"]"), whereBad},
	{"two data placeholders", tlArgv("[\"{auth}\", \"{args}\", \"{data}\", \"{data}\"]"), dataBad},
	{"a data placeholder in the middle of an argument", tlArgv("[\"{auth}\", \"{args}\", \"-d={data}\"]"), dataBad},

	{"a control byte in an argument", tlArgv("[\"{auth}\", \"{args}\", \"a\\x01b\"]"), ctlBad},
	{"a control byte in an exe", tlWith(tlOK, "exe: probe", "exe: \"a\\x01\""), ctlBad},
	{"a control byte in a prebuilt path", tlWith(tlPre, "/opt/site/bin/sometool", "\"/opt/a\\x01b\""), ctlBad},
	{"a NUL byte in a build step", tlStep("[go, \"a\\0b\"]"), ctlBad},
	{"a newline in an env value", tlWith(tlOK, "  auth:", "  env: {A: \"a\\nb\"}\n  auth:"), ctlBad},
	{"a delete byte in an auth fragment", tlWith(tlOK, "--login-file,", "\"a\\x7fb\","), ctlBad},
}

var tlAccepted = []tlRow{
	{"a build tool", tlOK, ""},
	{"a tool of a source directory, a data placeholder, three authentications and an env", tlFull, ""},
	{"a prebuilt tool", tlPre, ""},
	{"a text tool", tlWith(tlOK, "output: json", "output: text"), ""},
	{"16 build steps", tlBuildPart("  steps:\n" + strings.Repeat("    - [true]\n", 16) + "  exe: probe\n"), ""},
	{"a build step of 64 arguments of 1024 bytes",
		tlStep("[go, " + strings.Join(each(63, strings.Repeat("a", 1024)), ", ") + "]"), ""},
	{"a build timeout of an hour", tlWith(tlOK, "  exe: probe\n", "  exe: probe\n  timeout: 1h\n"), ""},
	{"a run timeout of 15 minutes", tlWith(tlOK, "output:", "  timeout: 15m\noutput:"), ""},
	{"a timeout of a nanosecond", tlWith(tlOK, "output:", "  timeout: 1ns\noutput:"), ""},
	{"a build timeout left empty in a flow mapping, which is none",
		tlHead + "build: {steps: [[true]], exe: probe, timeout: }\n" + tlRun + "output: json\n", ""},
	{"64 run arguments", tlArgv("[\"{auth}\", \"{args}\", " + strings.Join(each(62, "a"), ", ") + "]"), ""},
	{"a run argument of 1024 bytes", tlArgv("[\"{auth}\", \"{args}\", " + strings.Repeat("a", 1024) + "]"), ""},
	{"an auth fragment of 16 arguments",
		tlWith(tlOK, "[--login-file, \"{login-file}\"]", "["+strings.Join(each(16, "a"), ", ")+"]"), ""},
	{"an auth fragment of no argument", tlWith(tlOK, "[--login-file, \"{login-file}\"]", "[]"), ""},
	{"32 env entries", tlWith(tlOK, "  auth:", "  env: {"+strings.Join(each(32, "A%d: x"), ", ")+"}\n  auth:"), ""},
	{"an env name of 64 bytes", tlWith(tlOK, "  auth:", "  env: {_"+strings.Repeat("A", 63)+": C}\n  auth:"), ""},
	{"an env value of 1024 bytes", tlWith(tlOK, "  auth:", "  env: {A: "+strings.Repeat("x", 1024)+"}\n  auth:"), ""},
	{"an env value of nothing", tlWith(tlOK, "  auth:", "  env: {A: \"\"}\n  auth:"), ""},
	{"an install in the argv of a build tool", tlArgv("[\"{auth}\", \"{install}/data\", \"{args}\"]"), ""},
	{"an addr and a url inside an argument", tlArgv("[\"{auth}\", \"--host={addr}\", \"--url={url}/x\", \"{args}\"]"), ""},
	{"a login file inside an argument", tlWith(tlOK, "[--login-file, \"{login-file}\"]", "[\"--login-file={login-file}\"]"), ""},
	{"an exe in a directory", tlWith(tlOK, "exe: probe", "exe: bin/probe"), ""},
	{"an exe of 1024 bytes", tlWith(tlOK, "exe: probe", "exe: "+strings.Repeat("a", 1024)), ""},
	{"a prebuilt path of 1024 bytes", tlWith(tlPre, "/opt/site/bin/sometool", "/"+strings.Repeat("a", 1023)), ""},
	{"a src of an id", tlWith(tlOK, "build:\n", "build:\n  src: other-1.x\n"), ""},
	{"a build step of a path first", tlStep("[./configure, --prefix, \"{install}\"]"), ""},
	{"an empty argument", tlArgv("[\"{auth}\", \"\", \"{args}\"]"), ""},
	{"a text with a non-ASCII byte", tlArgv("[\"{auth}\", \"\u00e9\", \"{args}\"]"), ""},
}

func TestToolRefusals(t *testing.T) {
	hit := map[string]bool{}
	for _, c := range tlRefusals {
		t.Run(c.name, func(t *testing.T) {
			tool, err := roost.ReadTool([]byte(c.body))
			if err == nil || err.Error() != c.why {
				t.Errorf("ReadTool = %v, %v; want %q", tool != nil, err, c.why)
			}
			if err != nil && strings.Contains(err.Error(), "HUNTER2") {
				t.Errorf("the error quotes what it read: %v", err)
			}
			hit[c.why] = true
		})
	}
	// Every refusal the checks have is one a row above makes.
	src, err := os.ReadFile("tool_valid.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range regexp.MustCompile(`invalidTool\("([^"]+)"\)`).FindAllStringSubmatch(string(src), -1) {
		if !hit[tlBad+m[1]] {
			t.Errorf("no row refuses a tool with %q", m[1])
		}
	}
}

func TestToolAccepts(t *testing.T) {
	for _, c := range tlAccepted {
		t.Run(c.name, func(t *testing.T) {
			if _, err := roost.ReadTool([]byte(c.body)); err != nil {
				t.Errorf("ReadTool = %v", err)
			}
		})
	}
}

func TestToolReads(t *testing.T) {
	tool, err := roost.ReadTool([]byte(tlFull))
	if err != nil {
		t.Fatal(err)
	}
	b := tool.Build
	if tool.Prebuilt != nil || b == nil || b.Src != "probe" || b.Exe != "probe" || len(b.Steps) != 2 ||
		!slices.Equal(b.Steps[0], []string{"go", "build", "-trimpath", "-o", "{install}/probe", "."}) ||
		b.Limit() != 5*time.Minute {
		t.Errorf("the build read as %+v", b)
	}
	r := tool.Run
	if !slices.Equal(r.Argv, []string{"{auth}", "-k", "--url", "{url}", "{data}", "{args}"}) || tool.Output != "json" ||
		!slices.Equal(r.Auth["token"], []string{"--token-file", "{token-file}"}) || len(r.Auth) != 3 ||
		r.Env["LC_ALL"] != "C" || r.Limit() != time.Minute {
		t.Errorf("the run read as %+v", r)
	}
	p, err := roost.ReadTool([]byte(tlPre))
	if err != nil {
		t.Fatal(err)
	}
	if p.Build != nil || p.Prebuilt == nil || p.Prebuilt.Path != "/opt/site/bin/sometool" || p.Output != "text" ||
		!strings.HasPrefix(p.Prebuilt.SHA256, "3f2a") {
		t.Errorf("a prebuilt tool read as %+v %+v", p.Prebuilt, p.Output)
	}
	if got := p.Run.Limit(); got != 2*time.Minute {
		t.Errorf("a run with no timeout is bound to %v, want 2m", got)
	}
	d, err := roost.ReadTool([]byte(tlOK))
	if err != nil {
		t.Fatal(err)
	}
	if got := d.Build.Limit(); got != 15*time.Minute {
		t.Errorf("a build with no timeout is bound to %v, want 15m", got)
	}
}

func TestToolBounds(t *testing.T) {
	at := func(t *testing.T, at, past, said string) {
		t.Helper()
		if _, err := roost.ReadTool([]byte(at)); err != nil {
			t.Errorf("at the bound: %v", err)
		}
		if _, err := roost.ReadTool([]byte(past)); fmt.Sprint(err) != said {
			t.Errorf("one past: %v, want %q", err, said)
		}
	}
	t.Run("a file of 64 KiB reads; one a byte longer is refused", func(t *testing.T) {
		at(t, scPad(tlOK, 64<<10), scPad(tlOK, 64<<10+1), "is over the byte limit")
	})
	t.Run("a build timeout of an hour reads, a nanosecond more is refused", func(t *testing.T) {
		in := func(d string) string { return tlWith(tlOK, "  exe: probe\n", "  exe: probe\n  timeout: "+d+"\n") }
		at(t, in("1h"), in("1h0m0.000000001s"), timeoutBad)
	})
	t.Run("a run timeout of 15 minutes reads, a nanosecond more is refused", func(t *testing.T) {
		in := func(d string) string { return tlWith(tlOK, "output:", "  timeout: "+d+"\noutput:") }
		at(t, in("15m"), in("15m0.000000001s"), timeoutBad)
	})
	t.Run("a file of many nodes is refused, not read", func(t *testing.T) {
		wide := tlWith(tlOK, "output:", "  env: {"+strings.Join(each(5000, "A%d: x"), ", ")+"}\noutput:")
		if _, err := roost.ReadTool([]byte(wide)); err == nil {
			t.Error("a mapping of 5000 entries read")
		}
	})
}

func TestToolOfAnotherKind(t *testing.T) {
	t.Run("a tool is no machine and no scenario", func(t *testing.T) {
		if _, err := roost.ReadMachine([]byte(tlOK)); !errors.Is(err, yamlread.ErrKind) {
			t.Errorf("ReadMachine = %v, want %v", err, yamlread.ErrKind)
		}
		if _, err := roost.ReadScenario([]byte(tlOK)); !errors.Is(err, yamlread.ErrKind) {
			t.Errorf("ReadScenario = %v, want %v", err, yamlread.ErrKind)
		}
	})
	t.Run("a machine is no tool", func(t *testing.T) {
		if _, err := roost.ReadTool([]byte(root)); !errors.Is(err, yamlread.ErrKind) {
			t.Errorf("ReadTool = %v, want %v", err, yamlread.ErrKind)
		}
	})
	t.Run("a tool where a machine belongs is refused by the check", func(t *testing.T) {
		err := checks(made(t, map[string]string{"machines/m.yaml": tlOK}))
		if !errors.Is(err, yamlread.ErrKind) || !strings.Contains(err.Error(), "machines/m.yaml") {
			t.Errorf("Check = %v", err)
		}
	})
	t.Run("a machine where a tool belongs is refused by the check", func(t *testing.T) {
		err := checks(made(t, map[string]string{"tools/t.yaml": root}))
		if !errors.Is(err, yamlread.ErrKind) || !strings.Contains(err.Error(), "tools/t.yaml") {
			t.Errorf("Check = %v", err)
		}
	})
}

// tlRoost is a roost holding the tools given by file name, and the files given by path.
func tlRoost(t *testing.T, tools map[string]string, files map[string]string) string {
	t.Helper()
	all := map[string]string{}
	for n, b := range tools {
		all["tools/"+n] = b
	}
	for n, b := range files {
		all[n] = b
	}
	return made(t, all)
}

func TestToolLayout(t *testing.T) {
	t.Run("a roost of tools, one with a source directory, checks", func(t *testing.T) {
		dir := tlRoost(t, map[string]string{"probe.yaml": tlFull, "text.yaml": tlPre},
			map[string]string{"tools/probe/go.mod": "module x\n", "tools/probe/sub/main.go": "package main\n"})
		if err := checks(dir); err != nil {
			t.Errorf("Check = %v", err)
		}
	})
	t.Run("a roost with no tools directory has none", func(t *testing.T) {
		r, err := roost.Open(made(t, nil))
		if err != nil {
			t.Fatal(err)
		}
		defer r.Close()
		n := 0
		if err := r.EachTool(func(string, *roost.Tool) error { n++; return nil }); err != nil || n != 0 {
			t.Errorf("EachTool = %v after %d tools", err, n)
		}
	})
	t.Run("each tool is given in name order, and by name", func(t *testing.T) {
		r, err := roost.Open(tlRoost(t, map[string]string{"b.yaml": tlPre, "a.yaml": tlOK, ".hidden": "x"}, nil))
		if err != nil {
			t.Fatal(err)
		}
		defer r.Close()
		var got []string
		if err := r.EachTool(func(name string, tool *roost.Tool) error {
			got = append(got, name+" "+tool.Output)
			return nil
		}); err != nil || !slices.Equal(got, []string{"a json", "b text"}) {
			t.Errorf("EachTool = %v after %v", err, got)
		}
		if tool, err := r.Tool("b"); err != nil || tool.Output != "text" {
			t.Errorf("Tool(b) = %+v, %v", tool, err)
		}
		for _, name := range []string{"gone", "../a", "", "a.yaml", "a/b"} {
			if tool, err := r.Tool(name); err == nil {
				t.Errorf("Tool(%q) = %+v", name, tool)
			}
		}
	})
	t.Run("EachTool stops at the first error f returns", func(t *testing.T) {
		r, err := roost.Open(tlRoost(t, map[string]string{"a.yaml": tlOK, "b.yaml": tlPre}, nil))
		if err != nil {
			t.Fatal(err)
		}
		defer r.Close()
		stop, n := errors.New("stop"), 0
		if err := r.EachTool(func(string, *roost.Tool) error { n++; return stop }); err != stop || n != 1 {
			t.Errorf("EachTool = %v after %d tools", err, n)
		}
	})
	t.Run("a tool refused is named by its file, quoting nothing", func(t *testing.T) {
		err := checks(tlRoost(t, map[string]string{"t.yaml": tlWith(tlOK, "output: json", "output: HUNTER2")}, nil))
		const want = "roost: tools/t.yaml is not a valid tool: an output that is neither json nor text"
		if !errors.Is(err, roost.ErrTool) || err.Error() != want {
			t.Errorf("Check = %v, want %q", err, want)
		}
	})
	t.Run("65 source directories are refused as too many, not as orphans", func(t *testing.T) {
		files := map[string]string{}
		for i := range 65 {
			files[fmt.Sprintf("tools/d%d/x", i)] = "x"
		}
		if err := checks(tlRoost(t, nil, files)); !errors.Is(err, roost.ErrTooMany) {
			t.Errorf("Check = %v, want %v", err, roost.ErrTooMany)
		}
	})
	t.Run("a file of a source directory is no tool", func(t *testing.T) {
		r, err := roost.Open(tlRoost(t, map[string]string{"a.yaml": tlOK}, map[string]string{"tools/a/inner.yaml": tlPre}))
		if err != nil {
			t.Fatal(err)
		}
		defer r.Close()
		if tool, err := r.Tool("a/inner"); err == nil {
			t.Errorf("Tool(a/inner) = %+v", tool)
		}
	})
	for _, c := range []struct {
		name  string
		tools map[string]string
		files map[string]string
		want  error
		in    string
	}{
		{"a source directory no tool names", map[string]string{"a.yaml": tlOK}, map[string]string{"tools/b/x": "x"},
			roost.ErrToolOrphan, "tools/b"},
		{"an empty source directory no tool names", map[string]string{"a.yaml": tlOK}, map[string]string{"tools/b/.keep": ""},
			roost.ErrToolOrphan, "tools/b"},
		{"a file that is no tool file", map[string]string{"a.yaml": tlOK}, map[string]string{"tools/notes.txt": "x"},
			roost.ErrLayout, "tools"},
		{"a tool file of a name that is no tool's", map[string]string{"a b.yaml": tlOK}, nil, roost.ErrLayout, "tools"},
		{"a tool file of a name over 64 bytes", map[string]string{strings.Repeat("a", 65) + ".yaml": tlOK}, nil,
			roost.ErrLayout, "tools"},
		{"a source directory of a name that is no id", map[string]string{"a.yaml": tlOK}, map[string]string{"tools/a b/x": "x"},
			roost.ErrLayout, "tools"},
		{"a source directory of a prebuilt tool's name", map[string]string{"p.yaml": tlPre}, map[string]string{"tools/p/x": "x"},
			roost.ErrToolOrphan, "tools/p"},
		{"a source directory that names a source no tool file has", map[string]string{"a.yaml": tlWith(tlOK, "build:\n",
			"build:\n  src: gone\n")}, nil, roost.ErrNoSource, "tools/a.yaml"},
		{"a tool of a source directory of another tool's name, that is no directory", map[string]string{
			"a.yaml": tlWith(tlOK, "build:\n", "build:\n  src: b\n"), "b.yaml": tlPre}, nil, roost.ErrNoSource, "tools/a.yaml"},
	} {
		t.Run(c.name+" is refused", func(t *testing.T) {
			err := checks(tlRoost(t, c.tools, c.files))
			if !errors.Is(err, c.want) || !strings.Contains(fmt.Sprint(err), c.in) {
				t.Errorf("Check = %v, want %v in %q", err, c.want, c.in)
			}
		})
	}
	t.Run("a tool names the source directory of another", func(t *testing.T) {
		dir := tlRoost(t, map[string]string{"a.yaml": tlOK, "b.yaml": tlWith(tlOK, "build:\n", "build:\n  src: a\n")},
			map[string]string{"tools/a/x": "x"})
		if err := checks(dir); err != nil {
			t.Errorf("Check = %v", err)
		}
	})
	t.Run("a build names the source directory of a prebuilt tool's name", func(t *testing.T) {
		dir := tlRoost(t, map[string]string{"p.yaml": tlPre, "b.yaml": tlWith(tlOK, "build:\n", "build:\n  src: p\n")},
			map[string]string{"tools/p/x": "x"})
		if err := checks(dir); err != nil {
			t.Errorf("Check = %v", err)
		}
	})
	t.Run("a tool whose source directory is its name's, or another's, or none", func(t *testing.T) {
		dir := tlRoost(t, map[string]string{"a.yaml": tlOK, "b.yaml": tlWith(tlOK, "build:\n", "build:\n  src: a\n"),
			"c.yaml": tlOK, "p.yaml": tlPre}, map[string]string{"tools/a/x": "x"})
		r, err := roost.Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Close()
		got := map[string]string{}
		if err := r.EachTool(func(name string, tool *roost.Tool) error {
			src, err := r.ToolSource(name, tool)
			got[name] = src
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if want := map[string]string{"a": "a", "b": "a", "c": "", "p": ""}; !maps.Equal(got, want) {
			t.Errorf("ToolSource gave %v, want %v", got, want)
		}
	})
	t.Run("a link where the tools directory belongs is refused, not followed", func(t *testing.T) {
		dir := made(t, nil)
		out := t.TempDir()
		if err := os.Symlink(out, filepath.Join(dir, "tools")); err != nil {
			t.Fatal(err)
		}
		if err := checks(dir); !errors.Is(err, roost.ErrLayout) {
			t.Errorf("Check = %v, want %v", err, roost.ErrLayout)
		}
	})
	t.Run("a link where a tool file belongs is refused, not followed", func(t *testing.T) {
		dir := tlRoost(t, map[string]string{"b.yaml": tlOK}, nil)
		out := filepath.Join(t.TempDir(), "out.yaml")
		write(t, out, tlOK)
		if err := os.Symlink(out, filepath.Join(dir, "tools", "a.yaml")); err != nil {
			t.Fatal(err)
		}
		if err := checks(dir); !errors.Is(err, roost.ErrLayout) {
			t.Errorf("Check = %v, want %v", err, roost.ErrLayout)
		}
	})
	t.Run("a link where a source directory belongs is refused, not followed", func(t *testing.T) {
		dir := tlRoost(t, map[string]string{"a.yaml": tlOK}, nil)
		if err := os.Symlink(t.TempDir(), filepath.Join(dir, "tools", "a")); err != nil {
			t.Fatal(err)
		}
		if err := checks(dir); !errors.Is(err, roost.ErrLayout) {
			t.Errorf("Check = %v, want %v", err, roost.ErrLayout)
		}
	})
	t.Run("a FIFO where a tool file belongs is refused, not waited on", func(t *testing.T) {
		dir := tlRoost(t, map[string]string{"b.yaml": tlOK}, nil)
		if err := syscall.Mkfifo(filepath.Join(dir, "tools", "a.yaml"), 0o600); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() { done <- checks(dir) }()
		select {
		case err := <-done:
			if !errors.Is(err, roost.ErrLayout) {
				t.Errorf("Check = %v, want %v", err, roost.ErrLayout)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("Check waited on the FIFO")
		}
	})
	t.Run("a dotfile of the tools directory is skipped, and not counted", func(t *testing.T) {
		files := map[string]string{"tools/.git": "x", "tools/.DS_Store": "x"}
		if err := checks(tlRoost(t, map[string]string{"a.yaml": tlOK}, files)); err != nil {
			t.Errorf("Check = %v", err)
		}
	})
	t.Run("a check runs no build", func(t *testing.T) {
		t.Setenv("PATH", "")
		body := tlWith(tlOK, "- [go, build, -o, \"{install}/probe\", .]", "- [no-such-command-here, \"{install}/ran\"]")
		dir := tlRoost(t, map[string]string{"a.yaml": body}, map[string]string{"tools/a/main.go": "package main\n"})
		before := listing(t, dir)
		if err := checks(dir); err != nil {
			t.Errorf("Check = %v", err)
		}
		if after := listing(t, dir); !slices.Equal(before, after) {
			t.Errorf("the check changed the roost: %v then %v", before, after)
		}
	})
}

func TestToolDirectoryLimits(t *testing.T) {
	names := func(n int) map[string]string {
		out := map[string]string{}
		for i := range n {
			out[fmt.Sprintf("t%d.yaml", i)] = tlOK
		}
		return out
	}
	t.Run("64 tool files check; 65 are refused", func(t *testing.T) {
		if err := checks(tlRoost(t, names(64), nil)); err != nil {
			t.Errorf("at the bound: %v", err)
		}
		if err := checks(tlRoost(t, names(65), nil)); !errors.Is(err, roost.ErrTooMany) {
			t.Errorf("one past: %v, want %v", err, roost.ErrTooMany)
		}
	})
	t.Run("tool files of 1 MiB in all check; a byte more is refused", func(t *testing.T) {
		files := func() map[string]string {
			out := map[string]string{}
			for i := range 16 {
				out[fmt.Sprintf("t%02d.yaml", i)] = scPad(tlOK, 64<<10)
			}
			return out
		}
		if err := checks(tlRoost(t, files(), nil)); err != nil {
			t.Errorf("at the bound: %v", err)
		}
		past := files()
		past["z.yaml"] = "x"
		if err := checks(tlRoost(t, past, nil)); !errors.Is(err, yamlread.ErrTotal) {
			t.Errorf("one past: %v, want %v", err, yamlread.ErrTotal)
		}
	})
	t.Run("a tool file of 64 KiB checks; a byte more is refused", func(t *testing.T) {
		if err := checks(tlRoost(t, map[string]string{"a.yaml": scPad(tlOK, 64<<10)}, nil)); err != nil {
			t.Errorf("at the bound: %v", err)
		}
		err := checks(tlRoost(t, map[string]string{"a.yaml": scPad(tlOK, 64<<10+1)}, nil))
		if !errors.Is(err, yamlread.ErrBytes) {
			t.Errorf("one past: %v, want %v", err, yamlread.ErrBytes)
		}
	})
}

// tlSource is a roost of the tool a whose source directory is filled by fill, which is given the directory.
func tlSource(t *testing.T, fill func(dir string)) error {
	t.Helper()
	dir := tlRoost(t, map[string]string{"a.yaml": tlOK}, nil)
	src := filepath.Join(dir, "tools", "a")
	if err := os.MkdirAll(src, 0o755); err != nil {
		t.Fatal(err)
	}
	fill(src)
	return checks(dir)
}

func TestToolSourceLimits(t *testing.T) {
	files := func(n int) func(string) {
		return func(dir string) {
			for i := range n {
				if err := os.WriteFile(filepath.Join(dir, fmt.Sprint(i)), nil, 0o644); err != nil {
					panic(err)
				}
			}
		}
	}
	t.Run("8192 entries check; 8193 are refused", func(t *testing.T) {
		if err := tlSource(t, files(8192)); err != nil {
			t.Errorf("at the bound: %v", err)
		}
		if err := tlSource(t, files(8193)); !errors.Is(err, roost.ErrToolSource) {
			t.Errorf("one past: %v, want %v", err, roost.ErrToolSource)
		}
	})
	t.Run("entries of directories count as files do", func(t *testing.T) {
		dirs := func(n int) func(string) {
			return func(dir string) {
				for i := range n {
					if err := os.Mkdir(filepath.Join(dir, fmt.Sprint(i)), 0o755); err != nil {
						panic(err)
					}
				}
			}
		}
		if err := tlSource(t, dirs(8192)); err != nil {
			t.Errorf("at the bound: %v", err)
		}
		if err := tlSource(t, dirs(8193)); !errors.Is(err, roost.ErrToolSource) {
			t.Errorf("one past: %v, want %v", err, roost.ErrToolSource)
		}
	})
	t.Run("entries in subdirectories count with the rest", func(t *testing.T) {
		split := func(n int) func(string) {
			return func(dir string) {
				for i := range 4 {
					sub := filepath.Join(dir, fmt.Sprint("d", i))
					if err := os.Mkdir(sub, 0o755); err != nil {
						panic(err)
					}
					files(n / 4)(sub)
				}
			}
		}
		if err := tlSource(t, split(8188)); err != nil {
			t.Errorf("at the bound: %v", err)
		}
		if err := tlSource(t, split(8192)); !errors.Is(err, roost.ErrToolSource) {
			t.Errorf("one past: %v, want %v", err, roost.ErrToolSource)
		}
	})
	t.Run("64 MiB of files check; a byte more is refused", func(t *testing.T) {
		sized := func(second int64) func(string) {
			return func(dir string) {
				for i, n := range []int64{32 << 20, second} {
					if err := os.Truncate(tlTouch(dir, fmt.Sprint(i)), n); err != nil {
						panic(err)
					}
				}
			}
		}
		if err := tlSource(t, sized(32<<20)); err != nil {
			t.Errorf("at the bound: %v", err)
		}
		if err := tlSource(t, sized(32<<20+1)); !errors.Is(err, roost.ErrToolSource) {
			t.Errorf("one past: %v, want %v", err, roost.ErrToolSource)
		}
	})
	t.Run("a depth of 32 directories checks; 33 are refused", func(t *testing.T) {
		deep := func(n int) func(string) {
			return func(dir string) {
				p := dir
				for range n {
					p = filepath.Join(p, "d")
				}
				if err := os.MkdirAll(p, 0o755); err != nil {
					panic(err)
				}
				tlTouch(p, "f")
			}
		}
		if err := tlSource(t, deep(32)); err != nil {
			t.Errorf("at the bound: %v", err)
		}
		if err := tlSource(t, deep(33)); !errors.Is(err, roost.ErrToolSource) {
			t.Errorf("one past: %v, want %v", err, roost.ErrToolSource)
		}
	})
	t.Run("a link in a source directory is refused, not followed", func(t *testing.T) {
		err := tlSource(t, func(dir string) {
			if err := os.Symlink(t.TempDir(), filepath.Join(dir, "l")); err != nil {
				panic(err)
			}
		})
		if !errors.Is(err, roost.ErrToolSource) {
			t.Errorf("Check = %v, want %v", err, roost.ErrToolSource)
		}
	})
	t.Run("a link to a file in a subdirectory of a source directory is refused", func(t *testing.T) {
		err := tlSource(t, func(dir string) {
			if err := os.Mkdir(filepath.Join(dir, "sub"), 0o755); err != nil {
				panic(err)
			}
			if err := os.Symlink("../x", filepath.Join(dir, "sub", "l")); err != nil {
				panic(err)
			}
		})
		if !errors.Is(err, roost.ErrToolSource) {
			t.Errorf("Check = %v, want %v", err, roost.ErrToolSource)
		}
	})
	t.Run("a FIFO in a source directory is refused, not waited on", func(t *testing.T) {
		err := tlSource(t, func(dir string) {
			if err := syscall.Mkfifo(filepath.Join(dir, "p"), 0o600); err != nil {
				panic(err)
			}
		})
		if !errors.Is(err, roost.ErrToolSource) {
			t.Errorf("Check = %v, want %v", err, roost.ErrToolSource)
		}
	})
	t.Run("dotfiles and executables in a source directory are files like the rest", func(t *testing.T) {
		err := tlSource(t, func(dir string) {
			if err := os.WriteFile(filepath.Join(dir, ".hidden"), []byte("x"), 0o755); err != nil {
				panic(err)
			}
		})
		if err != nil {
			t.Errorf("Check = %v", err)
		}
	})
	t.Run("the error names the directory and quotes nothing", func(t *testing.T) {
		err := tlSource(t, func(dir string) {
			if err := syscall.Mkfifo(filepath.Join(dir, "HUNTER2"), 0o600); err != nil {
				panic(err)
			}
		})
		if err == nil || strings.Contains(err.Error(), "HUNTER2") || !strings.Contains(err.Error(), "tools/a ") {
			t.Errorf("Check = %v", err)
		}
	})
}

// tlTouch makes an empty file name in dir and says where.
func tlTouch(dir, name string) string {
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, nil, 0o644); err != nil {
		panic(err)
	}
	return p
}
