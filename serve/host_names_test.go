// SPDX-License-Identifier: BSD-3-Clause

package serve

import (
	"io"
	"runtime"
	"strings"
	"testing"

	"github.com/sineferro/libhootl/net/unixsocket"
	"github.com/sineferro/roost/program/config"
	"github.com/sineferro/roost/program/exit"
	"github.com/sineferro/tyto/node"
)

// Each name in the settings that is a node's own, of a tap or of a socket, is refused where two nodes would have one.
func TestHostNames(t *testing.T) {
	const (
		console    = "virtio-console: \"/r/%n1\"\n"
		onlyOnTaps = 13 // the longest name of a tap less two digits
	)
	socket := unixsocket.MaxPath - len("/") - 2
	for _, c := range []struct {
		what, settings string // NAME is where the name is
		beside         string // a setting whose socket at node 1 is that of "/r/%n" at node 11
		tap, slots     bool
	}{
		{"the tap of the network", "network: {tap: \"NAME\"}\n", console, true, false},
		{"a card's tap", "cards: {a: {tap: \"NAME\"}}\n", console, true, false},
		{"a card's socket", "cards: {a: {socket: \"NAME\", peer: /p}}\n", console, false, false},
		{"an unlisted card's socket", "unlisted-cards: [{mac: \"02:00:5e:00:10:01\", socket: \"NAME\", peer: /p}]\n", console,
			false, false},
		{"a slot's socket", "slots: {1: {vfio-user: \"NAME\"}}\n", console, false, true},
		{"a virtual function's socket", "slots: {1: {vfio-user: \"/s/%n\", functions: {count: 1, vfio-user: \"NAME\"}}}\n",
			console, false, true},
		{"a slot's control socket", "slots: {1: {part: p, vfio-user: \"/s/%n\", control: \"NAME\"}}\n", console, false, true},
		{"the console", "virtio-console: \"NAME\"\n", "orders: \"/r/%n1\"\n", false, false},
		{"a port", "virtio-ports: [{name: a, socket: \"NAME\"}]\n", console, false, false},
		{"the orders", "orders: \"NAME\"\n", console, false, false},
	} {
		if (c.tap || c.slots) && runtime.GOOS != "linux" {
			continue
		}
		t.Run(c.what, func(t *testing.T) {
			first, long := "/", socket
			if c.tap {
				first, long = "", onlyOnTaps
			}
			const shared, meet = "a tap or a socket is one node's", "the sockets of two nodes have one name"
			for _, run := range []struct {
				name, beside string
				nodes        int
				refused      string
			}{
				{first + "a", "", 1, ""},
				{first + "a", "", 2, shared},
				{first + "a%n", "", 2, ""},
				{first + strings.Repeat("a", long) + "%n", "", 2, ""},
				{first + strings.Repeat("a", long+1) + "%n", "", 1, "--vm"},
				{"/r/%n/../a", "", 2, shared},
				{"/r/%n", c.beside, 10, ""},
				{"/r/%n", c.beside, 11, meet},
			} {
				if c.tap && strings.HasPrefix(run.name, "/") {
					continue
				}
				file := vmFile(t, "qemu: q\ndirectory: d\n"+run.beside+strings.ReplaceAll(c.settings, "NAME", run.name))
				eff := config.Effective{"vm": {Val: file, From: "flag"}, "no-sandbox": {Val: "false"}}
				err := guestSettings(Env{Stderr: io.Discard}, &node.Config{}, eff, node.Replicas{Count: run.nodes, First: 1})
				if (err != nil) != (run.refused != "") || err != nil && (exit.Code(err) != 2 ||
					!strings.Contains(err.Error(), run.refused)) {
					t.Errorf("%q of %d nodes beside %q: %v, want %q", run.name, run.nodes, run.beside, err, run.refused)
				}
			}
		})
	}
}
