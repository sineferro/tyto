// SPDX-License-Identifier: BSD-3-Clause

package rules

import "testing"

func TestKeyStore(t *testing.T) {
	for url, want := range map[string]bool{
		"/redfish/v1/Systems/1/SecureBoot/SecureBootDatabases":                                           true,
		"/redfish/v1/Systems/1/SecureBoot/SecureBootDatabases/":                                          true,
		"/redfish/v1/Systems/1/SecureBoot/SecureBootDatabases/db/Certificates/1":                         true,
		"/redfish/v1/Systems/437XR1138R2/SecureBoot/SecureBootDatabases/dbx/Signatures/2?$top=1":         true,
		"/redfish/v1/Systems/1/SecureBoot//SecureBootDatabases/db":                                       false,
		"/redfish/v1/Systems//SecureBoot/SecureBootDatabases/db":                                         false,
		"/redfish/v1/Systems/1/secureboot/securebootdatabases/db/Certificates/1":                         false,
		"/redfish/v1/Systems/1/SecureBoot/SecureBootDatabases%2Fdb/Certificates/1":                       false,
		"https://bmc.example/redfish/v1/Systems/1/SecureBoot/SecureBootDatabases/db/Certificates/1":      false,
		"https://SecureBoot/SecureBootDatabases":                                                         false,
		"//SecureBoot/SecureBootDatabases/x":                                                             false,
		"/redfish/v1/Managers/1/NetworkProtocol/HTTPS/Certificates/1;x=/SecureBoot/SecureBootDatabases/": false,
		"/redfish/v1/Managers/SecureBoot/SecureBootDatabases/NetworkProtocol/HTTPS/Certificates/1":       false,
		"/redfish/v1/Managers/1/NetworkProtocol/HTTPS/Certificates/SecureBoot/SecureBootDatabases":       false,
		"/redfish/v1/Systems/1/SecureBoot/SecureBootDatabases/../../../Managers/1/Certificates/1":        false,
		"/redfish/v1/Systems/1/SecureBoot/SecureBootDatabases/./db":                                      false,
		"/redfish/v1/Managers/1/Certs/1?x=/SecureBoot/SecureBootDatabases/":                              false,
		"/redfish/v1/Managers/1/Certs/1#/SecureBoot/SecureBootDatabases/":                                false,
		"/redfish/v1/Managers/1/Certs/1%3F/SecureBoot/SecureBootDatabases/":                              false,
		"/redfish/v1/UpdateService/SecureBootDatabases/db/Certificates/1":                                false,
		"/redfish/v1/Systems/1/SecureBoot/Oem/RvVendor/Certificates/DB/1":                                true,
		"/redfish/v1/Systems/1/SecureBoot/Oem/RvOther/Certificates/DB/1":                                 false,
		"/redfish/v1/Systems/1/SecureBoot/Oem/RvVendor/Keys/1":                                           false,
	} {
		if got := keyStore(url, map[string]bool{"RvVendor": true}); got != want {
			t.Errorf("keyStore(%q) = %v, want %v", url, got, want)
		}
	}
}
