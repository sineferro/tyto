// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"encoding/hex"
	"encoding/json"
	"iter"
	"maps"
	"net"
	"slices"
	"strings"

	"github.com/sineferro/roost/identity"
	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/ingest/recorded"
	"github.com/sineferro/tyto/internal/cloudinit"
	"github.com/sineferro/tyto/internal/natural"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/vm"
)

// The bounds of what the host's identity is read through: a body, the storage resources of a system, and the links to
// drives of all of them together. The links are many more than the disks, since an empty bay may be a drive too.
const (
	maxBody  = 1 << 20
	maxLinks = 1024
)

// hostIdentity is the identity of the computer that the node's BMC powers, as its machine and its controllers hold it now: with
// what a client wrote and an operator replaced, and as the capture has it before the node's first life. The chassis is the first
// that the system links. What none shows is empty, not guessed.
func (n *Node) hostIdentity() vm.Identity {
	n.mu.Lock()
	mo, l, t := n.model, n.life, n.tree
	n.mu.Unlock()
	read := func(path string) map[string]any { return objectAt(t, path) }
	if l != nil {
		view := mo.m.View()
		read = func(path string) map[string]any { return objectIn(l.ctl.Body(t.Kept(path), view)) }
	}
	sys := read(mo.made.System())
	id := vm.Identity{Manufacturer: textOf(sys, "Manufacturer"), Product: textOf(sys, "Model"),
		Serial: textOf(sys, "SerialNumber"), UUID: textOf(sys, "UUID"), SKU: textOf(sys, "SKU")}
	if at := firstLink(sys["Links"], "Chassis"); at != "" {
		chassis := read(at)
		id.ChassisManufacturer, id.ChassisSerial, id.ChassisAsset = textOf(chassis, "Manufacturer"),
			textOf(chassis, "SerialNumber"), textOf(chassis, "AssetTag")
	}
	return id
}

// guestIdentity is what the guest's firmware tells: the identity of the computer, with the tag by which cloud-init knows a
// machine that has a setup where this one has, whatever a client wrote.
func (n *Node) guestIdentity() vm.Identity {
	id := n.hostIdentity()
	if n.setup != nil {
		id.ChassisAsset = cloudinit.AssetTag
	}
	return id
}

// hostCards are the network cards of the system at path as the node serves them: its EthernetInterfaces in the order of the
// collection, each with its Id and its MACAddress, or else its PermanentMACAddress. An interface that is absent, or has no
// unicast address, or one that an earlier has, is left out. A machine that shows none has one card, whose address is the
// default's plus the node's number, so that two nodes on one segment never share one.
func hostCards(t *recorded.Tree, system string, index int) []vm.Card {
	var cards []vm.Card
	seen := map[[6]byte]bool{}
	for at, nic := range interfacesOf(t, system) {
		if mac, ok := addressOf(nic); ok && stateOf(nic) != "Absent" && !seen[mac] {
			seen[mac] = true
			cards = append(cards, vm.Card{ID: idOf(nic, at), MAC: mac})
		}
	}
	if len(cards) == 0 {
		return []vm.Card{{MAC: [6]byte{0x52, 0x54, 0, 0x12, 0x34, 0x55 + byte(index)}}} //nolint:gosec // at most 64
	}
	return cards
}

// interfacesOf are the EthernetInterfaces of the system at path that the tree holds, by their paths, in the collection's order.
func interfacesOf(t *recorded.Tree, system string) iter.Seq2[string, map[string]any] {
	return func(yield func(string, map[string]any) bool) {
		members, _ := objectAt(t, linkOf(objectAt(t, system)["EthernetInterfaces"]))["Members"].([]any)
		for _, m := range members[:min(len(members), maxLinks)] {
			at := linkOf(m)
			if nic := objectAt(t, at); nic != nil && !yield(at, nic) {
				return
			}
		}
	}
}

// cardAddress is the address that the interface that card is of shows now, where the machine holds one that it shows: that of
// the part that is in the machine.
func (n *Node) cardAddress(card string) (mac [6]byte, ok bool) {
	mo, t := n.modelNow(), n.treeNow()
	for at, nic := range interfacesOf(t, mo.made.System()) {
		if idOf(nic, at) != card {
			continue
		}
		bound := n.layHeld(at, nic)
		mac, ok = addressOf(nic)
		return mac, ok && bound
	}
	return mac, false
}

