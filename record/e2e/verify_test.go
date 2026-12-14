// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sineferro/tyto/internal/cli"
	"github.com/sineferro/tyto/internal/exit"
	"github.com/sineferro/tyto/internal/format/trace"
	"github.com/sineferro/tyto/internal/marker"
	"github.com/sineferro/tyto/record"
	"github.com/sineferro/tyto/sanitize"
	"github.com/sineferro/tyto/testing/stubbmc"
	"github.com/sineferro/tyto/testing/testkit"
)

const (
	plantedMAC = "02:00:00:A1:B2:C3"
	deniedUser = "planted-operator"
)

// quiet holds a hand trace of a root read, a PATCH and a system read whose bodies hold nothing a scan finds;
// mac puts the planted MAC in the system's answer and word puts note in a header of the first request.
func quiet(t *testing.T, intent string, mac bool, note string) string {
	t.Helper()
	sys := `{"Name":"System","AssetTag":"rack-a"}`
	if mac {
		sys = `{"Name":"System","AssetTag":"rack-a","Note":"MAC ` + plantedMAC + `"}`
	}
	root := row("GET", "/redfish/v1", 200, `{"Name":"Root"}`)
	if note != "" {
		root.line.ReqHeaderList = []trace.Field{{Name: "X-Note", Value: trace.Text("for " + note)}}
	}
	patch := row("PATCH", "/redfish/v1/Systems/1", 204, "")
	patch.req = []byte(`{"AssetTag":"rack-a"}`)
	return penned(t, intent, root, patch, row("GET", "/redfish/v1/Systems/1", 200, sys))
}

// asSanitized makes a hand trace look like the sanitizer's output: its marker the sanitizer's, its header stamped
// with the hash of the directory as it stands.
func asSanitized(t *testing.T, dir string) string {
	t.Helper()
	asSanitizedMarker(t, dir)
	reheaded(t, dir, stampOf("tyto sanitize test", "default", treeSum(t, dir)))
	return dir
}

// unquoted checks a run's stderr quotes none of what the trace holds that a finding is about.
func unquoted(t *testing.T, stderr string) {
	t.Helper()
	for _, v := range []string{plantedMAC, deniedUser} {
		if strings.Contains(stderr, v) {
			t.Errorf("stderr quotes %q: %q", v, stderr)
		}
	}
}

// scrubbed runs tyto record sanitize on the trace at in, alone, with the denylist if one is named, and returns its output and
// exit code.
func scrubbed(t *testing.T, in string, denylist ...string) (string, int) {
	t.Helper()
	parent := t.TempDir()
	key := filepath.Join(t.TempDir(), "sanitize.key")
	testkit.Must(t, os.WriteFile(key, []byte("tyto-record-test-sanitize-key-32"), 0o600))
	out := filepath.Join(parent, "trace")
	var stdout, stderr bytes.Buffer
	set, _, err := cli.Parse(sanitize.PairedFlags, []string{"--trace", in, "--trace-out", out, "--key", key,
		"--report", filepath.Join(parent, "report.json")})
	testkit.Must(t, err)
	for _, deny := range denylist {
		file := filepath.Join(t.TempDir(), "sanitize.yaml")
		testkit.Must(t, os.WriteFile(file, []byte("denylist: "+strconv.Quote(deny)+"\n"), 0o600))
		set["config"] = file
	}
	code := exit.Code(sanitize.Paired(sanitize.Env{Stdout: &stdout, Stderr: &stderr}, set))
	if code != 0 && code != 1 {
		t.Fatalf("tyto record sanitize exited %d: %q", code, stderr.String())
	}
	return out, code
}

