// SPDX-License-Identifier: BSD-3-Clause

package sanitize

import (
	"crypto/sha256"
	"encoding/hex"
	"maps"
	"net/netip"
	"regexp"
	"strings"

	"github.com/sineferro/tyto/internal/identity"
	"github.com/sineferro/tyto/internal/rules"
	"github.com/sineferro/tyto/internal/scan"
)

var (
	dotted      = regexp.MustCompile(`[0-9]+(\.[0-9]+)+`)
	versionTail = regexp.MustCompile(`[0-9]+\.[0-9]+\.[0-9]+\.[0-9]+$`)
)

// guards are what a tree holds that makes a shape no identifier: the dotted tokens of its version values and of its
// registries' version tails, and the registries a registry file links.
type guards struct {
	versions map[string]bool
	linked   map[string]bool
}

func newGuards() *guards { return &guards{versions: map[string]bool{}, linked: map[string]bool{}} }

// body adds what one JSON body gives the guards.
func (g *guards) body(data []byte) {
	typ, _ := rules.TypeOf(data)
	_ = eachJSONString(data, g.leaf(typ, data))
}

// leaf is what the strings of a JSON body of the resource type typ give the guards.
func (g *guards) leaf(typ string, data []byte) func(rules.Leaf) error {
	registry := typ == "AttributeRegistry" || typ == "MessageRegistry"
	return func(s rules.Leaf) error {
		if s.Name || s.Number || len(s.Names) == 0 {
			return nil
		}
		v := rules.Unquote(data[s.Start:s.End])
		last := s.Names[len(s.Names)-1]
		if strings.HasSuffix(last, "Version") {
			for _, t := range dotted.FindAllString(v, -1) {
				g.versions[t] = true
			}
		}
		if registry && len(s.Names) == 1 && (last == "Id" || last == "RegistryVersion") {
			if m := versionTail.FindString(v); m != "" {
				g.versions[m] = true
			}
		}
		if typ == "MessageRegistryFile" && len(s.Names) == 3 && s.Names[0] == "Location" && last == "Uri" {
			g.linked[normalLink(v)] = true
		}
		return nil
	}
}

// merge adds what another tree's guards hold.
func (g *guards) merge(o *guards) {
	maps.Copy(g.versions, o.versions)
	maps.Copy(g.linked, o.linked)
}

// normalLink is a link without its fragment and its trailing slashes.
func normalLink(u string) string {
	u, _, _ = strings.Cut(u, "#")
	return strings.TrimRight(u, "/")
}

// skip says whether a match the scan makes in v is no identifier: a version, a vendor's constant GUID, which is the
// first argument of its node, or an address in a public namespace.
func (g *guards) skip(v string, m scan.Found) bool {
	switch m.Matcher {
	case scan.IPv4:
		return g.versions[m.Text]
	case scan.UUID:
		pre := v[:m.At]
		for _, node := range []string{"VenHw(", "VenMedia(", "VenMsg("} {
			if rest, ok := strings.CutSuffix(pre, node); ok {
				return rest == "" || !alnum(rest[len(rest)-1])
			}
		}
		return false
	case scan.Email:
		domain := m.Text[strings.LastIndexByte(m.Text, '@')+1:]
		return rules.PublicNamespace(domain) || unitName(v, m.Text) || nodeName(v, m)
	}
	return false
}

// unitTypes are the suffixes of systemd's unit names, which an instance after an @ reads as an e-mail domain.
var unitTypes = map[string]bool{"automount": true, "device": true, "mount": true, "path": true, "scope": true,
	"service": true, "slice": true, "socket": true, "swap": true, "target": true, "timer": true}

// unitContext finds what makes a text a systemd journal line: the manager's name or a verb it logs units with.
var unitContext = regexp.MustCompile(`(?i)\bsystemd\b|\b(Started|Starting|Stopped|Stopping|Deactivated|Finished|` +
	`Reloaded|Reloading|Mounted|Unmounted|Listening on|Reached target|Created slice|Removed slice|Failed to start)\b`)

