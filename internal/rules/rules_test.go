// SPDX-License-Identifier: BSD-3-Clause

package rules_test

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/tyto/internal/identity"
	"github.com/sineferro/tyto/internal/identity/facts"
	"github.com/sineferro/tyto/internal/rules"
)

// fileHead is the header of a rule file at its one version.
const fileHead = "apiVersion: tyto/v1\nkind: SanitizerRules\nrevision: 1\n"

// vendorFile is a vendor rule file as a test writes one: vendor files ship with the leak classes.
const vendorFile = fileHead + `properties:
  - {property: BoardSN, action: replace, class: serial}
  - {property: BoardTag, suffix: true, action: replace, class: serial}
  - {property: TrayCode, type: Chassis, action: replace, class: serial, prefix: "TC-"}
  - {property: SiteDomain, action: replace, class: name, domain: true}
  - {property: BoardKey, action: replace, class: secret}
  - {property: BoardFirmware, action: keep}
placeholders: ["Unknown Board"]
`

// shipped parses text as a rule file the binary ships, named name.
func shipped(t testing.TB, name, text string) rules.File {
	t.Helper()
	f, err := rules.Parse(name, []byte(text), rules.Bundled)
	if err != nil {
		t.Fatalf("rule file %s: %v", name, err)
	}
	return f
}

// setOf is the set of the files, which must combine.
func setOf(t testing.TB, files ...rules.File) *rules.Set {
	t.Helper()
	s, err := rules.New(files...)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return s
}

const oemBody = `{"@odata.type": "#Chassis.v1_29_0.Chassis", "SerialNumber": "ABC12345",
  "Oem": {"Vendor": {"BoardSN": "BRD-0042-XY", "boardsn": "BRD-0043-XY", "TrayCode": "TC-9911",
    "SiteDomain": "site.example", "BoardKey": "k3y-planted", "BoardFirmware": "10.4.2.17",
    "Nested": [{"BoardSN": "BRD-0044-XY"}], "MainBoardTag": "MBT-7781", "BoardSNExtra": "BRD-0045-XY"}}}`

// baseBody holds what base classes by suffix, and the standard non-identifiers it keeps.
const baseBody = `{"@odata.type": "#Chassis.v1_29_0.Chassis", "Oem": {"Vendor": {
  "ChassisGUID": "0D4C2B1A-7E6F-4A5B-9C8D-1E2F3A4B5C6D", "LinkUUID": "9a8b7c6d5e4f4a3b8c2d1e0f9a8b7c6d",
  "DHCPv6DUID": "00:01:00:01:2C:3D:4E:5F:02:00:00:A1:B2:C4", "LicenseSignature": "UExBTlRFRC1MSUNFTlNFLVNJR05BVFVSRQ==",
  "GUIDCount": "ABCD1234", "BiosVersion": "99.99.17.00.7D", "UefiSignatureOwner": "28d5e212-165b-4ca0-909b-c86b9cee0112",
  "SoftwareId": "1624A9DF-5E13-47FC-874A-DF3AFF143089",
  "SignatureString": "80B4D96931BF0D02FD91A61E19D14F1DA452E66DB2408CA8604D411F92659F0A"}}}`

func loaded(t *testing.T, vendor bool) *rules.Set {
	t.Helper()
	base, err := rules.Embedded("base")
	if err != nil {
		t.Fatalf("the base rule file: %v", err)
	}
	if !vendor {
		return setOf(t, base)
	}
	return setOf(t, base, shipped(t, "testvendor", vendorFile))
}

func collected(t *testing.T, s *rules.Set, body string) []identity.Original {
	t.Helper()
	got, err := s.Collect([]byte(body))
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	return got
}