func TestVerify(t *testing.T) {
	t.Run("T-REC-050", func(t *testing.T) {
		deny := wordsFile(t, deniedUser)
		t.Run("a clean trace exits 0 listing nothing, its marker kept", func(t *testing.T) {
			dir := quiet(t, "write", false, "")
			code, stderr := vetted(t, "--denylist", deny, dir)
			if code != 0 || len(findings(stderr)) != 0 {
				t.Errorf("exit %d, findings %v; want 0 and none (stderr %q)", code, findings(stderr), stderr)
			}
			if !marked(t, dir) {
				t.Error("verify removed the marker of a trace the sanitizer never wrote")
			}
		})
		t.Run("a planted MAC in a sidecar and a denied word in a header exit 1, both listed by place, the marker kept",
			func(t *testing.T) {
				dir := quiet(t, "write", true, deniedUser)
				code, stderr := vetted(t, "--denylist", deny, dir)
				got := findings(stderr)
				if code != 1 || len(got) != 2 || !holds(got, "mac", "bodies/3.resp") || !holds(got, "denylist", trace.File) {
					t.Errorf("exit %d, findings %v; want 1, the MAC in bodies/3.resp and the word in %s", code, got, trace.File)
				}
				unquoted(t, stderr)
				if !marked(t, dir) {
					t.Error("the marker went")
				}
			})
		t.Run("without the denylist the word is no finding", func(t *testing.T) {
			code, stderr := vetted(t, quiet(t, "write", false, deniedUser))
			if code != 0 || len(findings(stderr)) != 0 {
				t.Errorf("exit %d, findings %v; want 0 and none", code, findings(stderr))
			}
		})
	})

	t.Run("T-REC-056", func(t *testing.T) {
		echo := `{"error":{"code":"Base.1.0.GeneralError","message":"MAC ` + plantedMAC + ` refused for ` + deniedUser + `"}}`
		r := newRig(t, script(answer("POST", "/redfish/v1/Systems/1/Actions/Echo", 400, echo, jsonType)), nil)
		got := okExchange(t, r, request("POST", "/redfish/v1/Systems/1/Actions/Echo", r.run.Addr(), `{"A":"b"}`,
			"Content-Type: application/json"))
		if statusOf(t, got) != 400 {
			t.Fatalf("the echo: %q", firstLine(string(got)))
		}
		r.finish()
		code, stderr := vetted(t, "--denylist", wordsFile(t, deniedUser), r.out)
		f := findings(stderr)
		if code != 1 || !holds(f, "mac", "bodies/1.resp") || !holds(f, "denylist", "bodies/1.resp") {
			t.Errorf("exit %d, findings %v; want 1, the MAC and the user in bodies/1.resp", code, f)
		}
		unquoted(t, stderr)
		if !marked(t, r.out) {
			t.Error("the marker went")
		}
	})

	t.Run("T-REC-206", func(t *testing.T) {
		const readOnly = "/redfish/v1/AccountService/Accounts/ro"
		members := []stubbmc.Rule{accounts(accountsPath+"/a", readOnly, accountsPath+"/c"),
			account(accountsPath+"/a", "operator", "Operator"), account(readOnly, acctUser, "ReadOnly"),
			account(accountsPath+"/c", "other", "Administrator")}
		// session runs a client that reads, logs in, PATCHes the system answered status and logs out, under intent.
		session := func(t *testing.T, intent record.Intent, status int) (*rig, *trace.Trace) {
			t.Helper()
			root := answer("GET", "/redfish/v1/", 200, `{"Name":"Root"}`, jsonType)
			root.NoAuth = true
			r := newRig(t, authScript(append(slices.Clone(members), root, answer("PATCH", system, status, `{}`, jsonType))...),
				func(p *record.Proxy) { p.Intent = intent })
			okExchange(t, r, get("/redfish/v1/", r.run.Addr()))
			code, token := login(t, r, acctUser, acctPassword)
			if code != 201 {
				t.Fatalf("the create: %d", code)
			}
			r.bmc.roleDone(t)
			answered(t, r, request("PATCH", system, r.run.Addr(), `{"AssetTag":"x"}`, "Content-Type: application/json",
				"X-Auth-Token: "+token), status)
			answered(t, r, request("DELETE", sessionsPath+"/1", r.run.Addr(), "", "X-Auth-Token: "+token), 204)
			return r, r.finish()
		}
		t.Run("no intent exits 2 with nothing written or sent", func(t *testing.T) {
			b, out := serveStub(t, script(), newDriven()), outPath(t)
			refusedRun(t, b, out, "--upstream", "https://"+b.Addr(), "--label", label, "--out", out, "--insecure-upstream",
				"--listen", testkit.Loopback())
		})
		t.Run("read-only: the intent in the header, the role its own record, the read the proxy's and stopped at the "+
			"match; verify lists the PATCH answered 200 and exits 1", func(t *testing.T) {
			r, tr := session(t, record.IntentReadOnly, 200)
			if tr.Header.Intent != string(record.IntentReadOnly) || tr.Role != "ReadOnly" {
				t.Errorf("intent %q role %q, want read-only and ReadOnly", tr.Header.Intent, tr.Role)
			}
			wantReads(t, r.bmc.Log(), accountsPath+"/a", readOnly)
			if n := len(proxyLines(tr)); n != 3 {
				t.Errorf("%d lines of the proxy's, want 3", n)
			}
			code, stderr := vetted(t, r.out)
			f := findings(stderr)
			if code != 1 || len(f) != 1 || !slices.Equal(writesAt(f), []int{seqOf(t, tr, "PATCH", system)}) {
				t.Errorf("exit %d, findings %v; want 1 and the PATCH's write alone", code, f)
			}
		})
		t.Run("read-only with the PATCH refused 403: nothing listed, exit 0", func(t *testing.T) {
			r, _ := session(t, record.IntentReadOnly, 403)
			if code, stderr := vetted(t, r.out); code != 0 || len(findings(stderr)) != 0 {
				t.Errorf("exit %d, findings %v; want 0 and none", code, findings(stderr))
			}
		})
		t.Run("write with the PATCH answered 200: no write listed", func(t *testing.T) {
			r, tr := session(t, record.IntentWrite, 200)
			if tr.Header.Intent != string(record.IntentWrite) {
				t.Errorf("intent %q", tr.Header.Intent)
			}
			if code, stderr := vetted(t, r.out); code != 0 || len(findings(stderr)) != 0 {
				t.Errorf("exit %d, findings %v; want 0 and none", code, findings(stderr))
			}
		})
	})

	t.Run("T-REC-234", func(t *testing.T) {
		plain := func(t *testing.T, body string) *rig {
			t.Helper()
			r := newRig(t, script(answer("GET", "/redfish/v1/Plain", 200, body, jsonType)), nil)
			okExchange(t, r, get("/redfish/v1/Plain", r.run.Addr()))
			r.finish()
			return r
		}
		t.Run("a raw trace with a finding exits 1, its marker kept", func(t *testing.T) {
			r := plain(t, `{"Name":"plain","Note":"MAC `+plantedMAC+`"}`)
			code, stderr := vetted(t, r.out)
			if code != 1 || !holds(findings(stderr), "mac", "bodies/1.resp") || !marked(t, r.out) {
				t.Errorf("exit %d, findings %v, marked %v; want 1, the MAC, and the marker", code, findings(stderr),
					marked(t, r.out))
			}
		})
		t.Run("a raw trace with none exits 0, its marker kept: the sanitizer did not write it", func(t *testing.T) {
			r := plain(t, `{"Name":"plain"}`)
			if code, stderr := vetted(t, r.out); code != 0 || !marked(t, r.out) {
				t.Errorf("exit %d (%q), marked %v; want 0 and the marker", code, stderr, marked(t, r.out))
			}
		})
		t.Run("the sanitizer's output keeps the marker through sanitize; verify exiting 0 removes it", func(t *testing.T) {
			r := plain(t, `{"Name":"plain"}`)
			out, code := scrubbed(t, r.out)
			if code != 0 || !marked(t, out) {
				t.Fatalf("sanitize exited %d, marked %v; want 0 and the marker", code, marked(t, out))
			}
			if code, stderr := vetted(t, out); code != 0 || marked(t, out) {
				t.Errorf("verify exited %d (%q), marked %v; want 0 and the marker gone", code, stderr, marked(t, out))
			}
			if !marked(t, r.out) {
				t.Error("the raw input lost its marker")
			}
		})
	})
}

