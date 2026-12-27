// SPDX-License-Identifier: BSD-3-Clause

package vm

import (
	"strconv"
	"strings"
)

// Identity is what the guest's firmware tells of the machine it runs on: the system's, which a guest reads as the
// manufacturer, product, serial number, UUID and SKU of its computer, and the chassis'. A field that is empty, or that the
// firmware could not carry as it is, is left to the program's own default.
type Identity struct {
	Manufacturer, Product, Serial, UUID, SKU         string
	ChassisManufacturer, ChassisSerial, ChassisAsset string
}

// maxIdentityText is the longest value of an identity's, in bytes.
const maxIdentityText = 64

// identityText is s if it can be a table's string as it is: printable ASCII, not empty, not longer than
// maxIdentityText. A value that is not is not cut or changed, since the guest would then show what the model does not.
func identityText(s string) (string, bool) {
	s, ok := printable(s)
	return s, ok && len(s) <= maxIdentityText
}

// printable is s if it is not empty and holds printable ASCII alone.
func printable(s string) (string, bool) {
	if s == "" {
		return "", false
	}
	for i := range len(s) {
		if s[i] < 0x20 || s[i] > 0x7e {
			return "", false
		}
	}
	return s, true
}

// isUUID says whether s is the 8-4-4-4-12 form of hexadecimal digits that the program takes.
func isUUID(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i := range len(s) {
		switch c := s[i]; {
		case i == 8 || i == 13 || i == 18 || i == 23:
			if c != '-' {
				return false
			}
		case (c < '0' || c > '9') && (c < 'a' || c > 'f') && (c < 'A' || c > 'F'):
			return false
		}
	}
	return true
}

// identityArgs are the program's arguments for the identity: the UUID, and a table of type 1 for the system and of type
// 3 for the chassis, each with the fields that were given and none else.
func identityArgs(id Identity) []string {
	var args []string
	if isUUID(id.UUID) {
		args = append(args, "-uuid", id.UUID)
	}
	table := func(kind string, fields ...[2]string) {
		opt := ""
		for _, f := range fields {
			if v, ok := identityText(f[1]); ok {
				opt += "," + f[0] + "=" + quote(v)
			}
		}
		if opt != "" {
			args = append(args, "-smbios", "type="+kind+opt)
		}
	}
	table("1", [2]string{"manufacturer", id.Manufacturer}, [2]string{"product", id.Product},
		[2]string{"serial", id.Serial}, [2]string{"sku", id.SKU})
	table("3", [2]string{"manufacturer", id.ChassisManufacturer}, [2]string{"serial", id.ChassisSerial},
		[2]string{"asset", id.ChassisAsset})
	return args
}

// identity is the arguments for the identity that the machine has now.
func (v *VM) identity() []string {
	if v.cfg.Identity == nil {
		return nil
	}
	return identityArgs(v.cfg.Identity())
}

// serialMax is the longest serial of an NVMe controller.
const serialMax = 20

// diskSerials are the serials the disks show, for the serials the model gives them, one each and no two alike. A serial
// the controller cannot carry whole is cut to its last characters, which are what tell drives of one maker apart; one that
// is missing, that is not printable ASCII, or that an earlier disk shows is "disk" and its place, since two controllers
// of one serial do not both work.
func diskSerials(raw []string) []string {
	out := make([]string, len(raw))
	taken := map[string]bool{}
	for i, s := range raw {
		s, _ = printable(strings.TrimSpace(s))
		if len(s) > serialMax {
			s = strings.TrimSpace(s[len(s)-serialMax:])
		}
		for own := "disk" + strconv.Itoa(i); s == "" || taken[s]; own += "x" {
			s = own
		}
		out[i], taken[s] = s, true
	}
	return out
}
