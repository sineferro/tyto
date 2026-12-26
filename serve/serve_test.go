// SPDX-License-Identifier: BSD-3-Clause

package serve

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sineferro/roost/characterize/importer"
	"github.com/sineferro/roost/clock"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/roost/program/cli"
	"github.com/sineferro/roost/program/exit"
	"github.com/sineferro/roost/testing/fixtures"
	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/internal/qemu/qemutest"
	"github.com/sineferro/tyto/machine/software"
	"github.com/sineferro/tyto/node/nodetest"
)

func TestMain(m *testing.M) {
	qemutest.Main()
	software.Reaper()
	os.Exit(testkit.Isolated(m.Run))
}

// capturedAs is args with the family the capture a line serves records, as tyto's baseline, unless the line names one.
// A test names another through TYTO_TEST_FAMILY, or none by setting it empty.
func capturedAs(args []string) []string {
	fam, named := os.LookupEnv("TYTO_TEST_FAMILY")
	if !named {
		fam = profile.DMTF
	}
	if fam == "" || slices.Contains(args, "--family") {
		return args
	}
	return append(slices.Clone(args), "--family", fam)
}

// launched runs tyto serve with args, which serve one node, until the test ends, and returns the addresses it printed
// and what it had written on standard error by then.
func launched(t *testing.T, dir string, args ...string) (redfish, admin, warned string) {
	t.Helper()
	rf, ad, stderr := launchedNodes(t, dir, 1, args...)
	return rf[0], ad[0], stderr.String()
}

// launchedNodes runs tyto serve with args, which serve n nodes, until the test ends, and returns the addresses it
// printed, node by node, and what it writes on standard error.
func launchedNodes(t *testing.T, dir string, n int, args ...string) (redfish, admin []string, stderr *guardedBuffer) {
	t.Helper()
	return launchedEnding(t, 0, dir, n, args...)
}

// launchedEnding is launchedNodes of a serve that exits code once its context ends.
func launchedEnding(t *testing.T, code int, dir string, n int, args ...string) (redfish, admin []string,
	stderr *guardedBuffer) {
	t.Helper()
	t.Setenv("TYTO_ADMIN_TOKEN", adminSecret)
	args = capturedAs(replayed(args, dir))
	out, w := io.Pipe()
	stderr = &guardedBuffer{}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		err := invoked(ctx, Env{Stdout: w, Stderr: stderr, Clock: clock.NewDriven(epoch)}, args...)
		w.Close()
		done <- err
	}()
	t.Cleanup(func() {
		cancel()
		if err := <-done; exit.Code(err) != code {
			t.Errorf("serve ended with %v (stderr %q), want exit %d once its context ended", err, stderr.String(), code)
		}
	})
	sc := bufio.NewScanner(out)
	for len(redfish) < n || len(admin) < n {
		if !sc.Scan() {
			t.Fatalf("serve printed %d and %d addresses, want %d of each; stderr %q", len(redfish), len(admin), n,
				stderr.String())
		}
		name, addr, _ := strings.Cut(sc.Text(), " ")
		switch name {
		case "redfish":
			redfish = append(redfish, addr)
		case "admin":
			admin = append(admin, addr)
		}
	}
	go func() { _, _ = io.Copy(io.Discard, out) }()
	return redfish, admin, stderr
}

// ranServe runs tyto serve with args on load to its end, the failsafe stopping one that wrongly goes on to serve, and
// returns its exit code and what it wrote.
func ranServe(t *testing.T, dir string, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	args = capturedAs(replayed(args, dir))
	var out, errs bytes.Buffer
	ctx, cancel := context.WithTimeout(context.Background(), failsafe)
	defer cancel()
	err := invoked(ctx, Env{Stdout: &out, Stderr: &errs, Clock: clock.NewDriven(epoch)}, args...)
	return exit.Code(err), out.String(), errs.String()
}