// rewrite replaces the file name under dir with data.
func rewrite(t *testing.T, dir, name, data string) {
	t.Helper()
	testkit.Must(t, os.WriteFile(filepath.Join(dir, name), []byte(data), 0o600))
}

// waiverFile writes a waiver file of lines and returns its path.
func waiverFile(t *testing.T, lines ...string) string {
	t.Helper()
	return wordsFile(t, append([]string{`{"waivers": 2}`}, lines...)...)
}

// The marker goes only from a trace the sanitizer wrote and stamped, when the scan of the whole directory, which
// must be what the stamp hashed and nothing more, exits 0.
func TestVerifyMarker(t *testing.T) {
	deny := wordsFile(t, deniedUser)
	stamped := func(t *testing.T) string { return asSanitized(t, quiet(t, "write", false, "")) }
	for _, c := range []struct {
		name   string
		dir    func(t *testing.T) string
		code   int
		marked bool
	}{
		{"the sanitizer's stamped output, clean: exit 0, the marker gone", stamped, 0, false},
		{"the same with a MAC in one sidecar: exit 1, kept",
			func(t *testing.T) string { return asSanitized(t, quiet(t, "write", true, "")) }, 1, true},
		{"a MAC in a rule file's name: exit 1, kept", func(t *testing.T) string {
			dir := quiet(t, "write", false, "")
			reheaded(t, dir, stampOf("tyto sanitize test", "rules for "+plantedMAC, treeSum(t, dir)))
			return dir
		}, 1, true},
		{"a raw trace stamped by hand, its marker the proxy's: exit 0, kept", func(t *testing.T) string {
			dir := quiet(t, "write", false, "")
			reheaded(t, dir, stampOf("tyto sanitize test", "default", treeSum(t, dir)))
			return dir
		}, 0, true},
		{"the sanitizer's marker on a trace not stamped: exit 0, kept",
			func(t *testing.T) string { return asSanitizedMarker(t, quiet(t, "write", false, "")) }, 0, true},
		{"a stamped output whose marker is not JSON: exit 0, kept",
			func(t *testing.T) string { d := stamped(t); rewrite(t, d, marker.Name, "tyto sanitize\n"); return d }, 0, true},
		{"a stamped output whose stamp hashes other bytes: exit 2, kept", func(t *testing.T) string {
			dir := quiet(t, "write", false, "")
			reheaded(t, dir, stampOf("tyto sanitize test", "default", strings.Repeat("ab", 32)))
			return asSanitizedMarker(t, dir)
		}, 2, true},
		{"a stamped output with a body no line names: exit 2, kept",
			func(t *testing.T) string { d := stamped(t); rewrite(t, d, "bodies/9.resp", `{}`); return d }, 2, true},
		{"a stamped output with a debug log: exit 2, kept",
			func(t *testing.T) string { d := stamped(t); rewrite(t, d, "debug.jsonl", "{}\n"); return d }, 2, true},
		{"a raw read-only trace with a debug log still has its writes judged: exit 1, kept", func(t *testing.T) string {
			d := quiet(t, "read-only", false, "")
			rewrite(t, d, "debug.jsonl", "{}\n")
			return d
		}, 1, true},
		{"a stamped output whose last line is cut: exit 2, kept", func(t *testing.T) string {
			dir := stamped(t)
			p := filepath.Join(dir, trace.File)
			data, err := os.ReadFile(p)
			testkit.Must(t, err)
			testkit.Must(t, os.WriteFile(p, data[:len(data)-2], 0o600))
			return dir
		}, 2, true},
		{"a stamped output missing a sidecar its line names: exit 2, kept", func(t *testing.T) string {
			dir := stamped(t)
			testkit.Must(t, os.Remove(filepath.Join(dir, "bodies", "3.resp")))
			return dir
		}, 2, true},
		{"a stamped output whose sidecar is not the length its line says: exit 2, kept", func(t *testing.T) string {
			d := stamped(t)
			rewrite(t, d, "bodies/3.resp", `{"Name":"Swapped","Tag":"rack-b"}`)
			return d
		}, 2, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := c.dir(t)
			code, stderr := vetted(t, "--denylist", deny, dir)
			if code != c.code || marked(t, dir) != c.marked {
				t.Errorf("exit %d (%q), marked %v; want %d and %v", code, stderr, marked(t, dir), c.code, c.marked)
			}
			unquoted(t, stderr)
		})
	}
	t.Run("a stamped output whose marker cannot be read: exit 0, kept", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("root reads every file")
		}
		dir := stamped(t)
		testkit.Must(t, os.Chmod(filepath.Join(dir, marker.Name), 0))
		if code, stderr := vetted(t, dir); code != 0 || !marked(t, dir) {
			t.Errorf("exit %d (%q), marked %v; want 0 and the marker", code, stderr, marked(t, dir))
		}
	})
	t.Run("an output with no marker is scanned: exit 0 when clean, 1 with a finding, and no marker made", func(t *testing.T) {
		for _, c := range []struct {
			mac  bool
			code int
		}{{false, 0}, {true, 1}} {
			dir := quiet(t, "write", c.mac, "")
			testkit.Must(t, os.Remove(filepath.Join(dir, marker.Name)))
			if code, stderr := vetted(t, dir); code != c.code || marked(t, dir) {
				t.Errorf("MAC %v: exit %d (%q), marked %v; want %d and no marker", c.mac, code, stderr, marked(t, dir), c.code)
			}
		}
	})
	t.Run("a second verify of an output it unmarked exits 0", func(t *testing.T) {
		dir := stamped(t)
		for i := range 2 {
			if code, stderr := vetted(t, dir); code != 0 || marked(t, dir) {
				t.Errorf("run %d: exit %d (%q), marked %v; want 0 and no marker", i+1, code, stderr, marked(t, dir))
			}
		}
	})
	t.Run("a waiver of the one finding lets the marker go; one that does not match leaves exit 1", func(t *testing.T) {
		dir := asSanitized(t, quiet(t, "write", true, ""))
		_, stderr := vetted(t, dir)
		f := findings(stderr)
		if len(f) != 1 {
			t.Fatalf("findings %v, want the MAC alone", f)
		}
		waiver := func(pointer string) string {
			return waiverFile(t, `{"file":"bodies/3.resp","pointer":"`+pointer+`","offset":4,"matcher":"mac","reason":"test"}`)
		}
		miss := waiver(f[0].pointer + "/0")
		if code, _ := vetted(t, "--waivers", miss, dir); code != 1 || !marked(t, dir) {
			t.Errorf("a waiver elsewhere: exit %d, marked %v; want 1 and the marker", code, marked(t, dir))
		}
		hit := waiver(f[0].pointer)
		if code, stderr := vetted(t, "--waivers", hit, dir); code != 0 || marked(t, dir) {
			t.Errorf("the finding waived: exit %d (%q), marked %v; want 0 and the marker gone", code, stderr, marked(t, dir))
		}
	})
	t.Run("waivers taken from a sanitize report, which names files under trace/, waive as verify lists them",
		func(t *testing.T) {
			deny := wordsFile(t, deniedUser)
			out, code := scrubbed(t, quiet(t, "write", false, deniedUser), deny)
			if code != 1 {
				t.Fatalf("sanitize exited %d, want 1 for the denied word", code)
			}
			var rep struct {
				Findings []map[string]any `json:"findings"`
			}
			data, err := os.ReadFile(filepath.Join(filepath.Dir(out), "report.json"))
			if err != nil || json.Unmarshal(data, &rep) != nil || len(rep.Findings) == 0 {
				t.Fatalf("the report holds no findings (%v)", err)
			}
			var lines []string
			for _, f := range rep.Findings {
				if file, _ := f["file"].(string); !strings.HasPrefix(file, "trace/") {
					t.Errorf("the report names %q, not under trace/", file)
				}
				w, err := json.Marshal(map[string]any{"file": f["file"], "pointer": f["pointer"], "offset": f["offset"],
					"matcher": f["matcher"], "reason": "test"})
				if err != nil {
					t.Fatal(err)
				}
				lines = append(lines, string(w))
			}
			if c, stderr := vetted(t, "--denylist", deny, out); c != 1 {
				t.Fatalf("unwaived: exit %d (%q), want 1", c, stderr)
			}
			if c, stderr := vetted(t, "--denylist", deny, "--waivers", waiverFile(t, lines...), out); c != 0 || !marked(t, out) {
				t.Errorf("waived: exit %d (%q), marked %v; want 0 and the marker kept, the output unstamped", c, stderr,
					marked(t, out))
			}
		})
	t.Run("an unreadable denylist or waiver file, a missing directory or a wrong count of arguments exit 2, kept",
		func(t *testing.T) {
			dir := stamped(t)
			absent := filepath.Join(t.TempDir(), "absent")
			for _, args := range [][]string{{"--denylist", absent, dir}, {"--waivers", absent, dir},
				{"--waivers", wordsFile(t, "not a waiver file"), dir}, {absent}, {}, {dir, dir}} {
				if code, _ := vetted(t, args...); code != int(exit.Usage) || !marked(t, dir) {
					t.Errorf("%q: exit %d, marked %v; want 2 and the marker", args, code, marked(t, dir))
				}
			}
		})
}