func TestRules(t *testing.T) {
	t.Run("T-SAN-007", func(t *testing.T) {
		t.Run("a vendor file classes OEM properties at any depth, by name or suffix, in document order", func(t *testing.T) {
			want := []identity.Original{
				{Class: identity.Serial, Value: "ABC12345"},
				{Class: identity.Serial, Value: "BRD-0042-XY"},
				{Class: identity.Serial, Value: "BRD-0043-XY"},
				{Class: identity.Serial, Value: "TC-9911", Prefix: "TC-"},
				{Class: identity.Name, Value: "site.example", Domain: true},
				{Class: identity.Secret, Value: "k3y-planted"},
				{Class: identity.Serial, Value: "BRD-0044-XY"},
				{Class: identity.Serial, Value: "MBT-7781"},
			}
			if got := collected(t, loaded(t, true), oemBody); !slices.Equal(got, want) {
				t.Errorf("with the vendor file: %+v; want %+v", got, want)
			}
		})
		t.Run("without the vendor file its properties are not collected", func(t *testing.T) {
			want := []identity.Original{{Class: identity.Serial, Value: "ABC12345"}}
			if got := collected(t, loaded(t, false), oemBody); !slices.Equal(got, want) {
				t.Errorf("base alone: %+v; want %+v", got, want)
			}
		})
		t.Run("base classes GUID, UUID, DUID and Signature suffixes, and keeps the standard non-identifiers", func(t *testing.T) {
			want := []identity.Original{
				{Class: identity.UUID, Value: "0D4C2B1A-7E6F-4A5B-9C8D-1E2F3A4B5C6D"},
				{Class: identity.UUID, Value: "9a8b7c6d5e4f4a3b8c2d1e0f9a8b7c6d"},
				{Class: identity.Serial, Value: "00:01:00:01:2C:3D:4E:5F:02:00:00:A1:B2:C4"},
				{Class: identity.Serial, Value: "UExBTlRFRC1MSUNFTlNFLVNJR05BVFVSRQ=="},
			}
			if got := collected(t, loaded(t, false), baseBody); !slices.Equal(got, want) {
				t.Errorf("base alone: %+v; want %+v", got, want)
			}
		})
		t.Run("a secret property holding nothing collects nothing", func(t *testing.T) {
			body := `{"@odata.type": "#Chassis.v1_29_0.Chassis", "Oem": {"Vendor": {"BoardKey": ""}}}`
			if got := collected(t, loaded(t, true), body); len(got) != 0 {
				t.Errorf("collected %+v from an empty secret", got)
			}
		})
		t.Run("a vendor rule never lowers an identifier to keep", func(t *testing.T) {
			lower := shipped(t, "lowering", fileHead+"properties:\n  - {property: SerialNumber, action: keep}\n")
			base, err := rules.Embedded("base")
			if err != nil {
				t.Fatal(err)
			}
			want := []identity.Original{{Class: identity.Serial, Value: "ABC12345"}}
			body := `{"@odata.type": "#Chassis.v1_29_0.Chassis", "SerialNumber": "ABC12345"}`
			if got := collected(t, setOf(t, base, lower), body); !slices.Equal(got, want) {
				t.Errorf("with SerialNumber marked keep: %+v; want %+v", got, want)
			}
		})
		t.Run("repeated and escaped member names are still classed", func(t *testing.T) {
			body := `{"@odata.type": "#Chassis.v1_29_0.Chassis", "SerialNumber": "DUP-11111", "SerialNumber": "DUP-22222",` +
				` "\u0053erialNumber": "ESC-33333"}`
			want := []identity.Original{{Class: identity.Serial, Value: "DUP-11111"},
				{Class: identity.Serial, Value: "DUP-22222"}, {Class: identity.Serial, Value: "ESC-33333"}}
			if got := collected(t, loaded(t, false), body); !slices.Equal(got, want) {
				t.Errorf("%+v; want %+v", got, want)
			}
		})
		t.Run("an exact rule beats a suffix rule of its own file", func(t *testing.T) {
			v := shipped(t, "precedence", fileHead+`properties:
  - {property: CustomSerial, action: replace, class: name}
  - {property: CustomSerial, suffix: true, action: replace, class: serial}
`)
			base, err := rules.Embedded("base")
			if err != nil {
				t.Fatal(err)
			}
			body := `{"@odata.type": "#Chassis.v1_29_0.Chassis", "CustomSerial": "custom.host.example",` +
				` "XCustomSerial": "SN-44551"}`
			want := []identity.Original{{Class: identity.Name, Value: "custom.host.example"},
				{Class: identity.Serial, Value: "SN-44551"}}
			if got := collected(t, setOf(t, base, v), body); !slices.Equal(got, want) {
				t.Errorf("%+v; want %+v", got, want)
			}
		})
		t.Run("identifiers under a classed object, addresses under a name rule, and short addresses", func(t *testing.T) {
			body := `{"@odata.type": "#Chassis.v1_29_0.Chassis", "Oem": {"Vendor": {"BoardSN": {"SerialNumber": "NEST-5555"}}},` +
				` "AlternativeNames": ["alt.planted.example", "203.0.113.60"], "Address": "::2"}`
			want := []identity.Original{{Class: identity.Serial, Value: "NEST-5555"},
				{Class: identity.Name, Value: "alt.planted.example"}, {Class: identity.IP, Value: "203.0.113.60"},
				{Class: identity.IP, Value: "::2"}}
			if got := collected(t, loaded(t, true), body); !slices.Equal(got, want) {
				t.Errorf("%+v; want %+v", got, want)
			}
		})
		t.Run("neither its class nor a name is a serial; a name under an address rule is a name", func(t *testing.T) {
			body := `{"@odata.type": "#Chassis.v1_29_0.Chassis", "Members": [{"Address": "10.0.0.300"},` +
				` {"Address": "2001:db8:8000::17/129"}, {"Address": "10.0.0.1/33"}, {"Address": "10.0.0.1/32"},` +
				` {"MACAddress": "02:00:00:A1:B2"}, {"UUID": "1234-5678-9abc"}, {"NameServers": ["names.planted.example"]}]}`
			want := []identity.Original{{Class: identity.Serial, Value: "10.0.0.300"},
				{Class: identity.Serial, Value: "2001:db8:8000::17/129"}, {Class: identity.Serial, Value: "10.0.0.1/33"},
				{Class: identity.IP, Value: "10.0.0.1/32"}, {Class: identity.Serial, Value: "02:00:00:A1:B2"},
				{Class: identity.Serial, Value: "1234-5678-9abc"}, {Class: identity.Name, Value: "names.planted.example"}}
			if got := collected(t, loaded(t, false), body); !slices.Equal(got, want) {
				t.Errorf("%+v; want %+v", got, want)
			}
		})
		t.Run("a rule with a type applies only in resources of that type", func(t *testing.T) {
			manager := `{"@odata.type": "#Manager.v1_25_0.Manager", "Oem": {"Vendor": {"BoardSN": "BRD-0042-XY",` +
				` "TrayCode": "TC-9911"}}}`
			want := []identity.Original{{Class: identity.Serial, Value: "BRD-0042-XY"}}
			if got := collected(t, loaded(t, true), manager); !slices.Equal(got, want) {
				t.Errorf("in a Manager: %+v; want %+v", got, want)
			}
		})
		t.Run("placeholders and values under the floor are kept, not collected", func(t *testing.T) {
			body := `{"@odata.type": "#Chassis.v1_29_0.Chassis", "Members": [{"SerialNumber": "Not Specified"},` +
				` {"SerialNumber": "A-1-B"}, {"SerialNumber": "A-1-B2"}, {"SerialNumber": "N/A-77812"},` +
				` {"MACAddress": "00:00:00:00:00:00"},` +
				` {"MACAddress": "ff:ff:ff:ff:ff:ff"}, {"UUID": "00000000-0000-0000-0000-000000000000"},` +
				` {"UUID": "FFFFFFFF-FFFF-FFFF-FFFF-FFFFFFFFFFFF"}, {"MACAddress": "02:00:00:A1:B2:C3"},` +
				` {"Oem": {"Vendor": {"BoardSN": "UNKNOWN BOARD"}}}, {"UserName": "Administrator"}]}`
			want := []identity.Original{{Class: identity.Serial, Value: "A-1-B2"},
				{Class: identity.Serial, Value: "N/A-77812"}, {Class: identity.MAC, Value: "02:00:00:A1:B2:C3"}}
			if got := collected(t, loaded(t, true), body); !slices.Equal(got, want) {
				t.Errorf("%+v; want %+v", got, want)
			}
		})
		t.Run("an unknown embedded name is refused", func(t *testing.T) {
			for _, name := range []string{"nosuchvendor", "", "Base", "-base", "has space"} {
				if _, err := rules.Embedded(name); err == nil {
					t.Errorf("the rule file %q was found", name)
				}
			}
		})
		t.Run("a rule file's credential headers join the set; base adds none", func(t *testing.T) {
			if got := loaded(t, true).CredentialHeaders(); len(got) != 0 {
				t.Errorf("base and the vendor file add %q", got)
			}
			base, err := rules.Embedded("base")
			if err != nil {
				t.Fatal(err)
			}
			extra := shipped(t, "v", fileHead+"properties: []\ncredentialHeaders: [X-Test-Ticket]\n")
			if got := setOf(t, base, extra).CredentialHeaders(); !slices.Equal(got, []string{"X-Test-Ticket"}) {
				t.Errorf("with the test file: %q", got)
			}
		})
		baseIdentifiers(t)
		baseCredentials(t)
	})
}

