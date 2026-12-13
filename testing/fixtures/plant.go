// SPDX-License-Identifier: BSD-3-Clause

package fixtures

import (
	"slices"
	"strconv"
	"strings"

	"github.com/sineferro/tyto/internal/identity"
)

// Plant is a set of fake identifiers to place in a build.
type Plant struct {
	Values []Value
	Edits  []Edit
	// Target, Note and Leaf (a PEM certificate) fill capture.json's target, note and TLS facts. Target is the BMC's
	// authority, which is read over https, or a URL.
	Target, Note, Leaf string
	// Login is the ID of the session the capture logs in as, which the BMC issues one of its own for when it is empty.
	// The directory forms hold the login after the service root's line and the logout last.
	Login string
	// Pass2Changes, when above zero, is the changes the second pass keeps per resource, in place of
	// capture's default.
	Pass2Changes int
	// Exchanges are further requests of the trace's client, sent after its reads and before its logout. Only the
	// local trace form takes them.
	Exchanges []Exchange
}

// Exchange is one request a trace's client sends, written as planted, and the answer it has. The builder adds
// the Host header first, and a Content-Length to each side that has a body.
type Exchange struct {
	Method, Target string // Target is a path, with its query when it has one
	Headers        [][2]string
	Body           string
	Status         int
	RespHeaders    [][2]string
	RespBody       string
}

// Value is one planted value. Each original it replaces becomes it, notation for notation.
type Value struct {
	Class    identity.Class
	Value    string
	Replaces []string
}

// Edit is a Set, an Add or a Header. Edits name the mockup's paths and apply in order.
type Edit interface{ edit() }

// Set replaces the JSON value at Pointer in Path's body with JSON.
type Set struct{ Path, Pointer, JSON string }

// Add inserts the member Member, holding JSON, first in the object at Pointer in Path's body.
type Add struct{ Path, Pointer, Member, JSON string }

// Header gives Path's response headers named Name the values Values.
type Header struct {
	Path, Name string
	Values     []string
}

func (Set) edit()    {}
func (Add) edit()    {}
func (Header) edit() {}

// Manifest lists each planted value and where the build put it.
type Manifest []Entry

// Entry is one planted value: its notations and its positions, in output order.
type Entry struct {
	Class     identity.Class
	Value     string
	Notations []string
	Positions []Position
}

// Position is one string holding a notation. File is relative to the output, empty for a raw
// dump; Line counts from 1 in a line-based file or a raw dump's records; Key marks a member name.
type Position struct {
	File     string
	Line     int
	Pointer  string
	Key      bool
	Notation string
}

// certificate is the default set's self-signed Ed25519 certificate, held as text so that it does
// not move with the Go release that encodes it.
const (
	certificate = `-----BEGIN CERTIFICATE-----
MIHoMIGboAMCAQICAQEwBQYDK2VwMB4xHDAaBgNVBAMTE2JtYy1wbGFudGVkLmV4
YW1wbGUwHhcNMjYwMTAxMDAwMDAwWhcNMzYwMTAxMDAwMDAwWjAeMRwwGgYDVQQD
ExNibWMtcGxhbnRlZC5leGFtcGxlMCowBQYDK2VwAyEAKQO0pG2frBeDtNvjvjRg
G/cGcbO1rshGtz9NvqKpergwBQYDK2VwA0EAUUpsrZSs/IemKnpiRSLR3pnVsRmJ
zqEyH60ZIvUlM0g42QLnUPqHC21MeFXVWsO+V0dADN6l0PYL2tHS2TKJAQ==
-----END CERTIFICATE-----
`
	fingerprint = "96:8E:D1:72:54:89:96:8D:AA:FF:6D:97:01:BA:63:D0:E5:D1:DB:D0:46:B5:B4:72:77:8D:A2:9B:98:DD:65:0C"
)