// asSanitizedMarker gives dir the sanitizer's marker in place of the proxy's, leaving its header as it is.
func asSanitizedMarker(t *testing.T, dir string) string {
	t.Helper()
	testkit.Must(t, os.Remove(filepath.Join(dir, marker.Name)))
	testkit.Must(t, marker.CreateAt(filepath.Join(dir, marker.Name), marker.Sanitize, trace.Format, epoch))
	return dir
}

// Every place of a trace is scanned: request sidecars and the label among them.
func TestVerifyPlaces(t *testing.T) {
	t.Run("a MAC in a request sidecar is listed there", func(t *testing.T) {
		patch := row("PATCH", "/redfish/v1/Systems/1", 204, "")
		patch.req = []byte(`{"Note":"MAC ` + plantedMAC + `"}`)
		code, stderr := vetted(t, penned(t, "write", patch))
		if f := findings(stderr); code != 1 || len(f) != 1 || !holds(f, "mac", "bodies/1.req") {
			t.Errorf("exit %d, findings %v; want 1 and the MAC in bodies/1.req", code, f)
		}
	})
	t.Run("a denied word in the label is listed in the trace", func(t *testing.T) {
		code, stderr := vetted(t, "--denylist", wordsFile(t, deniedUser),
			pennedAs(t, "write", "run-of-"+deniedUser, row("GET", "/redfish/v1", 200, `{"Name":"Root"}`)))
		if f := findings(stderr); code != 1 || len(f) == 0 || !holds(f, "denylist", trace.File) {
			t.Errorf("exit %d, findings %v; want 1 and the word in %s", code, f, trace.File)
		}
	})
}

