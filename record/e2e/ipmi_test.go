// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"bufio"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/sineferro/tyto/testing/testkit"
)

// shimEntry is one line of the shim's log.
type shimEntry struct {
	Verbs   []string `json:"verbs"`
	Options []string `json:"options"`
}

// shimmed runs tyto record ipmi with log and args in front of the test binary standing in for ipmitool, which exits
// with code, and returns the shim's exit code and what it printed.
func shimmed(t *testing.T, log string, code string, args ...string) (int, string) {
	t.Helper()
	t.Setenv(ipmitoolEnv, code)
	inv := invoke(t, append([]string{"ipmi", "--log", log, "--ipmitool", os.Args[0], "--"}, args...)...)
	return inv.ended(t), inv.stdout.String()
}

// shimLog is every entry of the log at p.
func shimLog(t *testing.T, p string) []shimEntry {
	t.Helper()
	data, err := os.ReadFile(p)
	testkit.Must(t, err)
	var out []shimEntry
	sc := bufio.NewScanner(strings.NewReader(string(data)))
	for sc.Scan() {
		var e shimEntry
		if err := json.Unmarshal(sc.Bytes(), &e); err != nil {
			t.Fatalf("a log line is not JSON: %v", err)
		}
		out = append(out, e)
	}
	return out
}