// invoked runs tyto serve with the command line argv, parsed and reported as the binary parses and reports it.
func invoked(ctx context.Context, env Env, argv ...string) error {
	env.Getenv = os.LookupEnv
	set, args, err := cli.Parse(Flags, argv)
	if err != nil || len(args) > 0 {
		err = exit.Usagef("a flag or an argument is unknown or malformed: see tyto serve --help")
	} else {
		err = Main(ctx, env, set)
	}
	exit.Report(env.Stderr, "tyto serve", err)
	return err
}

// replayed is args with the capture directory dir for the placeholder --replay names, the line's own where dir is empty.
func replayed(args []string, dir string) []string {
	args = slices.Clone(args)
	if i := slices.Index(args, "--replay"); dir != "" && i >= 0 && i+1 < len(args) && args[i+1] == "x" {
		args[i+1] = dir
	}
	return args
}

func TestServeCommand(t *testing.T) {
	t.Run("T-REPLAY-060", func(t *testing.T) { machines.Each(t, nil, serveReplay) })
}

// serveReplay serves m's capture through --replay: over TLS only, with a self-signed certificate dated by the node
// clock, and the service root as its machine writes it.
func serveReplay(t *testing.T, m *machines.M) {
	dump := m.Capture(t, fixtures.CrawlDir, m.Tree(t))
	t.Setenv("TYTO_TEST_FAMILY", m.Machine.Family)
	addr, _, _ := launched(t, dump, "--replay", "x", "--roost", m.Roost, "--addr", testkit.Loopback(), "--admin-addr",
		testkit.Loopback())

	plain, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer plain.Close()
	if _, err := io.WriteString(plain, "GET /redfish/v1 HTTP/1.1\r\nHost: bmc\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	if b, _ := io.ReadAll(plain); bytes.Contains(b, []byte("HTTP/")) || bytes.Contains(b, []byte("RootService")) {
		t.Errorf("plain HTTP on the Redfish port was answered: %q", b)
	}

	client := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}}
	defer client.CloseIdleConnections()
	resp, err := client.Get("https://" + addr + "/redfish/v1")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	wantID := m.Declared(t, "/redfish/v1", "/Id")
	var root struct {
		ID json.RawMessage `json:"Id"`
	}
	if err := json.Unmarshal(body, &root); err != nil || string(root.ID) != wantID || wantID == "" {
		t.Errorf("HTTPS GET /redfish/v1 = %d %.200q, want 200 and the machine's Id %s", resp.StatusCode, body, wantID)
	}
	want := m.Header(m.Resource(t, "/redfish/v1").Style, "OData-Version")
	if resp.StatusCode != 200 || len(want) != 1 || resp.Header.Get("OData-Version") != want[0] {
		t.Errorf("HTTPS GET /redfish/v1 = %d with OData-Version %q, want 200 and the machine's %q", resp.StatusCode,
			resp.Header.Get("OData-Version"), want)
	}
	// Served as imported: the root's body is the capture's, as the node answers it, with no field gained or lost.
	imported, _, err := importer.Import(dump, importer.Options{Family: m.Machine.Family, Families: m.Families(t)})
	if err != nil {
		t.Fatal(err)
	}
	if res, ok := imported.Resource("/redfish/v1"); !ok || !bytes.Equal(body, res.Body) {
		t.Errorf("HTTPS GET /redfish/v1 body %.200q, want the imported root's %.200q", body, res.Body)
	}
	certs := resp.TLS.PeerCertificates
	if len(certs) != 1 {
		t.Fatalf("the server presented %d certificates, want one self-signed", len(certs))
	}
	leaf := certs[0]
	if err := leaf.CheckSignature(leaf.SignatureAlgorithm, leaf.RawTBSCertificate, leaf.Signature); err != nil ||
		!bytes.Equal(leaf.RawIssuer, leaf.RawSubject) {
		t.Errorf("the certificate is not self-signed: %v", err)
	}
	if !leaf.NotBefore.Equal(epoch) {
		t.Errorf("the certificate is valid from %v, want the node clock's %v", leaf.NotBefore, epoch)
	}
	if _, err := leaf.Verify(x509.VerifyOptions{CurrentTime: epoch}); err == nil {
		t.Errorf("the certificate verifies against the system roots; want one only an unverifying client accepts")
	}
}

