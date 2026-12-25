// SPDX-License-Identifier: BSD-3-Clause

package serve

import (
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/sineferro/tyto/internal/qemu/qemutest"
	"github.com/sineferro/tyto/machine/vm"
)

func TestHostTap(t *testing.T) {
	t.Run("a tap is read as it is named, with %n for the node's number", func(t *testing.T) {
		got, err := hostSettings(vmFile(t, "qemu: q\ndirectory: d\nnetwork: {tap: tyto%n}\n"))
		if err != nil || !reflect.DeepEqual(got.Network, &vm.Network{Tap: "tyto%n"}) {
			t.Errorf("network %+v, %v", got.Network, err)
		}
	})
	t.Run("a tap name the system would not take is refused", func(t *testing.T) {
		for _, name := range []string{"a/b", "an-interface-name-too-long", "a%d"} {
			if got, err := hostSettings(vmFile(t, "qemu: q\ndirectory: d\nnetwork: {tap: "+name+"}\n")); err == nil {
				t.Errorf("%s: network %+v", name, got.Network)
			}
		}
	})
	t.Run("more than one node on a tap whose name has no number is refused at the start", func(t *testing.T) {
		p := qemutest.NewProgram(t)
		gone(t, p)
		file := vmFile(t, "qemu: "+p.Path+"\ncode: "+p.Code+"\nvars: "+p.Vars+"\ndirectory: "+filepath.Join(p.Root, "vms")+
			"\nnetwork: {tap: tytotap0}\n")
		code, stdout, stderr := ranServe(t, "", levels(t, "--count", "2", "--vm", file)...)
		if code != 2 || stdout != "" || !strings.Contains(stderr, "%n") {
			t.Errorf("exit %d, stdout %q, stderr %.300q; want 2 and the words", code, stdout, stderr)
		}
	})
	t.Run("nodes with more virtual functions together than one may have are refused at the start", func(t *testing.T) {
		p := qemutest.NewProgram(t)
		gone(t, p)
		file := vmFile(t, "qemu: "+p.Path+"\ncode: "+p.Code+"\nvars: "+p.Vars+"\ndirectory: "+filepath.Join(p.Root, "vms")+
			"\nslots: {1: {vfio-user: \"/r/%n\", functions: {count: 64, vfio-user: \"/r/%n.%f\"}}}\n")
		code, stdout, stderr := ranServe(t, "", levels(t, "--count", "2", "--vm", file)...)
		if code != 2 || stdout != "" || !strings.Contains(stderr, "at most 128 functions together") {
			t.Errorf("exit %d, stdout %q, stderr %.300q; want 2 and the words", code, stdout, stderr)
		}
	})
	t.Run("nodes whose sockets come to one name, by their own numbers, are told what to change", func(t *testing.T) {
		p := qemutest.NewProgram(t)
		gone(t, p)
		file := vmFile(t, "qemu: "+p.Path+"\ncode: "+p.Code+"\nvars: "+p.Vars+"\ndirectory: "+filepath.Join(p.Root, "vms")+
			"\nslots: {1: {vfio-user: \"/r/1%n\", functions: {count: 1, vfio-user: \"/r/%n0\"}}}\n")
		code, stdout, stderr := ranServe(t, "", levels(t, "--count", "2", "--deployment-id", "d", "--node-number", "10", "--vm",
			file)...)
		if code != 2 || stdout != "" || !strings.Contains(stderr, "keep %n and %f apart, as in card-%n.vf%f") {
			t.Errorf("exit %d, stdout %q, stderr %.300q; want 2 and the words", code, stdout, stderr)
		}
	})
	t.Run("T-HOST-056", func(t *testing.T) {
		p := qemutest.NewProgram(t)
		gone(t, p)
		file := vmFile(t, "qemu: "+p.Path+"\ncode: "+p.Code+"\nvars: "+p.Vars+"\ndirectory: "+filepath.Join(p.Root, "vms")+
			"\nnetwork: {tap: tytoabsent%n}\n")
		code, stdout, stderr := ranServe(t, "", levels(t, "--vm", file)...)
		if code != 2 || stdout != "" || !strings.Contains(stderr, `"tytoabsent1"`) {
			t.Errorf("exit %d, stdout %q, stderr %.300q; want 2 and the tap named", code, stdout, stderr)
		}
	})
}