// baseCredentials holds that base takes a credential by the end of its name, a vendor's attributes and dotted names
// among them, and the standard secrets whose names end otherwise; and that a flag, a length, an enum value and an
// action whose names only hold such a word are left alone.
func baseCredentials(t *testing.T) {
	t.Run("base classes credential names by their ending and the standard secret names", func(t *testing.T) {
		body := `{"@odata.type": "#Bios.v1_2_0.Bios", "Attributes": {"AdminPassword": "pw-planted-1",
  "DiskPassphrase": "pp-planted-2", "SnmpCommunity": "cm-planted-3", "ApiToken": "tk-planted-4",
  "OAuthSecret": "sc-planted-5", "SnmpAuthKey": "ak-planted-6", "SnmpPrivKey": "pk-planted-7",
  "Users.2.LoginPassword": "pw-planted-8", "BootPassword2": "pw-planted-9"},
  "SNMP": {"TrapCommunity": "tc-planted-10"}, "OAuth2": {"ClientSecret": "cs-planted-11", "SecretKey": "sk-planted-12"},
  "HTTPHeaders": [{"X-Auth-Token": "hh-planted-13"}],
  "Payload": {"HttpHeaders": ["X-Auth-Token: hh-planted-14"], "HttpOperation": "POST", "TargetUri": "/redfish/v1/Rv"}}`
		got := classesOf(t, loaded(t, false), body)
		want := []string{"pw-planted-1", "pp-planted-2", "cm-planted-3", "tk-planted-4", "sc-planted-5", "ak-planted-6",
			"pk-planted-7", "pw-planted-8", "pw-planted-9", "tc-planted-10", "cs-planted-11", "sk-planted-12",
			"hh-planted-13", "X-Auth-Token: hh-planted-14"}
		for _, v := range want {
			if got[v] != identity.Secret {
				t.Errorf("%q: class %q, want secret", v, got[v])
			}
		}
		if len(got) != len(want) {
			t.Errorf("collected %v, want the %d secrets alone", got, len(want))
		}
	})
	t.Run("a flag, a length, an enum and an action whose names hold such a word are not collected", func(t *testing.T) {
		body := `{"@odata.type": "#ComputerSystem.v1_22_0.ComputerSystem", "PasswordSet": true, "TokenExpiry": 3600,
  "MinPasswordLength": 8, "SupportsOneTimePassword": true, "PassphraseState": "Unlocked",
  "AuthenticationType": "UsernameAndPassword", "SecretKeySet": false,
  "CommunityStrings": [{"Name": "Read-only community", "AccessMode": "Limited"}],
  "Actions": {"#ComputerSystem.GraphicalConsoleSetPassword": {"target": "/redfish/v1/Systems/1/Actions/Rv"}}}`
		if got := collected(t, loaded(t, false), body); len(got) != 0 {
			t.Errorf("collected %+v", got)
		}
	})
	t.Run("base classes the standard keys and header sets whose names end otherwise", func(t *testing.T) {
		for body, want := range map[string][]string{
			`{"@odata.type": "#Connection.v1_4_0.Connection", "ConnectionKeys": {"GenZ": {"AccessKey": "gk-planted-1",
  "RKeyReadOnlyKey": "gk-planted-2", "RKeyReadWriteKey": "gk-planted-3"}}}`: {"gk-planted-1", "gk-planted-2", "gk-planted-3"},
			`{"@odata.type": "#Endpoint.v1_8_0.Endpoint", "ConnectedEntities": [{"GenZ": {"AccessKey": "ek-planted-1",
  "RegionKey": "ek-planted-2"}}]}`: {"ek-planted-1", "ek-planted-2"},
			`{"@odata.type": "#CertificateEnrollment.v1_0_0.CertificateEnrollment", "ACME": {"EABKey": "ea-planted-1"}}`: {
				"ea-planted-1"},
			`{"@odata.type": "#OutboundConnection.v1_0_0.OutboundConnection", "PreUpgradeHTTPHeaders":
  {"Authorization": "Bearer pu-planted-1"}}`: {"Bearer pu-planted-1"},
			`{"@odata.type": "#Policy.v1_0_0.Policy", "PolicyReactions": [{"HTTPOperation": {"Headers":
  {"Authorization": "Bearer ph-planted-1"}}}]}`: {"Bearer ph-planted-1"},
		} {
			got := classesOf(t, loaded(t, false), body)
			for _, v := range want {
				if got[v] != identity.Secret {
					t.Errorf("%q: class %q, want secret", v, got[v])
				}
			}
			if len(got) != len(want) {
				t.Errorf("collected %v, want the %d secrets alone", got, len(want))
			}
		}
	})
	t.Run("headers outside a policy are not taken for its header set", func(t *testing.T) {
		body := `{"@odata.type": "#Manager.v1_19_0.Manager", "Oem": {"Rv": {"Headers": {"Accept": "application/rv"}}}}`
		if got := collected(t, loaded(t, false), body); len(got) != 0 {
			t.Errorf("collected %+v", got)
		}
	})
}