// unitName says whether an e-mail-shaped text is a systemd unit, name@instance.type, in a journal line: the
// instance holds no dot and the type is a unit's.
func unitName(v, address string) bool {
	_, domain, _ := strings.Cut(address, "@")
	instance, typ, ok := strings.Cut(domain, ".")
	return ok && instance != "" && !strings.Contains(typ, ".") && unitTypes[strings.ToLower(typ)] &&
		unitContext.MatchString(v)
}

// busLabels are the buses a device-tree node's unit address names.
var busLabels = map[string]bool{"ahb": true, "apb": true, "axi": true, "gpio": true, "i2c": true, "i3c": true,
	"mdio": true, "mmc": true, "pci": true, "pcie": true, "spi": true, "uart": true, "usb": true}

// nodeName says whether an e-mail-shaped text is a device-tree node, name@address.bus: an address of exactly eight
// hex digits, and a bus a device tree names or a device-tree path before the node.
func nodeName(v string, m scan.Found) bool {
	_, domain, _ := strings.Cut(m.Text, "@")
	addr, bus, ok := strings.Cut(strings.ToLower(domain), ".")
	if !ok || strings.Contains(bus, ".") || len(addr) != 8 || strings.Trim(addr, "0123456789abcdef") != "" {
		return false
	}
	return busLabels[bus] || treePath(v[:m.At])
}

// treePath says whether before ends in a device-tree path, one whose nodes include a bus or a node with a unit
// address: a path alone, as a file's, is none.
func treePath(before string) bool {
	if !strings.HasSuffix(before, "/") {
		return false
	}
	path := before[strings.LastIndexAny(before, " \t\n\"'(,;=")+1:]
	for seg := range strings.SplitSeq(path, "/") {
		name, _, unit := strings.Cut(strings.ToLower(seg), "@")
		if unit || busLabels[name] {
			return true
		}
	}
	return false
}

// versionQuad says whether a dotted quad in a registry or schema's text is a version: an octet padded with a zero,
// or "version" earlier in its sentence.
func versionQuad(v string, m scan.Found) bool {
	if m.Matcher != scan.IPv4 {
		return false
	}
	for o := range strings.SplitSeq(m.Text, ".") {
		if len(o) > 1 && o[0] == '0' {
			return true
		}
	}
	start := 0
	for _, end := range []string{". ", "! ", "? ", "\n"} {
		if i := strings.LastIndex(v[:m.At], end); i >= 0 {
			start = max(start, i+len(end))
		}
	}
	return versionWord.MatchString(v[start:m.At])
}

var versionWord = regexp.MustCompile(`(?i)\bversion\b`)

// staticNames are the members of registries and schemas whose text is prose a vendor wrote, examples included.
var staticNames = map[string]bool{"Message": true, "Description": true, "Resolution": true, "HelpText": true,
	"DefaultValue": true, "LongDescription": true, "description": true, "longDescription": true}

// staticText says whether a path in a registry or schema is a member of prose, or a value of its enum descriptions.
func staticText(path []string, index []bool) bool {
	n := len(path)
	if n == 0 || n <= len(index) && index[n-1] {
		return false
	}
	return staticNames[path[n-1]] || n > 1 && (path[n-2] == "enumDescriptions" || path[n-2] == "enumLongDescriptions")
}

// shapeKey is how a shape is told apart from another written otherwise: its matcher and its digits or text.
func shapeKey(m scan.Found) string {
	switch m.Matcher {
	case scan.MAC, scan.UUID, scan.Hex:
		return m.Matcher + ":" + identity.Hex(m.Text)
	case scan.IPv4, scan.IPv6:
		text := m.Text
		if plain, ok := identity.Unpad(text); ok {
			text = plain
		}
		if a, err := netip.ParseAddr(text); err == nil {
			return "addr:" + a.Unmap().String()
		}
	}
	return m.Matcher + ":" + strings.ToLower(m.Text)
}

// pinned says whether a document's bytes are a known public document's.
func pinned(data []byte) bool {
	sum := sha256.Sum256(data)
	s := hex.EncodeToString(sum[:])
	if rules.PublicDocument(s) {
		return true
	}
	for _, p := range extraPinned() {
		if p == s {
			return true
		}
	}
	return false
}