func TestServeConfig(t *testing.T) {
	t.Run("a settings file supplies what no flag or variable sets, and a flag overrides it", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "serve.yaml")
		conf := "replay: " + rootDump(t) + "\naddr: " + testkit.Loopback() + "\nadmin-addr: \"unix:/nonexistent/dir/a.sock\"\n"
		if err := os.WriteFile(path, []byte(conf), 0o600); err != nil {
			t.Fatal(err)
		}
		flag := testkit.Loopback()
		_, admin, _ := launched(t, "", "--config", path, "--admin-addr", flag)
		if host, _, _ := net.SplitHostPort(flag); !strings.HasPrefix(admin, host+":") {
			t.Errorf("admin on %s; want the flag's admin address", admin)
		}
	})
}

// recordedAs is the capture of m that records family, as a capture directory records the family it was taken of.
func recordedAs(t *testing.T, m *machines.M, family string) string {
	t.Helper()
	return fixtures.SanitizedTree(t, fixtures.CaptureDir, m.Tree(t),
		fixtures.Tree{Seed: 7, Now: machines.Crawled, Family: family}).Dir
}

func TestServeFamily(t *testing.T) {
	m := machines.Named(t, "levels")
	serving := []string{"--replay", "x", "--roost", m.Roost, "--addr", testkit.Loopback(), "--admin-addr", testkit.Loopback()}
	t.Run("the family the capture records serves it when none is named, its profile selected by its image", func(t *testing.T) {
		t.Setenv("TYTO_TEST_FAMILY", "")
		_, admin, _ := launched(t, recordedAs(t, m, m.Machine.Family), serving...)
		if got := nodetest.StatusBlock(t, nodetest.TCPAdmin(admin))["unvalidated"]; string(got) != "[]" {
			t.Errorf("unvalidated %s, want none: the image's line is one the family lists", got)
		}
	})
	t.Run("a family the line names is the one the capture is imported as, over the one it records", func(t *testing.T) {
		t.Setenv("TYTO_TEST_FAMILY", "")
		_, admin, _ := launched(t, recordedAs(t, m, "nonesuch"), append(serving, "--family", m.Machine.Family)...)
		if got := nodetest.StatusBlock(t, nodetest.TCPAdmin(admin))["unvalidated"]; string(got) != "[]" {
			t.Errorf("unvalidated %s, want none: the line's family serves the capture", got)
		}
	})
	t.Run("a capture that records no family, or one the build has no profiles for, needs --family", func(t *testing.T) {
		t.Setenv("TYTO_TEST_FAMILY", "")
		for name, load := range map[string]string{"none": recordedAs(t, m, ""),
			"an unknown one": recordedAs(t, m, "nonesuch")} {
			t.Setenv("TYTO_ADMIN_TOKEN", adminSecret)
			code, _, stderr := ranServe(t, load, serving...)
			if want := "tyto serve: --family is needed: the capture records no family this build has profiles for\n"; code != 2 ||
				stderr != want {
				t.Errorf("%s: exit %d, stderr %q; want 2 and %q", name, code, stderr, want)
			}
		}
	})
	t.Run("--profile-map is no flag", func(t *testing.T) {
		t.Setenv("TYTO_ADMIN_TOKEN", adminSecret)
		code, _, stderr := ranServe(t, "", append(serving, "--profile-map", "x")...)
		if code != 2 || !strings.Contains(stderr, "unknown or malformed") {
			t.Errorf("exit %d, stderr %q; want 2 and the unknown flag refused", code, stderr)
		}
	})
}