// classesOf maps each collected value to its class.
func classesOf(t *testing.T, s *rules.Set, body string) map[string]identity.Class {
	t.Helper()
	out := map[string]identity.Class{}
	for _, o := range collected(t, s, body) {
		out[o.Value] = o.Class
	}
	return out
}

// baseIdentifiers holds what base classes beyond the first set: locations, certificate names, directory and storage
// identifiers and the schema's secrets, member names case aside, and one reading of a string.
func baseIdentifiers(t *testing.T) {
	t.Run("base classes the location's info, the host key and authentication source names", func(t *testing.T) {
		body := `{"Location": {"Info": "Rvinfo room"}, "HostKeyId": "rvhostkey1",
  "DeviceName": "rvdevice-7", "UserAuthenticationSource": "https://rvauth.example/redfish/v1/AccountService",
  "Name": "Rvplain name"}`
		got := classesOf(t, loaded(t, false), body)
		for _, v := range []string{"Rvinfo room", "rvhostkey1", "rvauth.example"} {
			if got[v] != identity.Name {
				t.Errorf("%q: class %q, want name", v, got[v])
			}
		}
		for _, v := range []string{"Rvplain name", "rvdevice-7"} {
			if _, ok := got[v]; ok {
				t.Errorf("%q, a resource's or a sensor's name, was collected", v)
			}
		}
		// A sensor's name is kept as it is, and, holding no keep rule, still scanned.
		if _, err := loaded(t, false).Walk([]byte(body), func(h rules.Hit) {
			if h.Kind != rules.Identify {
				t.Errorf("a property was kept or listed for review: %+v", h)
			}
		}); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("a key store's set reviews its certificates and signatures and nothing else, built once", func(t *testing.T) {
		const body = `{"CertificateString": "-----BEGIN CERTIFICATE-----x", "SignatureString": "c2ln",` +
			` "SerialNumber": "SN-KEYSTORE-01"}`
		const store = "/redfish/v1/Systems/1/SecureBoot/SecureBootDatabases/db/Certificates/1"
		base := loaded(t, false)
		keys := base.For(store, nil)
		if keys == base || keys != base.For(store, nil) || base.For("/redfish/v1/Systems/1", nil) != base {
			t.Error("a key store's body does not take the one key store set, or another body does")
		}
		var reviewed []string
		var identified []identity.Class
		if _, err := keys.Walk([]byte(body), func(h rules.Hit) {
			switch h.Kind {
			case rules.Review:
				reviewed = append(reviewed, h.Names[len(h.Names)-1])
			case rules.Identify:
				identified = append(identified, h.Original.Class)
			}
		}); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(reviewed, []string{"CertificateString", "SignatureString"}) ||
			!slices.Equal(identified, []identity.Class{identity.Serial}) {
			t.Errorf("reviewed %q, identified %q; want the two keys reviewed and the serial identified", reviewed, identified)
		}
		if got := collected(t, base, body); len(got) != 2 || got[0].Value != "-----BEGIN CERTIFICATE-----x" {
			t.Errorf("the base set no longer identifies the certificate: %+v", got)
		}
	})
	t.Run("a number under an identifier rule is a serial written as a number, a short one under the floor; under a"+
		" timestamp rule an epoch", func(t *testing.T) {
		got := collected(t, loaded(t, false), `{"SerialNumber": 9988776655, "B": {"SerialNumber": 123}, "Count": 4455667788,`+
			` "ProductionDate": 1614834367, "C": {"ProductionDate": 12}}`)
		want := []identity.Original{{Class: identity.Serial, Value: "9988776655", Number: true},
			{Class: identity.Timestamp, Value: "1614834367", Number: true},
			{Class: identity.Timestamp, Value: "12", Number: true}}
		if !slices.Equal(got, want) {
			t.Errorf("%+v; want %+v", got, want)
		}
	})
	t.Run("the floor counts each rune beyond ASCII and each byte that is not UTF-8", func(t *testing.T) {
		got := classesOf(t, loaded(t, false), "{\"A\": {\"AssetTag\": \"\xcc\xee\xf1\xea\"}, \"B\": {\"AssetTag\": \"दिल्ली\"},"+
			" \"C\": {\"AssetTag\": \"\xcc\xee7\"}}")
		if got["\xcc\xee\xf1\xea"] != identity.Serial || got["दिल्ली"] != identity.Serial {
			t.Errorf("collected %q; want the four bytes and the word of marks", slices.Collect(maps.Keys(got)))
		}
		if _, ok := got["\xcc\xee7"]; ok {
			t.Error("three bytes and runes, under the floor, were collected")
		}
	})
	t.Run("base classes locations, certificate names, directory and storage identifiers and the schema's secrets",
		func(t *testing.T) {
			body := `{"@odata.type": "#Certificate.v1_5_0.Certificate",
  "Subject": {"CommonName": "rv.cn.example", "Organization": "Rvorg", "State": "Rvstate", "Country": "US"},
  "Issuer": {"Organization": "Rvissuer", "@odata.id": "/redfish/v1/x"},
  "Location": {"PostalAddress": {"City": "Rvcity", "Street": "Rvstreet 12", "Territory": "Rvterritory", "PostalCode": "RV90210"},
    "Placement": {"Rack": "RvRack42", "Row": "RvRow9", "RackOffsetUnits": "EIA_310"}, "Contacts": [{"ContactName": "Rv Person",
    "PhoneNumber": "555 0100 4242"}]},
  "LDAP": {"Authentication": {"Username": "rvbind", "KerberosKeytab": "rvkeytab", "EncryptionKey": "rvenckey"},
    "ServiceAddresses": ["ldaps://rvldap.example:636"],
    "RemoteRoleMapping": [{"RemoteGroup": "cn=rvadmins", "RemoteUser": "rvremote"}],
    "LDAPService": {"SearchSettings": {"BaseDistinguishedNames": ["dc=rvcorp,dc=example"]}}},
  "Identifiers": [{"DurableName": "naa.52a5a3c00a1b2c3d", "DurableNameFormat": "NAA"}], "NQN": "nqn.2014-08.rvcorp:rvnqn",
  "WWPN": "52:a5:a3:c0:0a:1b:2c:3d", "iSCSIBoot": {"InitiatorName": "iqn.rvinit", "CHAPUsername": "rvchapuser",
    "CHAPSecret": "rvchapsecret", "PrimaryTargetName": "iqn.rvtarget"},
  "AssociatedNetworkAddresses": ["06:39:71:AB:CD:EF"], "ProxyServerURI": "https://192.168.56.122:9900/p",
  "SKU": "RVSKU7XK", "Status": {"State": "Enabled"}}`
			name, serial := identity.Name, identity.Serial
			want := map[string]identity.Class{"rv.cn.example": name, "Rvorg": name, "Rvstate": name,
				"Rvissuer": name, "Rvcity": name, "Rvstreet 12": name, "Rvterritory": name,
				"RV90210": serial, "RvRack42": serial, "RvRow9": serial, "Rv Person": name,
				"555 0100 4242": identity.Serial, "rvbind": identity.Account, "rvkeytab": identity.Secret,
				"rvenckey": identity.Secret, "ldaps://rvldap.example:636": identity.Name, "rvldap.example": identity.Name,
				"cn=rvadmins": identity.Name, "rvremote": identity.Account, "dc=rvcorp,dc=example": identity.Name,
				"naa.52a5a3c00a1b2c3d": identity.Serial, "nqn.2014-08.rvcorp:rvnqn": identity.Serial,
				"52:a5:a3:c0:0a:1b:2c:3d": identity.Serial, "iqn.rvinit": identity.Serial, "rvchapuser": identity.Account,
				"rvchapsecret": identity.Secret, "iqn.rvtarget": identity.Serial, "06:39:71:AB:CD:EF": identity.MAC,
				"https://192.168.56.122:9900/p": identity.Name, "192.168.56.122": identity.IP, "RVSKU7XK": serial}
			got := classesOf(t, loaded(t, false), body)
			for v, c := range want {
				if got[v] != c {
					t.Errorf("%q: class %q, want %q", v, got[v], c)
				}
			}
			for _, v := range []string{"US", "Enabled", "EIA_310", "NAA", "/redfish/v1/x"} {
				if c, ok := got[v]; ok {
					t.Errorf("%q, no identifier, was collected as %s", v, c)
				}
			}
		})
	t.Run("a member name matches its rule case aside; Subject and Issuer only in a certificate", func(t *testing.T) {
		got := classesOf(t, loaded(t, false), `{"@odata.type": "#Thing.v1_0_0.Thing", "hostname": "rvhostlow",
  "USERNAME": "rvuserup", "Subject": {"Organization": "Rvorg2", "State": "Rvstate2"}}`)
		if got["rvhostlow"] != identity.Name || got["rvuserup"] != identity.Account || got["Rvorg2"] != identity.Name {
			t.Errorf("collected %v; want the names whatever their case", got)
		}
		if _, ok := got["Rvstate2"]; ok {
			t.Error("a Subject outside a certificate classed its members")
		}
	})
	t.Run("a secret is collected whatever its length or placeholder; the floor counts letters of any script",
		func(t *testing.T) {
			got := classesOf(t, loaded(t, false), `{"A": {"Password": "admin"}, "B": {"Password": "a1!"},
  "C": {"UserName": "admin"}, "D": {"AssetTag": "ЦОД7"}, "E": {"AssetTag": "ЦО7"}}`)
			if got["admin"] != identity.Secret || got["a1!"] != identity.Secret {
				t.Errorf("collected %v; want each password a secret", got)
			}
			if got["ЦОД7"] != identity.Serial {
				t.Errorf("collected %v; want a tag of four Cyrillic letters and digits", got)
			}
			if _, ok := got["ЦО7"]; ok {
				t.Error("a tag of three letters and digits passed the floor")
			}
		})
	t.Run("a value over 64 KiB is a secret; a value is read as its bytes", func(t *testing.T) {
		long := strings.Repeat("A1", rules.MaxValue/2+1)
		got := classesOf(t, loaded(t, false), `{"A": {"SerialNumber": "`+long+`"},`+
			` "B": {"SerialNumber": "`+long[:rules.MaxValue]+
			"\"}, \"C\": {\"SerialNumber\": \"RVFRU\xff1234\"}, \"D\": {\"SerialNumber\": \"RVTAG\\ud800 5678\"}}")
		if got[long] != identity.Secret || got[long[:rules.MaxValue]] != identity.Serial {
			t.Error("a value over 64 KiB is not a secret, or one of 64 KiB is")
		}
		if got["RVFRU\xff1234"] != identity.Serial || got["RVTAG\uFFFD 5678"] != identity.Serial {
			t.Errorf("collected %q; want the byte kept and the lone surrogate read as U+FFFD", slices.Collect(maps.Keys(got)))
		}
	})
	t.Run("an address with a signed prefix length is a serial", func(t *testing.T) {
		got := classesOf(t, loaded(t, false), `{"A": {"Address": "10.1.2.3/+8"}, "B": {"Address": "10.1.2.3/8"}}`)
		if got["10.1.2.3/+8"] != identity.Serial || got["10.1.2.3/8"] != identity.IP {
			t.Errorf("collected %v", got)
		}
	})
	t.Run("one reading of a JSON string for every reader", func(t *testing.T) {
		for raw, want := range map[string]string{`"plain"`: "plain", "\"a\xffb\"": "a\xffb", `"\u0041\n\/"`: "A\n/",
			`"\ud83d\ude00"`: "\U0001F600", `"\ud800x"`: "\uFFFDx", `"\udc00\ud800"`: "\uFFFD\uFFFD"} {
			if got := rules.Unquote([]byte(raw)); got != want {
				t.Errorf("Unquote(%s) = %q, want %q", raw, got, want)
			}
		}
	})
}

func TestClassVocabulary(t *testing.T) {
	t.Run("a rule names each identity class, keep, review and vocabulary, and no other", func(t *testing.T) {
		for _, c := range identity.Classes() {
			data := fileHead + "properties:\n  - {property: A, action: replace, class: " + string(c) + "}\n"
			_, err := rules.Parse("v", []byte(data), rules.Bundled)
			if c == identity.Freetext && err == nil || c != identity.Freetext && err != nil {
				t.Errorf("class %s: %v", c, err)
			}
		}
		for _, a := range []string{"keep", "review", "vocabulary"} {
			text := fileHead + "properties:\n  - {property: A, action: " + a + "}\n"
			if _, err := rules.Parse("v", []byte(text), rules.Bundled); err != nil {
				t.Errorf("action %s: %v", a, err)
			}
		}
	})
	t.Run("a secret is never skipped; a MAC, UUID or address only as a placeholder", func(t *testing.T) {
		set := setOf(t, shipped(t, "v", fileHead+"properties: []\nplaceholders: [\"n/a\"]\n"))
		for _, c := range []struct {
			class              identity.Class
			placeholder, short bool
		}{
			{identity.Secret, false, false}, {identity.MAC, true, false}, {identity.UUID, true, false},
			{identity.IP, true, false}, {identity.Serial, true, true}, {identity.Name, true, true},
			{identity.Account, true, true}, {identity.Cert, true, true}, {identity.Freetext, true, true},
			{identity.Timestamp, true, true}, {identity.Session, true, true},
		} {
			if got := set.Skip(c.class, "N/A"); got != c.placeholder {
				t.Errorf("Skip(%s, a placeholder) = %v, want %v", c.class, got, c.placeholder)
			}
			if got := set.Skip(c.class, "ab1"); got != c.short {
				t.Errorf("Skip(%s, a short value) = %v, want %v", c.class, got, c.short)
			}
			if set.Skip(c.class, "abcd") {
				t.Errorf("Skip(%s, four letters) is true", c.class)
			}
		}
	})
	t.Run("a short value is listed for review only under a class that lists short values", func(t *testing.T) {
		want := map[identity.Class]rules.Kind{
			identity.Serial: rules.Review, identity.IP: rules.Review, identity.Name: rules.Review,
			identity.Account: rules.Review, identity.Session: rules.Review, identity.Cert: rules.Identify,
			identity.Secret: rules.Identify,
		}
		for _, c := range identity.Classes() {
			if c == identity.Freetext {
				continue
			}
			f := shipped(t, "v", fileHead+"properties:\n  - {property: P, action: replace, class: "+string(c)+"}\n")
			var got []rules.Kind
			if _, err := setOf(t, f).Walk([]byte(`{"P": "ab1"}`), func(h rules.Hit) { got = append(got, h.Kind) }); err != nil {
				t.Fatal(err)
			}
			kind, listed := want[c]
			if !listed && len(got) != 0 || listed && !slices.Equal(got, []rules.Kind{kind}) {
				t.Errorf("a short value under %s gave %v, want %v", c, got, kind)
			}
			if facts.ListsShort(c) != (listed && kind == rules.Review) {
				t.Errorf("%s.ListsShort() is %v", c, facts.ListsShort(c))
			}
		}
	})
}
