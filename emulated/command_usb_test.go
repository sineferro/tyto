// SPDX-License-Identifier: BSD-3-Clause

package emulated

import (
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sineferro/roost/platform"
)

// usbBoard is board with ports of its virtual hub exported.
func usbBoard(ports int) *platform.Recipe {
	r := board()
	r.USB = &platform.RecipeUSB{Hub: "/machine/soc/vhub", Driver: "soc.vhub-hub", Ports: ports}
	return r
}

// after is the values of every flag in args whose value starts with prefix.
func after(args []string, flag, prefix string) []string {
	var out []string
	for i := 0; i+1 < len(args); i++ {
		if args[i] == flag && strings.HasPrefix(args[i+1], prefix) {
			out = append(out, args[i+1])
		}
	}
	return out
}

func TestCommandLineUSB(t *testing.T) {
	const dir = "/run/node,1/bmc"
	t.Run("T-EMUC-070", func(t *testing.T) {
		for _, ports := range []int{1, 7} {
			t.Run(strconv.Itoa(ports)+" ports", func(t *testing.T) {
				args, err := commandLine(usbBoard(ports), nil, dir, macs, "127.0.0.1:8443", "", true, nil, nil)
				if err != nil {
					t.Fatal(err)
				}
				pair(t, args, "-device", "usb-export-hc,id=usbhc")
				pair(t, args, "-device", "soc.vhub-hub,vhub=/machine/soc/vhub,bus=usbhc.0,port=1")
				var socks, exports []string
				for i := 1; i <= ports; i++ {
					n := strconv.Itoa(i)
					socks = append(socks, "socket,id=usb"+n+",path=/run/node,,1/bmc/usb"+n+".sock,server=on,wait=off")
					exports = append(exports, "usb-redir-export,hc=usbhc,port=1."+n+",chardev=usb"+n)
				}
				if got := after(args, "-chardev", "socket,id=usb"); !slices.Equal(got, socks) {
					t.Errorf("sockets = %q, want %q", got, socks)
				}
				if got := after(args, "-device", "usb-redir-export"); !slices.Equal(got, exports) {
					t.Errorf("exports = %q, want %q", got, exports)
				}
			})
		}
		t.Run("a recipe without usb has none of it", func(t *testing.T) {
			args, err := commandLine(board(), nil, dir, macs, "127.0.0.1:8443", "", true, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			for _, a := range args {
				if strings.Contains(a, "usb-export") || strings.Contains(a, "vhub") || strings.HasPrefix(a, "socket,id=usb") {
					t.Errorf("%q is given", a)
				}
			}
		})
		t.Run("a socket path past what a unix socket takes is refused", func(t *testing.T) {
			long := "/" + strings.Repeat("d", maxSocket-len("/usb1.sock"))
			_, err := commandLine(usbBoard(1), nil, long, macs, "127.0.0.1:8443", "", true, nil, nil)
			if !errors.Is(err, ErrSocketPath) {
				t.Errorf("commandLine = %v, want ErrSocketPath", err)
			}
			_, err = commandLine(usbBoard(1), nil, long[:len(long)-1], macs, "127.0.0.1:8443", "", true, nil, nil)
			if err != nil {
				t.Errorf("commandLine at the bound = %v", err)
			}
		})
	})
}
