// SPDX-License-Identifier: BSD-3-Clause

package serve

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"

	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/roost/testing/testkit"
)

func numbersFile(t *testing.T, text string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "identity.yaml")
	testkit.Must(t, os.WriteFile(path, []byte(text), 0o600))
	return path
}

func TestServeIdentity(t *testing.T) {
	const planted = "3c:6d:66:00:30:01"
	integrity := modelledFrom(t, machines.Named(t, "integrity"))
	at := func(path string) []string {
		return integrity.line("--platform", integrity.platform, "--bundle", integrity.bundle, "--identity", path)
	}
	served := func(text string) []string { return at(numbersFile(t, text)) }
	t.Run("the numbers of the file are served and listed, and no log has them", func(t *testing.T) {
		inventory := filepath.Join(t.TempDir(), "nodes.json")
		args := append(served(`nodes: {2: {nic1: {serial: 0012345678, mac.P1: "`+planted+`"}}}`), "--count", "2",
			"--deployment-id", "lab", "--inventory", inventory, "--accounts", accountsFile(t, replayAccount))
		rf, _, stderr := launchedNodes(t, "", 2, args...)
		for i, want := range []string{"", "0012345678"} {
			_, body := getWith(t, rf[i], "/redfish/v1/Chassis/1/NetworkAdapters/Nic1", loginAt(t, rf[i], replayAccount))
			if got := leaves(t, []byte(body))["/SerialNumber"]; got == "" || (got == "0012345678") != (want != "") {
				t.Errorf("node %d shows the serial number %q, stated %q", i+1, got, want)
			}
		}
		listed, err := os.ReadFile(inventory)
		testkit.Must(t, err)
		if strings.Count(string(listed), strings.ToUpper(planted)) != 1 {
			t.Errorf("the inventory is %s", listed)
		}
		if log := stderr.String(); strings.Contains(log, "0012345678") || strings.Contains(strings.ToLower(log), planted) {
			t.Errorf("the log tells a number: %s", log)
		}
	})
	rack := `nodes: {1: {nic1: {serial: a}}, 2: {nic1: {serial: 0012345678}}, 64: {other: {uuid: b}}}`
	t.Run("a node that is served by its number takes its own of the file of a rack", func(t *testing.T) {
		for number, unused := range map[string]int{"2": 2, "3": 3} {
			rf, _, stderr := launchedNodes(t, "", 1, append(served(rack), "--deployment-id", "lab", "--node-number", number,
				"--accounts", accountsFile(t, replayAccount))...)
			_, body := getWith(t, rf[0], "/redfish/v1/Chassis/1/NetworkAdapters/Nic1", loginAt(t, rf[0], replayAccount))
			got := leaves(t, []byte(body))["/SerialNumber"]
			if got == "" || got == "a" || (got == "0012345678") != (number == "2") {
				t.Errorf("node %s shows the serial number %q", number, got)
			}
			want := fmt.Sprintf("nodes of the file of --identity that are not in this run: %d\n", unused)
			if log := stderr.String(); strings.Count(log, want) != 1 {
				t.Errorf("the log of node %s is %q, want %q", number, log, want)
			}
		}
	})
	for name, c := range map[string]struct {
		args []string
		want string
	}{
		"a node past the last, by number": {append(served("nodes: {65: {nic1: {serial: a}}}"), "--deployment-id", "lab",
			"--node-number", "2"), "--identity: node 65: the run serves no node"},
		"a node beside one that has no number": {served("nodes: {2: {nic1: {serial: a}}}"),
			"--identity: node 2: the run serves no node"},
		"a node beside several": {append(served(rack), "--deployment-id", "lab", "--node-number", "2", "--count", "2"),
			"--identity: node 1: the run serves no node"},
		"no text of another node": {append(served("nodes: {1: {nic1: {serial: [a]}}}"), "--deployment-id", "lab",
			"--node-number", "2"), "--identity: line 1: the entry has no value"},
		"no file":  {at("/absent/x"), "--identity names no readable file"},
		"a replay": {[]string{"--replay", integrity.dump, "--identity", "x"}, "--identity names numbers of a modelled node"},
		"no YAML":  {served("nodes: [" + planted), "--identity: the file is not YAML"},
		"another key": {served("nodes: {1: {nic1: {serial: a}}}\n" + planted + ": 1"),
			"--identity: the file is one mapping, nodes"},
		"a list":            {served("[" + `"` + planted + `"]`), "--identity: the file is one mapping, nodes"},
		"a node by a name":  {served("nodes: {01: {nic1: {serial: a}}}"), "--identity: line 1: a node is named by its number"},
		"nothing of a node": {served("nodes:\n  1:\n"), "--identity: line 2: the entry has no value of its kind"},
		"a number for a part": {served("nodes: {1: {nic1: " + `"` + planted + `"}}`),
			"--identity: line 1: the entry has no value"},
		"null":              {served("nodes: {1: {nic1: {serial: null}}}"), "--identity: line 1: the entry has no value"},
		"a list of numbers": {served("nodes: {1: {nic1: {serial: [a]}}}"), "--identity: line 1: the entry has no value"},
		"one name twice":    {served("nodes: {1: {nic1: {serial: a, serial: b}}}"), "--identity: the file"},
		"a number no row gives": {served(`nodes: {1: {nic1: {mac.P7: "` + planted + `"}}}`),
			`--identity: node 1, "nic1", "mac.P7": no row of the platform`},
		"a number that a resource does not show": {served(`nodes: {1: {/redfish/v1/Nope: {mac: "` + planted + `"}}}`),
			`--identity: node 1, "/redfish/v1/Nope", "mac": the capture shows no such number there`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("TYTO_ADMIN_TOKEN", adminSecret)
			code, stdout, stderr := ranServe(t, "", c.args...)
			if code != 2 || stdout != "" || !strings.Contains(stderr, c.want) || strings.Contains(stderr, planted) {
				t.Errorf("exit %d, stdout %q, stderr %q; want 2 and %q, and no value", code, stdout, stderr, c.want)
			}
		})
	}
}