func TestIPMIShim(t *testing.T) {
	t.Run("T-REC-239", func(t *testing.T) {
		secrets := []string{"bmc-host-a1", "op-user-b2", "pw-c3", "newpw-d4", "envpw-e5", "192.0.2.5", "pwfile-f6",
			"kgkey-g7", "newname-h8", "secretword", "testpw-i0", "lanplus", "kgplain-k1", "selfile-s1", "execfile-e1",
			"hexkey-y1", "sdrcache-c1", "seloem-o1", "ADMINISTRATOR", "oemtype-o2"}
		t.Setenv("IPMI_PASSWORD", "envpw-e5")
		log := filepath.Join(t.TempDir(), "ipmi.log")
		v := func(words ...string) []string { return append([]string{}, words...) }
		cases := []struct {
			args []string
			want shimEntry
		}{
			{v("-I", "lanplus", "-H", "bmc-host-a1", "-U", "op-user-b2", "-P", "pw-c3", "user", "set", "password", "2",
				"newpw-d4"), shimEntry{v("user", "set", "password"), v("-I", "-H", "-U", "-P")}},
			{v("-I", "lanplus", "-H", "bmc-host-a1", "-U", "op-user-b2", "-E", "sdr", "list"),
				shimEntry{v("sdr", "list"), v("-I", "-H", "-U", "-E")}},
			{v("lan", "set", "1", "ipaddr", "192.0.2.5"), shimEntry{v("lan", "set"), v()}},
			{v("-f", "pwfile-f6", "-H", "bmc-host-a1", "chassis", "status"), shimEntry{v("chassis", "status"), v("-f", "-H")}},
			{v("-k", "kgkey-g7", "-H", "bmc-host-a1", "mc", "info"), shimEntry{v("mc", "info"), v("-k", "-H")}},
			{v("-y", "hexkey-y1", "chassis", "status"), shimEntry{v("chassis", "status"), v("-y")}},
			{v("-S", "sdrcache-c1", "-O", "seloem-o1", "-L", "ADMINISTRATOR", "-p", "623", "-o", "oemtype-o2", "-t", "0x20",
				"-m", "0x20", "mc", "info"), shimEntry{v("mc", "info"), v("-S", "-O", "-L", "-p", "-o", "-t", "-m")}},
			{v("chassis", "power", "status"), shimEntry{v("chassis", "power", "status"), v()}},
			{v("-Hbmc-host-a1", "-Ppw-c3", "-vv", "user", "set", "name", "3", "newname-h8"),
				shimEntry{v("user", "set", "name"), v("-H", "-P", "-v", "-v")}},
			{v("-X", "secretword", "chassis", "power", "on"), shimEntry{v(), v("-X")}},
			{v("-X", "status", "chassis", "power", "on"), shimEntry{v(), v("-X")}},
			{v("user", "set", "password", "status"), shimEntry{v("user", "set", "password"), v()}},
			{v("user", "set", "name", "list"), shimEntry{v("user", "set", "name"), v()}},
			{v("lan", "set", "ipaddr"), shimEntry{v("lan", "set"), v()}},
			{v("user", "test", "2", "16", "testpw-i0"), shimEntry{v("user", "test"), v()}},
			{v("-H", "bmc-host-a1", "chassis", "-U", "op-user-b2", "power", "status"),
				shimEntry{v("chassis", "power", "status"), v("-H", "-U")}},
			{v("channel", "setkg", "plain", "kgplain-k1"), shimEntry{v("channel", "setkg", "plain"), v()}},
			{v("sel", "save", "selfile-s1"), shimEntry{v("sel", "save"), v()}},
			{v("exec", "execfile-e1"), shimEntry{v("exec"), v()}},
			{v("delloem", "lan", "set", "shared", "with", "failover", "all", "nics"),
				shimEntry{v("delloem", "lan", "set", "shared", "with", "failover", "all", "nics"), v()}},
			{v("chassis", "power", "status", "chassis", "power", "status", "chassis", "power", "status"),
				shimEntry{v("chassis", "power", "status", "chassis", "power", "status", "chassis", "power"), v()}},
			{v("-H", "bmc-host-a1", "--", "chassis", "power", "status"), shimEntry{v("chassis", "power", "status"), v("-H")}},
			{v("Chassis", "power", "status"), shimEntry{v(), v()}},
			{v("chassis", "restart_cause"), shimEntry{v("chassis", "restart_cause"), v()}},
			{v("chassis", "power_x", "status"), shimEntry{v("chassis"), v()}},
			{v("sdr", "type", "a.b"), shimEntry{v("sdr", "type"), v()}},
			{v("sel", "get-x"), shimEntry{v("sel"), v()}},
			{v("channel", "setkg", "plain", "password"), shimEntry{v("channel", "setkg", "plain"), v()}},
			{v("channel", "setkg", "password"), shimEntry{v("channel", "setkg"), v()}},
			{v("exec", "dump"), shimEntry{v("exec"), v()}},
			{v("sel", "save", "list"), shimEntry{v("sel", "save"), v()}},
			{v("sdr", "dump", "list"), shimEntry{v("sdr", "dump"), v()}},
		}
		for i, c := range cases {
			code, stdout := shimmed(t, log, "0", c.args...)
			var ran []string
			if code != 0 || json.Unmarshal([]byte(stdout), &ran) != nil || !slices.Equal(ran, c.args) {
				t.Errorf("%q: exit %d, ipmitool ran with %q; want 0 and the arguments unchanged", c.args, code, stdout)
			}
			got := shimLog(t, log)
			if len(got) != i+1 || !reflect.DeepEqual(got[i], c.want) {
				t.Errorf("%q logged %+v, want %+v", c.args, got[len(got)-1], c.want)
			}
		}
		info, err := os.Lstat(log)
		if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 {
			t.Errorf("the log is %v (%v), want a file 0600", info, err)
		}
		data, err := os.ReadFile(log)
		testkit.Must(t, err)
		for _, s := range secrets {
			if strings.Contains(string(data), s) {
				t.Errorf("the log holds %q", s)
			}
		}
	})

	t.Run("ipmitool's exit code is the shim's, unchanged", func(t *testing.T) {
		log := filepath.Join(t.TempDir(), "ipmi.log")
		for _, code := range []int{1, 2, 5, 7, 13, 100, 255} {
			if got, _ := shimmed(t, log, strconv.Itoa(code), "chassis", "power", "status"); got != code {
				t.Errorf("exit %d, want ipmitool's %d", got, code)
			}
		}
		if n := len(shimLog(t, log)); n != 7 {
			t.Errorf("%d log lines, want each call logged", n)
		}
	})

	t.Run("ipmitool killed by a signal: exit 128 and its number, and a message naming it", func(t *testing.T) {
		log := filepath.Join(t.TempDir(), "ipmi.log")
		t.Setenv(ipmitoolEnv, "kill")
		inv := invoke(t, "ipmi", "--log", log, "--ipmitool", os.Args[0], "--", "chassis", "status")
		if code := inv.ended(t); code != 128+int(syscall.SIGTERM) || !strings.Contains(inv.stderr.String(), "signal") {
			t.Errorf("exit %d, stderr %q; want %d and the signal named", code, inv.stderr.String(), 128+int(syscall.SIGTERM))
		}
	})

	t.Run("an ipmitool that is not there exits 2 with nothing logged", func(t *testing.T) {
		log := filepath.Join(t.TempDir(), "ipmi.log")
		inv := invoke(t, "ipmi", "--log", log, "--ipmitool", filepath.Join(t.TempDir(), "absent"), "--", "chassis", "status")
		if code := inv.ended(t); code != 2 {
			t.Errorf("exit %d, want 2", code)
		}
		if _, err := os.Lstat(log); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("the log was made (%v)", err)
		}
	})

	t.Run("arguments exactly at the bounds run", func(t *testing.T) {
		log := filepath.Join(t.TempDir(), "ipmi.log")
		count := append([]string{"raw"}, slices.Repeat([]string{"0x00"}, 1023)...)
		bytes := []string{"raw", strings.Repeat("y", 64<<10-3)}
		for _, args := range [][]string{count, bytes} {
			if code, stdout := shimmed(t, log, "0", args...); code != 0 || stdout == "" {
				t.Errorf("%d arguments: exit %d; want 0 and ipmitool run", len(args), code)
			}
		}
	})

	t.Run("without -- the arguments are ipmitool's all the same", func(t *testing.T) {
		log := filepath.Join(t.TempDir(), "ipmi.log")
		t.Setenv(ipmitoolEnv, "0")
		inv := invoke(t, "ipmi", "--log", log, "--ipmitool", os.Args[0], "chassis", "power", "status")
		var ran []string
		if code := inv.ended(t); code != 0 || json.Unmarshal([]byte(inv.stdout.String()), &ran) != nil ||
			!slices.Equal(ran, []string{"chassis", "power", "status"}) {
			t.Errorf("exit %d, ipmitool ran with %q", code, inv.stdout.String())
		}
		if got := shimLog(t, log); len(got) != 1 || !slices.Equal(got[0].Verbs, []string{"chassis", "power", "status"}) {
			t.Errorf("logged %+v", got)
		}
	})

	t.Run("a log that cannot be written to, or is open to others, or argv past its bounds, exits 2 and runs nothing",
		func(t *testing.T) {
			dir := t.TempDir()
			target := filepath.Join(dir, "target")
			testkit.Must(t, os.WriteFile(target, nil, 0o600))
			link := filepath.Join(dir, "link")
			testkit.Must(t, os.Symlink(target, link))
			fifo := filepath.Join(dir, "fifo.log")
			testkit.Must(t, syscall.Mkfifo(fifo, 0o600))
			open := filepath.Join(dir, "open.log")
			testkit.Must(t, os.WriteFile(open, nil, 0o600))
			testkit.Must(t, os.Chmod(open, 0o644))
			for _, c := range []struct {
				log  string
				args []string
			}{
				{dir, []string{"chassis", "status"}},
				{filepath.Join(dir, "absent", "ipmi.log"), []string{"chassis", "status"}},
				{link, []string{"chassis", "status"}},
				{open, []string{"chassis", "status"}},
				{fifo, []string{"chassis", "status"}},
				{filepath.Join(dir, "count.log"), append([]string{"raw"}, slices.Repeat([]string{"x"}, 1024)...)},
				{filepath.Join(dir, "bytes.log"), []string{"raw", strings.Repeat("y", 64<<10-2)}},
				{"", []string{"chassis", "status"}},
			} {
				if code, stdout := shimmed(t, c.log, "0", c.args...); code != 2 || stdout != "" {
					t.Errorf("log %q, %d arguments: exit %d, printed %.40q; want 2 and ipmitool not run", c.log, len(c.args),
						code, stdout)
				}
			}
			for _, p := range []string{target, open} {
				if data, err := os.ReadFile(p); err != nil || len(data) != 0 {
					t.Errorf("%s holds %d bytes (%v)", p, len(data), err)
				}
			}
			if info, err := os.Stat(open); err != nil || info.Mode().Perm() != 0o644 {
				t.Errorf("the open log became %v (%v)", info.Mode(), err)
			}
		})
}