func TestServeWarnings(t *testing.T) {
	accounts := accountsFile(t, replayAccount)
	t.Run("the importer's warnings are shown in its fixed words once the node is serving", func(t *testing.T) {
		_, _, warned := launched(t, "", "--replay", rootDump(t), "--addr", testkit.Loopback(), "--admin-addr", testkit.Loopback(),
			"--accounts", accounts)
		if warned != "tyto serve: importer: the bodies give no platform key\n" {
			t.Errorf("stderr %q, want the no-key warning alone", warned)
		}
	})
	t.Run("so is what the family's BMC does and the node does not", func(t *testing.T) {
		t.Setenv("TYTO_TEST_FAMILY", "")
		m := machines.CraftedNamed(t, "surface", machines.Replace("families/plain.yaml", "defaults:\n",
			"defaults:\n  ipmi: {cipherSuites: {value: [{id: 17}, {id: 4}], from: manual}}\n"))
		_, _, warned := launched(t, "", modelledFrom(t, m).alone("--accounts", accounts)...)
		if want := "tyto serve: families/plain.yaml states cipher suite 4 in its profile at /ipmi/cipherSuites/value/1/id, " +
			"which tyto does not serve, so the node does not offer it\n"; warned != want {
			t.Errorf("stderr %q, want %q", warned, want)
		}
	})
}

