// SPDX-License-Identifier: BSD-3-Clause

//go:build linux && amd64

package main

import (
	"encoding/binary"
	"os"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"

	"github.com/sineferro/tyto/testing/guest/agent"
)

// followLinks brings the Ethernet interfaces up, which is what has them show a carrier, and reports each as its carrier is, and
// as it changes. The socket is open before the interfaces are brought up, so that no change goes unheard.
func followLinks(a *agent.Agent) {
	fd, err := unix.Socket(unix.AF_NETLINK, unix.SOCK_RAW|unix.SOCK_CLOEXEC, unix.NETLINK_ROUTE)
	if err != nil || unix.Bind(fd, &unix.SockaddrNetlink{Family: unix.AF_NETLINK, Groups: unix.RTMGRP_LINK}) != nil {
		return
	}
	if ents, err := os.ReadDir("/sys/class/net"); err == nil {
		for _, e := range ents {
			if kind, _ := os.ReadFile("/sys/class/net/" + e.Name() + "/type"); strings.TrimSpace(string(kind)) == "1" {
				setUp(e.Name())
			}
		}
	}
	go func() {
		known := map[string]bool{}
		buf := make([]byte, 1<<16)
		for {
			n, _, err := unix.Recvfrom(fd, buf, 0)
			if err != nil {
				return
			}
			msgs, err := syscall.ParseNetlinkMessage(buf[:n])
			if err != nil {
				continue
			}
			for _, m := range msgs {
				if m.Header.Type != unix.RTM_NEWLINK || len(m.Data) < unix.SizeofIfInfomsg {
					continue
				}
				kind, flags := binary.LittleEndian.Uint16(m.Data[2:]), binary.LittleEndian.Uint32(m.Data[8:])
				name := linkName(m)
				if name == "" || kind != unix.ARPHRD_ETHER {
					continue
				}
				up := flags&unix.IFF_LOWER_UP != 0
				if was, seen := known[name]; !seen || was != up {
					known[name] = up
					a.Link(name, up)
				}
			}
		}
	}()
}

// linkName is the interface name that a link message holds.
func linkName(m syscall.NetlinkMessage) string {
	attrs, err := syscall.ParseNetlinkRouteAttr(&m)
	if err != nil {
		return ""
	}
	for _, at := range attrs {
		if at.Attr.Type == unix.IFLA_IFNAME {
			return strings.TrimRight(string(at.Value), "\x00")
		}
	}
	return ""
}

// setUp brings the interface up.
func setUp(name string) {
	fd, err := unix.Socket(unix.AF_INET, unix.SOCK_DGRAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return
	}
	defer unix.Close(fd)
	req, err := unix.NewIfreq(name)
	if err != nil || unix.IoctlIfreq(fd, unix.SIOCGIFFLAGS, req) != nil {
		return
	}
	req.SetUint16(req.Uint16() | unix.IFF_UP)
	_ = unix.IoctlIfreq(fd, unix.SIOCSIFFLAGS, req)
}
