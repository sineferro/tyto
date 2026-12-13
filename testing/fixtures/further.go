// SPDX-License-Identifier: BSD-3-Clause

package fixtures

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sineferro/tyto/internal/atrest"
	"github.com/sineferro/tyto/internal/format/ipmi"
	"github.com/sineferro/tyto/internal/identity"
)

// ipmiFiles are the IPMI dump's files, in output order.
var ipmiFiles = []string{"fru", "sdr", "sel", "lan-print", "mc-info", "mc-guid"}

// first is the notation of the first planted value of class that holds index n of its notations, or fallback.
func (pl *plan) first(class identity.Class, n int, fallback string) string {
	for _, pv := range pl.values {
		if pv.value.Class == class && n < len(pv.notations) {
			return pv.notations[n]
		}
	}
	return fallback
}

// ipv4 is the planted IPv4 addresses, in set order.
func (pl *plan) ipv4() []string {
	var out []string
	for _, pv := range pl.values {
		if pv.value.Class == identity.IP && !strings.Contains(pv.value.Value, ":") {
			out = append(out, pv.value.Value)
		}
	}
	return out
}

// logMessages are the Message of each log entry resource the build serves, in path order.
func (b *builder) logMessages() ([]string, error) {
	var out []string
	for _, r := range b.resources {
		if r.status != 200 || !json.Valid(r.body) {
			continue
		}
		var doc struct {
			Type    string `json:"@odata.type"`
			Message string
		}
		if json.Unmarshal(r.body, &doc) != nil || doc.Type[strings.LastIndex(doc.Type, ".")+1:] != "LogEntry" {
			continue
		}
		if strings.ContainsAny(doc.Message, "\r\n") {
			return nil, fmt.Errorf("fixtures: the log entry %s has a message of more than one line", r.path)
		}
		out = append(out, doc.Message)
	}
	return out, nil
}

// ipmiTexts are the six dumps' texts, in ipmitool's layouts, by file name.
func (b *builder) ipmiTexts(pl *plan) (map[string]string, error) {
	messages, err := b.logMessages()
	if err != nil {
		return nil, err
	}
	serial := pl.first(identity.Serial, 0, "SN-0000000001")
	addrs := append(pl.ipv4(), "192.0.2.10", "192.0.2.1")
	text := map[string]string{
		"fru": "FRU Device Description : Builtin FRU Device (ID 0)\n" +
			" Chassis Type          : Rack Mount Chassis\n" +
			" Chassis Serial        : " + serial + "\n" +
			" Board Mfg             : Example Maker\n" +
			" Board Product         : Example Board\n" +
			" Board Serial          : " + serial + "\n" +
			" Product Manufacturer  : Example Maker\n" +
			" Product Name          : Example Server\n" +
			" Product Serial        : " + serial + "\n" +
			" Chassis Extra         : rack " + serial + "\n" +
			" Board Extra:" + serial + "\n",
		"sdr": "Inlet Temp       | 23 degrees C      | ok\n" +
			"Exhaust Temp     | 31 degrees C      | ok\n" +
			"Fan 1            | 5400 RPM          | ok\n" +
			"PSU 1 Status     | 0x01              | ok\n",
		"lan-print": "Set in Progress         : Set Complete\n" +
			"IP Address Source       : Static Address\n" +
			"IP Address              : " + addrs[0] + "\n" +
			"Subnet Mask             : 255.255.255.0\n" +
			"MAC Address             : " + pl.first(identity.MAC, 1, "02:00:5e:00:00:01") + "\n" +
			"Default Gateway IP      : " + addrs[1] + "\n" +
			"SNMP Community String   : " + pl.value("planted-community", "public") + "\n",
		"mc-info": "Device ID                 : 32\n" +
			"Device Revision           : 1\n" +
			"Firmware Revision         : 1.04\n" +
			"IPMI Version              : 2.0\n" +
			"Manufacturer Name         : Example Maker\n" +
			"Device Available          : yes\n",
		"mc-guid": "System GUID  : " + pl.first(identity.UUID, 1, "12345678-1234-4234-8234-123456789abc") + "\n",
	}
	var sel strings.Builder
	for i, m := range messages {
		minute := i % 60
		date := b.now.Format("01/02/2006")
		fmt.Fprintf(&sel, "%4x | %s | 10:%02d:00 | System Event #0x01 | %s | Asserted\n", i+1, date, minute, m)
	}
	text["sel"] = sel.String()
	return text, nil
}

// knownFields refuses a dump the sanitizer would give a notice for: a field whose name it does not know.
func knownFields(file, text string) error {
	if slices.Contains(ipmi.Tables, file) {
		return nil
	}
	for line := range strings.SplitSeq(text, "\n") {
		if name, _, ok := ipmi.Field(line); ok {
			if _, known := ipmi.Class(name); !known {
				return fmt.Errorf("fixtures: %s holds the field %q, which the sanitizer does not know", file, name)
			}
		}
	}
	return nil
}

// value is v when it is a planted value, else fallback.
func (pl *plan) value(v, fallback string) string {
	for _, pv := range pl.values {
		if pv.value.Value == v {
			return v
		}
	}
	return fallback
}

// buildIPMI writes the IPMI dumps to a new directory out.
func buildIPMI(b *builder, pl *plan, out string) (Manifest, error) {
	text, err := b.ipmiTexts(pl)
	if err != nil {
		return nil, err
	}
	for _, name := range ipmiFiles {
		if err := knownFields(name, text[name]); err != nil {
			return nil, err
		}
		b.own = append(b.own, text[name])
	}
	dir, err := atrest.Open("", out, "fixtures", b.now)
	if err != nil {
		return nil, err
	}
	var strs []held
	for _, name := range ipmiFiles {
		if err = atrest.WriteFile(filepath.Join(dir.Path, name), []byte(text[name])); err != nil {
			return nil, errors.Join(err, os.RemoveAll(dir.Path))
		}
		strs = append(strs, bodyStrings([]byte(text[name]), name)...)
	}
	m, err := pl.manifest(strs, true)
	if err != nil {
		return nil, errors.Join(err, os.RemoveAll(dir.Path))
	}
	return m, nil
}