func TestServeRefusals(t *testing.T) {
	malformed := filepath.Join(t.TempDir(), "accounts")
	if err := os.WriteFile(malformed, []byte("operator-a:pw-a:Root\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	marked := t.TempDir()
	testkit.Must(t, os.CopyFS(marked, os.DirFS(rootDump(t))))
	testkit.Must(t, os.WriteFile(filepath.Join(marked, "UNSANITIZED"), []byte("x\n"), 0o600))
	for name, c := range map[string]struct {
		args  []string
		token bool
		dir   string
		code  int
		want  string
	}{
		"no --replay": {[]string{"--addr", testkit.Loopback()}, true, rootDump(t), 2, "--replay"},
		"a family with no profiles": {[]string{"--replay", "x", "--family", "nonesuch"}, true, rootDump(t), 2,
			"--family"},
		"an argument":     {[]string{"--replay", "x", "extra"}, true, rootDump(t), 2, "unknown or malformed"},
		"an unknown flag": {[]string{"--replay", "x", "--bogus"}, true, rootDump(t), 2, "unknown or malformed"},
		"no admin token":  {[]string{"--replay", "x"}, false, rootDump(t), 2, "TYTO_ADMIN_TOKEN"},
		"an address it cannot use": {[]string{"--replay", "x", "--addr", testkit.Loopback(), "--admin-addr", "unix:"}, true,
			rootDump(t), 2, "cannot listen"},
		"the importer refuses": {[]string{"--replay", "x", "--addr", testkit.Loopback(), "--admin-addr", testkit.Loopback()},
			true, marked, 4, "UNSANITIZED"},
		"a malformed accounts file": {[]string{"--replay", "x", "--accounts", malformed}, true, rootDump(t), 2,
			"--accounts"},
		"an accounts file it cannot read": {[]string{"--replay", "x", "--accounts", filepath.Join(t.TempDir(), "none")},
			true, rootDump(t), 2, "--accounts"},
	} {
		t.Run(name, func(t *testing.T) {
			if c.token {
				t.Setenv("TYTO_ADMIN_TOKEN", adminSecret)
			} else {
				t.Setenv("TYTO_ADMIN_TOKEN", "")
			}
			code, stdout, stderr := ranServe(t, c.dir, c.args...)
			if code != c.code || stdout != "" || !strings.Contains(stderr, "tyto serve: ") ||
				!strings.Contains(stderr, c.want) || strings.Contains(stderr, adminSecret) {
				t.Errorf("exit %d, stdout %q, stderr %q; want %d, nothing, and a message naming %q", code, stdout, stderr,
					c.code, c.want)
			}
		})
	}
	sources := map[string]func(t *testing.T, flag string) []string{
		"flag": func(_ *testing.T, flag string) []string { return []string{"--" + flag, ""} },
		"config": func(t *testing.T, flag string) []string {
			path := filepath.Join(t.TempDir(), "serve.yaml")
			if err := os.WriteFile(path, []byte(flag+": \"\"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			return []string{"--config", path}
		},
	}
	for _, c := range []struct{ flag, other, from string }{
		{"addr", "admin-addr", "flag"}, {"admin-addr", "addr", "config"},
	} {
		t.Run("an empty --"+c.flag+" from the "+c.from, func(t *testing.T) {
			t.Setenv("TYTO_ADMIN_TOKEN", adminSecret)
			code, stdout, stderr := ranServe(t, rootDump(t),
				append([]string{"--replay", "x", "--" + c.other, testkit.Loopback()}, sources[c.from](t, c.flag)...)...)
			const want = "tyto serve: --addr, --admin-addr and --ipmi-addr must each name an address\n"
			if code != 2 || stdout != "" || stderr != want {
				t.Errorf("exit %d, stdout %q, stderr %q; want 2 and %q", code, stdout, stderr, want)
			}
		})
	}
	t.Run("the shipped command refuses a path that names nothing as a usage error", func(t *testing.T) {
		t.Setenv("TYTO_ADMIN_TOKEN", adminSecret)
		absent := filepath.Join(t.TempDir(), "absent")
		code, _, stderr := ranServe(t, "", "--replay", absent, "--addr", testkit.Loopback(), "--admin-addr", testkit.Loopback())
		if want := "tyto serve: --replay names nothing readable\n"; code != 2 || stderr != want {
			t.Errorf("--replay absent: exit %d, stderr %q; want 2 and %q", code, stderr, want)
		}
	})
	t.Run("the shipped command refuses input it cannot import as refused input, in fixed words", func(t *testing.T) {
		t.Setenv("TYTO_ADMIN_TOKEN", adminSecret)
		dir := t.TempDir()
		junk := filepath.Join(dir, "junk-\x1b[31m")
		if err := os.Mkdir(junk, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(junk, "capture.json"), []byte("not a capture \x1b[31m\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		code, stdout, stderr := ranServe(t, "", "--replay", junk, "--addr", testkit.Loopback(), "--admin-addr",
			testkit.Loopback())
		const want = "tyto serve: the capture it names is missing or refused: importer: the input is not in its format: " +
			"a file is not one the format reads, at capture.json\n"
		if code != 4 || stdout != "" || stderr != want {
			t.Errorf("exit %d, stdout %q, stderr %q; want 4 and %q", code, stdout, stderr, want)
		}
	})
}

// readAs is the status a GET of a path the root dump does not hold gets with a's Basic credentials: 404 when they
// are an account's, the family's unauthorised form when not.
func readAs(t *testing.T, addr string, a controller.Account) int {
	t.Helper()
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}}
	defer client.CloseIdleConnections()
	req, err := http.NewRequest("GET", "https://"+addr+"/redfish/v1/Systems", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.SetBasicAuth(a.UserName, a.Password)
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	return resp.StatusCode
}

func TestServeAccounts(t *testing.T) {
	byFlag := controller.Account{UserName: "by-flag", Password: "flag-pw-1", RoleID: "Administrator"}
	byFile := controller.Account{UserName: "by-file", Password: "file-pw-3", RoleID: "ReadOnly"}
	factory := controller.Account{UserName: "ADMIN", Password: "ADMIN", RoleID: "Administrator"}
	start := func(t *testing.T, args ...string) (redfish, admin, warned string) {
		t.Helper()
		return launched(t, rootDump(t), append([]string{"--replay", "x", "--addr", testkit.Loopback(),
			"--admin-addr", testkit.Loopback()}, args...)...)
	}
	settingsFile := func(t *testing.T, accounts string) string {
		t.Helper()
		path := filepath.Join(t.TempDir(), "serve.yaml")
		if err := os.WriteFile(path, []byte("accounts: "+strconv.Quote(accounts)+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	flagFile, fileFile := accountsFile(t, byFlag), accountsFile(t, byFile)
	t.Run("the flag wins over the settings file", func(t *testing.T) {
		for _, c := range []struct {
			name string
			args []string
			in   controller.Account
		}{
			{"the flag alone", []string{"--accounts", flagFile}, byFlag},
			{"the settings file alone", []string{"--config", settingsFile(t, fileFile)}, byFile},
			{"both", []string{"--config", settingsFile(t, fileFile), "--accounts", flagFile}, byFlag},
		} {
			addr, _, warned := start(t, c.args...)
			for _, a := range []controller.Account{byFlag, byFile, factory} {
				want := 401
				if a == c.in {
					want = 404
				}
				if got := readAs(t, addr, a); got != want {
					t.Errorf("%s: %s reads %d, want %d", c.name, a.UserName, got, want)
				}
			}
			if strings.Contains(warned, "generated") || strings.Contains(warned, "readable") {
				t.Errorf("%s: stderr %q, want no word of a generated account or a readable file", c.name, warned)
			}
		}
	})
	refusedWith := func(t *testing.T, args ...string) (int, string) {
		t.Helper()
		t.Setenv("TYTO_ADMIN_TOKEN", adminSecret)
		started := nodeStarts(t)
		code, stdout, stderr := ranServe(t, rootDump(t), append([]string{"--replay", "x", "--addr",
			testkit.Loopback(), "--admin-addr", testkit.Loopback()}, args...)...)
		if stdout != "" || started != nil && started() != 0 {
			t.Errorf("a refused serve wrote %q or started a node, want nothing", stdout)
		}
		return code, stderr
	}
	t.Run("a refused accounts setting is a usage error that names its source, in fixed words", func(t *testing.T) {
		malformed := filepath.Join(t.TempDir(), "accounts")
		if err := os.WriteFile(malformed, []byte("operator-a:pw-a:Root\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		crlf := filepath.Join(t.TempDir(), "accounts")
		if err := os.WriteFile(crlf, []byte("operator-a:pw-a:ReadOnly\r\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		const empty = " is empty: name a file of one user:password:role per line\n"
		const rule = " names no file of one user:password:role per line, each role Administrator, Operator or ReadOnly\n"
		const crlfHint = " ends its lines in CR LF: write them with LF alone\n"
		const inFile = "accounts in the settings file"
		for name, c := range map[string]struct {
			args []string
			want string
		}{
			"empty, by the flag":              {[]string{"--accounts", ""}, "--accounts" + empty},
			"empty, by the settings file":     {[]string{"--config", settingsFile(t, "")}, inFile + empty},
			"malformed, by the flag":          {[]string{"--accounts", malformed}, "--accounts" + rule},
			"malformed, by the settings file": {[]string{"--config", settingsFile(t, malformed)}, inFile + rule},
			"CR LF, by the flag":              {[]string{"--accounts", crlf}, "--accounts" + crlfHint},
		} {
			if code, stderr := refusedWith(t, c.args...); code != 2 || stderr != "tyto serve: "+c.want {
				t.Errorf("%s: exit %d, stderr %q; want 2 and %q", name, code, stderr, "tyto serve: "+c.want)
			}
		}
	})
	t.Run("an accounts file that is open to others is refused", func(t *testing.T) {
		path := accountsFile(t, byFlag)
		testkit.Must(t, os.Chmod(path, 0o640))
		for from, args := range map[string][]string{"--accounts": {"--accounts", path},
			"accounts in the settings file": {"--config", settingsFile(t, path)}} {
			want := "tyto serve: " + from + " names " + path +
				", which is open to its group or others: chmod 600, or give --insecure-files\n"
			if code, stderr := refusedWith(t, args...); code != 2 || stderr != want {
				t.Errorf("exit %d, stderr %q; want 2 and %q", code, stderr, want)
			}
		}
		addr, _, _ := start(t, "--accounts", path, "--insecure-files")
		if got := readAs(t, addr, byFlag); got != 404 {
			t.Errorf("with --insecure-files its account reads %d, want 404", got)
		}
		const neither = "tyto serve: --insecure-files is true or false\n"
		if code, stderr := refusedWith(t, "--insecure-files=maybe"); code != 2 || stderr != neither {
			t.Errorf("exit %d, stderr %q; want 2 and %q", code, stderr, neither)
		}
	})
	t.Run("with none given, one Administrator is generated, its password in the inventory alone", func(t *testing.T) {
		inv := filepath.Join(t.TempDir(), "inventory.json")
		addr, admin, warned := start(t, "--inventory", inv)
		const told = "tyto serve: no accounts given: generated the Administrator "
		var line string
		for l := range strings.Lines(warned) {
			if strings.HasPrefix(l, told) {
				line = l
			}
		}
		var records []struct{ User, Password string }
		b, err := os.ReadFile(inv)
		if err != nil || json.Unmarshal(b, &records) != nil || len(records) != 1 {
			t.Fatalf("the inventory %q (%v), want one record", b, err)
		}
		user, password := records[0].User, records[0].Password
		if !strings.HasPrefix(line, told+user+";") || !strings.Contains(line, inv) || len(password) != 20 ||
			strings.Contains(warned, password) {
			t.Fatalf("stderr %q, want one line naming the generated account and the inventory, never its password", warned)
		}
		generated := controller.Account{UserName: user, Password: password}
		if got := readAs(t, addr, generated); got != 404 {
			t.Errorf("the generated account reads %d, want 404", got)
		}
		if got := readAs(t, addr, factory); got != 401 {
			t.Errorf("ADMIN/ADMIN reads %d, want 401: no fixed credentials ship", got)
		}
		at := nodetest.TCPAdmin(admin)
		status, log := adminRead(t, at, "/admin/v1/status"), adminRead(t, at, "/admin/v1/requests")
		if strings.Contains(status, password) || strings.Contains(log, password) {
			t.Error("the generated password is in status or the request log")
		}
		const row = `{"controller":"bmc","name":"accounts","value":"1 generated Administrator","from":"generated"}`
		if !strings.Contains(status, row) {
			t.Errorf("status %s, want the generated account listed", status)
		}
		_, _, again := start(t, "--inventory", inv)
		if b, _ := os.ReadFile(inv); strings.Contains(string(b), password) || strings.Contains(again, password) {
			t.Error("a second node generated the same password, or showed it")
		}
	})
	t.Run("with none given and no inventory, the generated password is shown nowhere", func(t *testing.T) {
		_, _, warned := start(t)
		const told = "tyto serve: no accounts given: generated the Administrator "
		if !strings.Contains(warned, told) || !strings.Contains(warned, "name --inventory") ||
			strings.Contains(warned, " with password ") {
			t.Errorf("stderr %q, want the generated account named without its password", warned)
		}
	})
	t.Run("a factory account works only when it is given", func(t *testing.T) {
		addr, _, _ := start(t, "--accounts", accountsFile(t, factory))
		if got := readAs(t, addr, factory); got != 404 {
			t.Errorf("a given ADMIN/ADMIN reads %d, want 404", got)
		}
	})
}

func TestServeReplayWrites(t *testing.T) {
	t.Run("--replay-writes takes refuse or pin, and nothing else", func(t *testing.T) {
		t.Setenv("TYTO_ADMIN_TOKEN", adminSecret)
		for _, v := range []string{"Pin", "allow"} {
			code, _, stderr := ranServe(t, rootDump(t), "--replay", "x", "--addr", testkit.Loopback(), "--admin-addr",
				testkit.Loopback(), "--replay-writes", v)
			if code != 2 || !strings.Contains(stderr, "--replay-writes") {
				t.Errorf("--replay-writes %q: exit %d, stderr %q; want 2 naming the flag", v, code, stderr)
			}
		}
		addr, _, _ := launched(t, rootDump(t), "--replay", "x", "--addr", testkit.Loopback(), "--admin-addr",
			testkit.Loopback(), "--replay-writes", "refuse")
		if addr == "" {
			t.Error("--replay-writes refuse did not serve")
		}
	})
}