// object is the JSON object of members, given as pairs of a name and its JSON text.
func object(pairs ...string) string {
	var members []string
	for pair := range slices.Chunk(pairs, 2) {
		members = append(members, strconv.Quote(pair[0])+": "+pair[1])
	}
	return "{" + strings.Join(members, ", ") + "}"
}

// oemPlanted adds the Planted object to the resource's top-level Oem, making the Oem when it has none.
func oemPlanted(path string, hasOem bool, planted string) Edit {
	if hasOem {
		return Add{Path: path, Pointer: "/Oem", Member: "Planted", JSON: planted}
	}
	return Add{Path: path, Member: "Oem", JSON: object("Planted", planted)}
}

// Default is the planted set for public-rackmount1.
func Default() *Plant {
	const (
		system  = "/redfish/v1/Systems/437XR1138R2"
		chassis = "/redfish/v1/Chassis/1U"
		manager = "/redfish/v1/Managers/BMC"
		https   = manager + "/NetworkProtocol/HTTPS/Certificates/1"
		login   = "Login session PLANTEDSESSION01 opened by planted-operator from 203.0.113.17"
		boot    = "PXE IPv4 Netcard NX2 PCI 0000:18:00.0 MAC 02:00:00:A1:B2:C3 Disk S-PLANTED-0002"
		// Its odd spacing and its 2^60+1 are meant to survive.
		fidelity = `{ "Reading":1152921504606846977 ,"MetricValueStale" :  true, "Serial":"S-PLANTED-0003"}`
	)
	q := strconv.Quote
	return &Plant{
		Values: []Value{
			{identity.Serial, "S-PLANTED-0001", []string{"437XR1138R2"}},
			{identity.Serial, "S-PLANTED-0002", nil},
			{identity.Serial, "S-PLANTED-0003", nil},
			{identity.Timestamp, "2026-03-14T15:09:26Z", nil},
			{identity.UUID, "5f1a6c3e-9b2d-4e7f-8a01-c2d3e4f5a6b7", []string{"38947555-7742-3448-3784-823347823834"}},
			{identity.UUID, "0d4c2b1a-7e6f-4a5b-9c8d-1e2f3a4b5c6d", nil},
			{identity.UUID, "9a8b7c6d-5e4f-4a3b-8c2d-1e0f9a8b7c6d", nil},
			{identity.MAC, "02:00:00:A1:B2:C3", []string{"12:44:6A:3B:04:11"}},
			{identity.IP, "203.0.113.17", []string{"192.168.0.10"}},
			{identity.IP, "203.0.113.254", []string{"192.168.0.1"}},
			{identity.IP, "2001:db8:8000::17", []string{"fe80::1ec1:deff:fe6f:1e24"}},
			{identity.Name, "plantedbmc", []string{"web483-bmc"}},
			{identity.Name, "bmc-planted.example", []string{"web483-bmc.dmtf.org"}},
			{identity.Name, "plantedhost", []string{"web483"}},
			{identity.Name, "host-planted.example", []string{"web483.contoso.com"}},
			{identity.Account, "planted-operator", []string{"contoso_employee457"}},
			{identity.Account, "planted-community", nil},
			{identity.Session, "PLANTEDSESSION01", []string{"1234567890ABCDEF"}},
			{identity.Freetext, login, nil},
			{identity.Freetext, boot, nil},
			{identity.Serial, "80000A2B03C4D5E6F7", nil},
			{identity.Serial, "00:01:00:01:2C:3D:4E:5F:02:00:00:A1:B2:C4", nil},
			{identity.Serial, "UExBTlRFRC1MSUNFTlNFLVNJR05BVFVSRQ==", nil},
			{identity.Cert, certificate, nil},
		},
		Edits: []Edit{
			oemPlanted(system, true, object(
				"S-PLANTED-0001", object("@odata.id", q("/redfish/v1/Systems/S-PLANTED-0001")),
				"UefiDevicePath", q("PciRoot(0x0)/Pci(0x1C,0x0)/MAC(02:00:00:a1:b2:c3,0x1)/IPv4(0.0.0.0)"),
				"BootOrder", `["Boot0001", "Boot0003 UEFI PXE IPv4 02-00-00-A1-B2-C3"]`,
				"BootOptionName", q(boot))),
			Set{system, "/Name", q("WebFrontEnd483 S-PLANTED-0001")},
			Set{system, "/Boot/UefiTargetBootSourceOverride", q("PciRoot(0x0)/Pci(0x1C,0x0)/MAC(020000A1B2C3,0x1)")},
			Header{system, "Location", []string{"/redfish/v1/Systems/S-PLANTED-0001"}},
			Header{system, "Link", []string{
				"</redfish/v1/$metadata>; rel=describedby", "</redfish/v1/Systems/S-PLANTED-0001/Bios>; rel=related"}},
			Header{system, "ETag", []string{`"S-PLANTED-0001-1"`}},
			Header{system + "/Certificates/contoso-root", "Location",
				[]string{"/redfish/v1/Systems/S-PLANTED-0001/Certificates/contoso-root"}},
			Header{"/redfish/v1", "Server", []string{"bmcweb/2.14 (build S-PLANTED-0001 on bmc-planted.example)"}},
			Add{system + "/SimpleStorage/1", "/Devices/0", "SerialNumber", q("S-PLANTED-0002")},
			oemPlanted(chassis, false, object(
				"Fidelity", fidelity,
				"ManufacturingDate", q("2026-03-14T15:09:26Z"),
				"ChassisGUID", q("0D4C2B1A-7E6F-4A5B-9C8D-1E2F3A4B5C6D"),
				"LinkGUID", q("9a8b7c6d5e4f4a3b8c2d1e0f9a8b7c6d"),
				"TraySlot", "7",
				"RackTopologyId", q("R12-U07"))),
			oemPlanted(manager, false, object(
				"MACs", `["02:00:00:A1:B2:C3", "02:00:00:a1:b2:c3", "02-00-00-A1-B2-C3", "02-00-00-a1-b2-c3", `+
					`"0200.00A1.B2C3", "0200.00a1.b2c3", "020000A1B2C3", "020000a1b2c3"]`,
				"LicenseSignature", q("UExBTlRFRC1MSUNFTlNFLVNJR05BVFVSRQ=="))),
			oemPlanted(manager+"/EthernetInterfaces/eth0", false,
				object("DHCPv6DUID", q("00:01:00:01:2C:3D:4E:5F:02:00:00:A1:B2:C4"))),
			Set{manager + "/LogServices/Log/Entries/1", "/Message", q(login)},
			Set{system + "/LogServices/Log1/Entries/2", "/Message", q("Request refused: session PLANTEDSESSION01 expired")},
			// The mockup's second account, which holds the planted operator, is listed, so that capture's crawl reads it.
			Set{"/redfish/v1/AccountService/Accounts", "/Members", `[{"@odata.id": "/redfish/v1/AccountService/Accounts/1"}, ` +
				`{"@odata.id": "/redfish/v1/AccountService/Accounts/2"}]`},
			Set{"/redfish/v1/AccountService/Accounts", "/Members@odata.count", "2"},
			Set{manager + "/NetworkProtocol", "/SNMP/CommunityStrings/0/CommunityString", q("planted-community")},
			Set{manager + "/NetworkProtocol", "/SNMP/EngineId/EnterpriseSpecificMethod", q("80000A2B03C4D5E6F7")},
			Set{https, "/CertificateString", q(certificate)},
			Set{https, "/Fingerprint", q(fingerprint)},
			Set{https, "/FingerprintHashAlgorithm", q("TPM_ALG_SHA256")},
			Set{https, "/Subject/CommonName", q("bmc-planted.example")},
			Set{https, "/Issuer/CommonName", q("bmc-planted.example")},
		},
		Target: "bmc-planted.example",
		Note:   "crawl of plantedhost",
		Leaf:   certificate,
	}
}
