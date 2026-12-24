// SPDX-License-Identifier: BSD-3-Clause

package sanitize

import (
	"slices"
	"strings"

	"github.com/sineferro/tyto/internal/credential"
	"github.com/sineferro/tyto/internal/identity"
)

// ipmiTables are the dumps whose lines are rows of a table, columns between bars, not fields.
var ipmiTables = []string{"sdr", "sel"}

// ipmiField is the name and the value of a line of a field layout, "name : value", read at its first colon whatever
// stands around it, each without the blanks around it; a colon inside a redaction, "<redacted:N>", is not one. A
// line with no colon, or none before it, is no field.
func ipmiField(line string) (name, value string, ok bool) {
	i := -1
	for at := 0; at < len(line); {
		j := strings.IndexByte(line[at:], ':')
		if j < 0 {
			return "", "", false
		}
		j += at
		if n := redactionAt(line, j); n > 0 {
			at = n
			continue
		}
		i = j
		break
	}
	if i < 0 {
		return "", "", false
	}
	if name = strings.TrimSpace(line[:i]); name == "" {
		return "", "", false
	}
	return name, strings.TrimSpace(line[i+1:]), true
}

// redactionAt is the end of the redaction whose colon stands at i of line, or 0.
func redactionAt(line string, i int) int {
	const prefix = "<redacted"
	if i < len(prefix) {
		return 0
	}
	if n := credential.MarkedAt(line[i-len(prefix):]); n > 0 {
		return i - len(prefix) + n
	}
	return 0
}

// ipmiSafe are the fields, by lower-case name, that hold no identifier: what ipmitool prints of a FRU's types, makers
// and parts, of a LAN channel's settings, and of a controller's revisions.
var ipmiSafe = []string{
	"fru device description", "chassis type", "chassis part number", "board mfg date", "board mfg", "board product",
	"board part number", "product manufacturer", "product name", "product part number", "product version",
	"set in progress", "auth type support", "auth type enable", "ip address source", "subnet mask", "ip header",
	"bmc arp control", "gratituous arp intrvl", "802.1q vlan id", "802.1q vlan priority", "rmcp+ cipher suites",
	"cipher suite priv max", "bad password threshold", "invalid password disable", "attempt count reset int",
	"user lockout interval", "device id", "device revision", "firmware revision", "ipmi version", "manufacturer id",
	"manufacturer name", "product id", "device available", "provides device sdrs", "additional device support",
	"aux firmware rev info", "timestamp",
}

// ipmiClass is the class of the original a field holds by its name, and whether the name is known: a field of a class,
// or one known to hold none (class empty). A field whose name is not known may hold anything.
func ipmiClass(name string) (identity.Class, bool) {
	n := strings.ToLower(name)
	switch {
	case strings.Contains(n, "community"):
		return identity.Secret, true
	case strings.Contains(n, "serial"), strings.HasSuffix(n, "asset tag"), strings.HasSuffix(n, "service tag"),
		strings.HasSuffix(n, " extra"):
		return identity.Serial, true
	case strings.HasSuffix(n, "mac address"), strings.HasSuffix(n, "gateway mac"):
		return identity.MAC, true
	case n == "ip address", strings.HasSuffix(n, "gateway ip"):
		return identity.IP, true
	case strings.Contains(n, "guid"):
		return identity.UUID, true
	}
	return "", slices.Contains(ipmiSafe, n)
}