// A read-only trace is a finding when it holds a 2xx answer to a request other than a GET, a HEAD, a session's
// create or its logout: a DELETE of one segment of unreserved characters below the session collection.
func TestVerifyWrites(t *testing.T) {
	ok := func(method, rawPath string, status int) handRow { return row(method, rawPath, status, "") }
	own := "https://127.0.0.1:8443"
	cases := []struct {
		row   handRow
		write bool
	}{
		{ok("GET", "/redfish/v1/Systems", 200), false},
		{ok("HEAD", "/redfish/v1/Systems", 200), false},
		{ok("POST", sessionsPath, 201), false},
		{ok("POST", sessionsPath+"/?x=1", 201), false},
		{ok("POST", own+sessionsPath, 201), false},
		{ok("DELETE", sessionsPath+"/abc", 204), false},
		{ok("DELETE", sessionsPath+"/A-z_0.9~", 204), false},
		{ok("DELETE", own+sessionsPath+"/abc", 204), false},
		{ok("PATCH", "/redfish/v1/Systems/1", 200), true},
		{ok("PATCH", "/redfish/v1/Systems/1", 299), true},
		{ok("POST", "/redfish/v1/Systems/1/Actions/ComputerSystem.Reset", 204), true},
		{ok("POST", accountsPath, 201), true},
		{ok("PUT", "/redfish/v1/Systems/1/Bios/Settings", 200), true},
		{ok("OPTIONS", "/redfish/v1/Systems", 200), true},
		{ok("get", "/redfish/v1/Systems", 200), true},
		{ok("DELETE", accountsPath+"/3", 200), true},
		{ok("DELETE", sessionsPath, 204), true},
		{ok("DELETE", sessionsPath+"/", 204), true},
		{ok("DELETE", sessionsPath+"/a/b", 204), true},
		{ok("DELETE", sessionsPath+"/.", 204), true},
		{ok("DELETE", sessionsPath+"/..", 204), true},
		{ok("DELETE", sessionsPath+"/a%2fb", 204), true},
		{ok("DELETE", sessionsPath+"/abc/../../../Accounts/3", 204), true},
		{ok("DELETE", "https://bmc.other.example"+sessionsPath+"/abc", 204), true},
		{ok("DELETE", "https://localhost:8443"+sessionsPath+"/abc", 204), true},
		{ok("POST", "https://bmc.other.example"+sessionsPath, 201), true},
		{ok("POST", "/redfish/v1/SessionService/sessions", 201), true},
		{ok("PATCH", "/redfish/v1/Systems/1", 300), false},
		{ok("DELETE", accountsPath+"/3", 199), false},
	}
	var rows []handRow
	var want []int
	for i, c := range cases {
		rows = append(rows, c.row)
		if c.write {
			want = append(want, i+1)
		}
	}
	reset := ok("PATCH", "/redfish/v1/Systems/1", 0)
	reset.line.Status = trace.Status{Failure: trace.Reset}
	rows = append(rows, reset)
	t.Run("each 2xx write in a read-only trace is listed by seq, exit 1; reads, logins, logouts and other answers are not",
		func(t *testing.T) {
			code, stderr := vetted(t, penned(t, "read-only", rows...))
			if got := writesAt(findings(stderr)); code != 1 || !slices.Equal(got, want) {
				t.Errorf("exit %d, writes at %v; want 1 and %v", code, got, want)
			}
		})
	t.Run("a write trace's 2xx writes are no finding", func(t *testing.T) {
		if code, stderr := vetted(t, penned(t, "write", rows...)); code != 0 || len(findings(stderr)) != 0 {
			t.Errorf("exit %d, findings %v; want 0 and none", code, findings(stderr))
		}
	})
}