// layHeld writes the addresses that the machine holds of the interface at path into nic, its body, and says whether it holds one.
func (n *Node) layHeld(path string, nic map[string]any) (any bool) {
	mo := n.modelNow()
	path = n.treeNow().Kept(path)
	for _, b := range mo.made.Unbound(path) {
		member := strings.TrimPrefix(b.Pointer, "/")
		if v, held := mo.m.View().Value(b.Key); held && slices.Contains(addressMembers, member) {
			nic[member], any = v.Text, true
		}
	}
	for _, r := range mo.made.Binding.Rows {
		member := strings.TrimPrefix(r.Pointer, "/")
		if r.Path != path || !slices.Contains(addressMembers, member) {
			continue
		}
		k, _ := r.Source.Key()
		if v, held := mo.m.View().Value(k); held {
			nic[member], any = v.Text, true
		}
	}
	return any
}

// partIdentity is what the part is known by now, as the machine holds the numbers of it by that name, and not those of a part
// that it carries or that carries it. A number is left out where the machine holds none, or cannot read it now, or holds a text
// that is no number of its kind. Of several ports they are the first's, from which a card's others follow.
func (n *Node) partIdentity(part string) vm.PartIdentity {
	mo := n.modelNow()
	_, held := mo.m.State()
	texts := map[statekey.NumberKind]string{}
	ports := map[statekey.NumberKind]map[string]string{statekey.MACKind: {}, statekey.PortGUIDKind: {}}
	for _, c := range held {
		of, kind, port := c.Key.Identity()
		if of != part || !mo.m.MayHold(c.Key) { // one that the level does not know is shown nowhere
			continue
		}
		text := ""
		if c.Value.Validity == machine.Valid {
			text = strings.Trim(c.Value.Text, " ") // as a restored one may be padded
		}
		if port != "" {
			ports[kind][port] = text
		} else {
			texts[kind] = text
		}
	}
	macs, guids := ports[statekey.MACKind], ports[statekey.PortGUIDKind]
	port := first(macs)
	id := vm.PartIdentity{Serial: texts[statekey.SerialKind], PartNumber: texts[statekey.PartNumberKind],
		NodeGUID: octets(texts[statekey.NodeGUIDKind], identity.GUIDDigits).String()}
	if mac := octets(macs[port], identity.MACDigits); len(mac) == 6 && vm.ValidMAC([6]byte(mac)) {
		id.MAC = mac.String()
	}
	if _, both := guids[port]; !both {
		port = first(guids)
	}
	id.GUID = octets(guids[port], identity.GUIDDigits).String()
	return id
}

// first is the port of texts whose name comes first, "" for none.
func first(texts map[string]string) string {
	if len(texts) == 0 {
		return ""
	}
	return slices.MinFunc(slices.Collect(maps.Keys(texts)), natural.Compare)
}

// octets are those of the one number of so many digits in text, none where it has none.
func octets(text string, digits int) net.HardwareAddr {
	_, number, _ := identity.In(text, digits)
	b, _ := hex.DecodeString(identity.Digits(number))
	return b
}

// addressMembers are where an interface shows an address, the one that it has now first.
var addressMembers = []string{"MACAddress", "PermanentMACAddress"}

// addressOf is the unicast address of the network interface nic: its MACAddress, or else its PermanentMACAddress.
func addressOf(nic map[string]any) (mac [6]byte, ok bool) {
	for _, key := range addressMembers {
		_, number, _ := identity.In(textOf(nic, key), identity.MACDigits)
		hw, err := hex.DecodeString(identity.Digits(number))
		if err == nil && len(hw) == len(mac) && vm.ValidMAC([6]byte(hw)) {
			return [6]byte(hw), true
		}
	}
	return mac, false
}

// Where a boot option's device is told by its path: the names of its nodes.
var (
	diskNodes = []string{"nvme", "sata", "ata", "scsi", "sas", "sasex", "ufs", "emmc"}
	aliases   = map[string]vm.Device{"Hdd": vm.DeviceDisk, "Pxe": vm.DeviceNetwork, "UefiHttp": vm.DeviceHTTP,
		"Cd": vm.DeviceCD, "UsbCd": vm.DeviceCD, "Usb": vm.DeviceUSB}
)

