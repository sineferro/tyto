// SPDX-License-Identifier: BSD-3-Clause

package serve

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/sineferro/roost/format/roostdir"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/roost/testing/admitted"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/node/nodetest"
	"github.com/sineferro/tyto/testing/local"
)

// roostOf is a new roost holding the families given, by file name.
func roostOf(t *testing.T, families map[string]string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "r")
	if err := roostdir.Init(dir); err != nil {
		t.Fatal(err)
	}
	for name, body := range families {
		if err := os.WriteFile(filepath.Join(dir, "families", name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// forbidding is a family whose bad credentials are answered 403, where tyto's own answer 401.
const forbidding = "apiVersion: roost/v1\nkind: Family\nbaseline: dmtf\n" +
	"defaults: {sessions: {unauthorized: {value: {status: 403}, from: manual}}}\n"

// fifoRoost is a roost whose one family is a FIFO nobody writes.
func fifoRoost(t *testing.T) string {
	t.Helper()
	dir := roostOf(t, nil)
	if err := syscall.Mkfifo(filepath.Join(dir, "families", "plain.yaml"), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestServeRoost(t *testing.T) {
	stranger := controller.Account{UserName: "stranger", Password: "not-an-account", RoleID: "Administrator"}
	t.Run("a roost's family, named by flag or environment, is served on its profile", func(t *testing.T) {
		dir := roostOf(t, map[string]string{"forbidding.yaml": forbidding})
		for _, args := range [][]string{{"--roost", dir}, nil} {
			if args == nil {
				t.Setenv("TYTO_ROOST", dir)
			}
			addr, _, _ := launched(t, rootDump(t), append([]string{"--replay", "x", "--family", "forbidding",
				"--addr", testkit.Loopback(), "--admin-addr", testkit.Loopback()}, args...)...)
			if got := readAs(t, addr, stranger); got != 403 {
				t.Errorf("%q: a stranger reads %d, want the family's 403", args, got)
			}
		}
	})
	t.Run("a roost's family tells the controllers by its marks and keys the capture by its rule", func(t *testing.T) {
		roostDir := local.TestRoostDir()
		{
			const image = "IMG-ALPHA-STD-L1.bin"
			_, admin, _ := launched(t, "", "--replay", admitted.LevelsDump(t, image), "--roost", roostDir, "--family",
				"levels", "--addr", testkit.Loopback(), "--admin-addr", testkit.Loopback())
			if got := nodetest.StatusBlock(t, nodetest.TCPAdmin(admin))["unvalidated"]; string(got) != "[]" {
				t.Errorf("%s: unvalidated %s, want none: its line, channel and level are a row of the family's", image, got)
			}
			if got := nodetest.StatusBlock(t, nodetest.TCPAdmin(admin))["unknown"]; string(got) != "0" {
				t.Errorf("%s: %s answers name no controller, want none: the family's marks tell them", image, got)
			}
			row := `{"controller":"bmc","name":"served on family","value":"levels","from":"roost"}`
			if got := nodetest.StatusBlock(t, nodetest.TCPAdmin(admin))["source"]; !strings.Contains(string(got), row) {
				t.Errorf("source %s, want the row naming the roost's family", got)
			}
		}
		{
			_, admin, _ := launched(t, "", "--replay", admitted.LevelsDump(t, "IMG-ALPHA-STD-L1.bin"), "--family",
				profile.DMTF, "--addr", testkit.Loopback(), "--admin-addr", testkit.Loopback())
			want := `{"controller":"bmc","name":"served on family","value":"` + profile.DMTF + `","from":"embedded"}`
			if got := nodetest.StatusBlock(t, nodetest.TCPAdmin(admin))["source"]; !strings.Contains(string(got), want) {
				t.Errorf("source %s, want the row naming tyto's own family", got)
			}
		}
		_, other, _ := launched(t, "", "--replay", admitted.LevelsDump(t, "IMG-ALPHA-STD-L1.bin"), "--roost", roostDir,
			"--family", profile.DMTF, "--addr", testkit.Loopback(), "--admin-addr", testkit.Loopback())
		if got := nodetest.StatusBlock(t, nodetest.TCPAdmin(other))["unknown"]; string(got) != "6" {
			t.Errorf("a family with no marks: %s answers name no controller, want all six", got)
		}
		_, admin, _ := launched(t, "", "--replay", admitted.LevelsDump(t, "IMG-GAMMA-STD-L1.bin"), "--roost", roostDir,
			"--family", "levels", "--addr", testkit.Loopback(), "--admin-addr", testkit.Loopback())
		got := nodetest.StatusBlock(t, nodetest.TCPAdmin(admin))["unvalidated"]
		if !strings.Contains(string(got), "levels GAMMA STD L1") {
			t.Errorf("a line the family does not list: unvalidated %s, want its key", got)
		}
	})
	t.Run("without the roost, its family is none tyto has", func(t *testing.T) {
		t.Setenv("TYTO_ADMIN_TOKEN", adminSecret)
		code, _, stderr := ranServe(t, rootDump(t), "--replay", "x", "--family", "forbidding", "--addr",
			testkit.Loopback(), "--admin-addr", testkit.Loopback())
		if code != 2 || stderr != "tyto serve: --family names no family this build has profiles for\n" {
			t.Errorf("exit %d, stderr %q; want 2 and --family named", code, stderr)
		}
	})
	t.Run("a roost not there is a usage error; one refused is refused input", func(t *testing.T) {
		t.Setenv("TYTO_ADMIN_TOKEN", adminSecret)
		unmarked := t.TempDir()
		for _, c := range []struct {
			dir  string
			code int
			said string
		}{
			{filepath.Join(t.TempDir(), "HUNTER2"), 2, "--roost names no directory"},
			{unmarked, 4, "--roost is refused: roost.yaml is missing"},
			{roostOf(t, map[string]string{"plain.yaml": "apiVersion: roost/v1\nkind: HUNTER2\n"}), 4,
				"--roost is refused: profile: family plain.yaml is of another kind: line 2: /kind: not Family, which is " +
					"read here"},
			{roostOf(t, map[string]string{"plain.yaml": "apiVersion: roost/v1\nkind: Family\nbaseline: dmtf\n" +
				"defaults: {sessions: {cap: null}}\n"}), 4,
				"--roost is refused: profile: family plain.yaml is not a valid family: line 4: " +
					"/defaults/sessions/cap/value: a session cap or timeout that is not over zero"},
			{fifoRoost(t), 4, "--roost is refused: profile: family plain.yaml is not a regular file"},
			{roostOf(t, map[string]string{"dmtf.yaml": forbidding}), 4,
				"--roost is refused: profile: family dmtf.yaml has the name of another family"},
		} {
			code, stdout, stderr := ranServe(t, rootDump(t), "--replay", "x", "--roost", c.dir, "--addr",
				testkit.Loopback(), "--admin-addr", testkit.Loopback())
			if code != c.code || stdout != "" || stderr != "tyto serve: "+c.said+"\n" || strings.Contains(stderr, "HUNTER2") {
				t.Errorf("--roost %s: exit %d, stderr %q; want %d and %q", c.dir, code, stderr, c.code, c.said)
			}
		}
	})
}
