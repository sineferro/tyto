// SPDX-License-Identifier: BSD-3-Clause

package serve

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/testing/testkit"
	"github.com/sineferro/tyto/inventory"
	"github.com/sineferro/tyto/node/nodetest"
)

func TestServeHostProgram(t *testing.T) {
	written := func(t *testing.T, script string) string {
		t.Helper()
		path := filepath.Join(t.TempDir(), "software")
		testkit.Must(t, os.WriteFile(path, []byte("#!/bin/sh\n"+script+"\n"), 0o700)) //nolint:gosec // it is to be run
		return path
	}
	t.Run("T-HOST-093", func(t *testing.T) {
		dir := t.TempDir()
		for _, n := range []string{"1", "2"} {
			testkit.Must(t, syscall.Mkfifo(filepath.Join(dir, n), 0o600))
		}
		path := written(t, "echo $TYTO_SERIAL $TYTO_UUID $PPID $$ > "+dir+"/$TYTO_NODE; exec sleep 1000")
		file := filepath.Join(dir, "inventory")
		var pids []int
		t.Cleanup(func() { // after the nodes have ended
			for _, pid := range pids {
				if syscall.Kill(pid, 0) == nil {
					t.Errorf("process %d outlived its node", pid)
				}
			}
		})
		t.Setenv("TYTO_TEST_FAMILY", "")
		m := machines.Named(t, "host-on") // whose computer has booted as the nodes start
		launchedNodes(t, "", 2, modelledFrom(t, m).line("--platform", m.Machine.Platform, "--bundle", m.Bundles(t)[0],
			"--host-program", path, "--count", "2", "--inventory", file)...)
		b, err := os.ReadFile(file)
		testkit.Must(t, err)
		var records []inventory.Record
		testkit.Must(t, json.Unmarshal(b, &records))
		for i, r := range records {
			told := make(chan []byte, 1)
			go func() {
				b, _ := os.ReadFile(filepath.Join(dir, strconv.Itoa(i+1))) // waits for the program to write
				told <- b
			}()
			f := strings.Fields(string(nodetest.Within(t, told)))
			if want := r.Systems[0]; len(f) != 4 || want.Serial == "" || f[0] != want.Serial || f[1] != want.UUID {
				t.Fatalf("the program of node %d was told %q, want the system that the node serves", i+1, f)
			}
			for _, text := range f[2:] {
				pid, err := strconv.Atoi(text)
				testkit.Must(t, err)
				pids = append(pids, pid)
			}
		}
	})
	t.Run("it runs beside an emulated controller, whose file gives no qemu", func(t *testing.T) {
		m := machines.Named(t, "levels")
		cfg, _, _, _, err := settings(Env{Getenv: func(k string) (string, bool) { return adminSecret, k == "TYTO_ADMIN_TOKEN" }},
			map[string]string{"roost": m.Roost, "platform": m.Machine.Platform, "emulate": "bmc", "image": "bmc=image",
				"no-sandbox": "true", "vm": vmFile(t, "emulator: e\ndirectory: d\n"), "host-program": "software"})
		if err != nil || cfg.Emulate == nil || cfg.Host != nil || cfg.HostProgram != "software" {
			t.Errorf("emulated %+v, host %+v, program %q, %v", cfg.Emulate, cfg.Host, cfg.HostProgram, err)
		}
	})
	for name, c := range map[string]struct {
		line func(t *testing.T) []string
		want string
	}{
		"a program that is not there": {func(t *testing.T) []string {
			return levels(t, "--host-program", "/absent/software")
		}, "--host-program: the program is not found"},
		"no name": {func(t *testing.T) []string { return levels(t, "--host-program", "") }, "--host-program is empty"},
		"a virtual machine too": {func(t *testing.T) []string {
			return levels(t, "--host-program", written(t, ""), "--vm", vmFile(t, "qemu: q\ndirectory: d\n"))
		}, "give one of the two"},
		"a capture that is replayed, not modelled": {func(t *testing.T) []string {
			return append(modelledFrom(t, machines.Named(t, "levels")).line(), "--host-program", written(t, ""))
		}, "software of a modelled node's host"},
	} {
		t.Run(name+" refuses the start, naming it", func(t *testing.T) {
			t.Setenv("TYTO_ADMIN_TOKEN", adminSecret)
			code, stdout, stderr := ranServe(t, "", c.line(t)...)
			if code != 2 || stdout != "" || !strings.Contains(stderr, c.want) {
				t.Errorf("exit %d, stdout %q, stderr %.300q; want 2 and %q", code, stdout, stderr, c.want)
			}
		})
	}
}