// A file of any bytes is read or refused, and a refusal, which may name a key, tells no value.
func FuzzStatedIn(f *testing.F) {
	for _, s := range []string{"nodes: {1: {nic1: {serial: QQQQQQ, mac.P1: \"3c:6d:66:00:30:01\"}}}", "nodes: {QQQQQQ: {}}",
		"nodes: {1: {nic1: {serial: [QQQQQQ]}}}", "QQQQQQ: 1", "nodes: {1: QQQQQQ}", "nodes: {1: {a: {b: !QQQQQQ c}}}", "[QQQQQQ",
		"nodes: {1: {a: &QQQQQQ {b: c}}}", "nodes: *QQQQQQ", "", "nodes:\n  1:\n", "nodes: {1: {a: {b: 0x10}}}"} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		got, err := statedIn(data)
		if err != nil {
			var doc yaml.Node
			if yaml.Unmarshal(data, &doc) == nil && names(&doc, "QQQQQQ") {
				return
			}
			if got := err.Error(); strings.Contains(got, "QQQQQQ") {
				t.Fatalf("the refusal tells what the file holds: %s", got)
			}
			return
		}
		for n, parts := range got {
			for _, numbers := range parts {
				for _, text := range numbers {
					if n < 1 || !strings.Contains(string(data), text) &&
						utf8.Valid(data) && !strings.ContainsAny(string(data), "\\'\"\n|>\r\u0085\u2028\u2029") {
						t.Fatalf("node %d has %q, which the file does not write", n, text)
					}
				}
			}
		}
	})
}

// names says whether a key below n holds the word.
func names(n *yaml.Node, word string) bool {
	for i, c := range n.Content {
		if n.Kind == yaml.MappingNode && i%2 == 0 && strings.Contains(c.Value, word) || names(c, word) {
			return true
		}
	}
	return false
}
