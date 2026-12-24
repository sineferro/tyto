// SPDX-License-Identifier: BSD-3-Clause

package emulated

import (
	"context"
	"fmt"
	"maps"
	"net"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/sineferro/tyto/internal/qemu"
	"github.com/sineferro/tyto/platform"
)

const (
	sandbox   = "on,obsolete=deny,elevateprivileges=deny,spawn=deny,resourcecontrol=deny"
	monitorFD = 3
	consoleFD = 4
)

// storageNames is, for each storage entry of r, its file name in the directory, numbered per kind in file order.
func storageNames(r *platform.Recipe) []string {
	count := map[string]int{}
	var names []string
	for _, s := range r.Storage {
		names = append(names, fmt.Sprintf("%s%d.img", s.As, count[s.As]))
		count[s.As]++
	}
	return names
}

// kv is the options as ",k=v" in the order of their names.
func kv(opts map[string]platform.Value) string {
	var b strings.Builder
	for _, k := range slices.Sorted(maps.Keys(opts)) {
		b.WriteString("," + k + "=" + string(opts[k]))
	}
	return b.String()
}

func macString(m [6]byte) string {
	return fmt.Sprintf("%02x:%02x:%02x:%02x:%02x:%02x", m[0], m[1], m[2], m[3], m[4], m[5])
}

// commandLine is the emulator's arguments for r: its storage files in dir, each port's MAC, the socket that the serving
// port's HTTPS service is forwarded from, and the host:port of its UDP service where packets is not empty. It is a function of
// its arguments alone. The emulator runs in its seccomp sandbox where sandboxed. more is further TCP services of the serving
// port, each forwarded from its socket in dir.
func commandLine(r *platform.Recipe, dir string, macs map[string][6]byte, https, packets string,
	sandboxed bool, links []func(context.Context, net.Conn), more []int) ([]string, error) {
	if r == nil {
		return nil, ErrSettings
	}
	if len(https) > maxSocket {
		return nil, ErrSocketPath
	}
	phost, pport, err := net.SplitHostPort(packets)
	if packets != "" && err != nil {
		return nil, ErrSettings
	}
	// No sound card may reach the host's audio: a board's own one is given the backend that discards all.
	args := []string{"-no-user-config", "-display", "none", "-audio", "none", "-S",
		"-machine", r.Machine.Type + kv(r.Machine.Options)}
	if sandboxed {
		args = append([]string{"-sandbox", sandbox}, args...)
	}
	if r.Machine.Memory > 0 {
		args = append(args, "-m", strconv.FormatInt(int64(r.Machine.Memory)>>20, 10))
	}
	for _, k := range slices.Sorted(maps.Keys(r.Globals)) {
		args = append(args, "-global", k+"="+string(r.Globals[k]))
	}
	names := storageNames(r)
	for i, s := range r.Storage {
		file := "file=" + qemu.Quote(filepath.Join(dir, names[i])) + ",if="
		if s.As == platform.StorageEMMC {
			file += "sd"
		} else {
			file += "mtd"
		}
		args = append(args, "-drive", file+",format=raw,index="+strconv.Itoa(*s.Index))
	}
	for _, d := range r.Devices {
		dev := d.Driver + ",bus=" + d.Bus
		if d.Address != 0 {
			dev += fmt.Sprintf(",address=0x%02x", d.Address)
		}
		args = append(args, "-device", dev+kv(d.Options))
	}
	moreFwd, sorted := "", slices.Sorted(slices.Values(more))
	for i, guest := range sorted {
		path := forwardSocket(dir, guest)
		switch {
		case guest < 1 || guest > 65535 || guest == 443 || i > 0 && sorted[i-1] == guest:
			return nil, ErrSettings
		case len(path) > maxSocket:
			return nil, ErrSocketPath
		}
		moreFwd += ",hostfwd=unix:" + qemu.Quote(path) + "-:" + strconv.Itoa(guest)
	}
	for k, p := range r.Network {
		mac, ok := macs[p.Port]
		if !ok {
			return nil, ErrSettings
		}
		id := "n" + strconv.Itoa(k)
		net := "user,id=" + id + ",restrict=on"
		if p.Serves {
			net += ",hostfwd=unix:" + qemu.Quote(https) + "-:443"
			if packets != "" {
				net += ",hostfwd=udp:" + phost + ":" + pport + "-:623"
			}
			net += moreFwd
		}
		args = append(args, "-netdev", net, "-net", "nic,netdev="+id+",macaddr="+macString(mac))
	}
	for k, l := range r.Links {
		id, forward := "l"+strconv.Itoa(k), ""
		if served(links, k) {
			chardev, fwd, err := linkArgs(l, dir, k)
			if err != nil {
				return nil, err
			}
			args, forward = append(args, chardev...), fwd
		}
		args = append(args, "-netdev", "user,id="+id+",restrict=on,net="+l.Net+",host="+l.Peer+forward,
			"-device", l.As+",netdev="+id+",bus="+l.Bus+kv(l.Options))
	}
	parts, err := partArgs(r, dir)
	if err != nil {
		return nil, err
	}
	if r.Clock != nil {
		path := portPath(dir)
		if len(path) > maxSocket {
			return nil, ErrSocketPath
		}
		args = append(args, "-gdb", "unix:"+qemu.Quote(path)+",server=on,wait=off")
	}
	usb, err := usbArgs(r, dir)
	if err != nil {
		return nil, err
	}
	args = append(append(append(args, parts...), usb...),
		"-chardev", "socket,id=qmp,fd="+strconv.Itoa(monitorFD), "-object", "monitor-qmp,id=mon0,chardev=qmp",
		"-chardev", "socket,id=con,fd="+strconv.Itoa(consoleFD), "-serial", "chardev:con")
	return uartArgs(r, dir, args)
}