// hostOptions is the boot options of the system at path as the node serves them, in the order of the collection's members, with
// the device of the VM each stands for: by the nodes of its UEFI device path, or where those say none, by its alias, and never
// by its display name. The order is the one that the system shows; a system that shows none as a list has no options either.
func hostOptions(t *recorded.Tree, system string) (out []vm.BootOption, order []string) {
	boot, _ := objectAt(t, system)["Boot"].(map[string]any)
	shown, listed := boot["BootOrder"].([]any)
	if !listed {
		return nil, nil
	}
	for _, e := range shown[:min(len(shown), maxLinks)] {
		if ref, _ := e.(string); ref != "" && !slices.Contains(order, ref) {
			order = append(order, ref)
		}
	}
	members, _ := objectAt(t, linkOf(boot["BootOptions"]))["Members"].([]any)
	for _, m := range members[:min(len(members), maxLinks)] {
		o := objectAt(t, linkOf(m))
		ref := textOf(o, "BootOptionReference")
		if ref == "" {
			continue
		}
		d := deviceOf(textOf(o, "UefiDevicePath"))
		if d == "" {
			d = aliases[textOf(o, "Alias")]
		}
		out = append(out, vm.BootOption{Reference: ref, Device: d})
	}
	return out, order
}

// deviceOf is the device that the nodes of a UEFI device path name, "" for none.
func deviceOf(path string) vm.Device {
	var names []string
	for _, node := range strings.Split(path, "/") {
		name, _, _ := strings.Cut(node, "(")
		names = append(names, strings.ToLower(name))
	}
	has := func(n string) bool { return slices.Contains(names, n) }
	switch {
	case has("mac") && has("ipv6"):
		return ""
	case has("mac") && has("uri"):
		return vm.DeviceHTTP
	case has("mac"):
		return vm.DeviceNetwork
	case slices.ContainsFunc(diskNodes, has):
		return vm.DeviceDisk
	case has("cdrom"):
		return vm.DeviceCD
	case has("usb"):
		return vm.DeviceUSB
	}
	return ""
}

// hostDrives are the serials of the drives of the system at path as the node serves it: those of its storage resources, in the
// order of the links, that the tree holds and whose slot is not empty. A SimpleStorage is not read: it lists devices inline and
// has no resource for a drive, so it has no serial of a drive's. At most vm.MaxDisks+1 are returned, one more than the VM holds,
// so that it may refuse. bays is whether any drive is listed, though all may be absent. A storage that links more than maxLinks
// is ErrStorage: to leave the rest out would be to lose disks unsaid.
func hostDrives(t *recorded.Tree, system string) (serials []string, bays bool, _ error) {
	seen := map[string]bool{}
	members, _ := objectAt(t, linkOf(objectAt(t, system)["Storage"]))["Members"].([]any)
	if len(members) > maxLinks {
		return nil, false, ErrStorage
	}
	left := maxLinks
	for _, member := range members {
		drives, _ := objectAt(t, linkOf(member))["Drives"].([]any)
		if left -= len(drives); left < 0 {
			return nil, false, ErrStorage
		}
		for _, d := range drives {
			bays = true
			path := linkOf(d)
			drive := objectAt(t, path)
			if drive == nil || seen[path] || stateOf(drive) == "Absent" {
				continue
			}
			seen[path] = true
			if serials = append(serials, textOf(drive, "SerialNumber")); len(serials) > vm.MaxDisks {
				return serials, bays, nil
			}
		}
	}
	return serials, bays, nil
}

// objectAt is the JSON object the tree holds at path, nil for none.
func objectAt(t *recorded.Tree, path string) map[string]any {
	if path == "" {
		return nil
	}
	r, ok := t.Store().Resource(t.Kept(path))
	if !ok || r.Status/100 != 2 {
		return nil
	}
	return objectIn(r.Body)
}

// objectIn is the JSON object that body is, nil for none.
func objectIn(body []byte) map[string]any {
	var o map[string]any
	if len(body) > maxBody || json.Unmarshal(body, &o) != nil {
		return nil
	}
	return o
}

// textOf is the string at key, empty where there is none.
func textOf(o map[string]any, key string) string {
	s, _ := o[key].(string)
	return s
}

func stateOf(drive map[string]any) string {
	status, _ := drive["Status"].(map[string]any)
	return textOf(status, "State")
}

// linkOf is the address a reference holds, empty for none.
func linkOf(v any) string {
	o, _ := v.(map[string]any)
	return textOf(o, "@odata.id")
}

// firstLink is the first reference the array under key of the object v holds.
func firstLink(v any, key string) string {
	o, _ := v.(map[string]any)
	a, _ := o[key].([]any)
	for _, x := range a {
		if p := linkOf(x); p != "" {
			return p
		}
	}
	return ""
}
