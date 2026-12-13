// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"slices"
	"testing"
)

func TestKeyStoreSet(t *testing.T) {
	t.Run("T-SAN-266", func(t *testing.T) {
		const store = "/redfish/v1/Systems/1/SecureBoot/SecureBootDatabases/db/Certificates/1"
		const https = "/redfish/v1/Managers/1/NetworkProtocol/HTTPS/Certificates/1"
		const cert = `{"@odata.type":"#Certificate.v1_8_0.Certificate","Id":"1","Subject":{"CommonName":"Bios"}}`
		host := jsonAt(sys, `{"@odata.type":"#ComputerSystem.v1_0_0.ComputerSystem","Id":"1","HostName":"Bios"}`)
		cn := func(out, url string) string {
			return stringAt(t, decoded(t, bodyFor(t, out, url)), "/Subject/CommonName")
		}
		t.Run("the key store's name is kept and listed where the sweep would have replaced it", func(t *testing.T) {
			out, _ := sanitized(t, small(t, nil, host, jsonAt(store, cert)), testKey)
			if got := cn(out, store); got != "Bios" {
				t.Errorf("the key store's CommonName became %q, want it kept byte for byte", got)
			}
			d := openCapture(t, out)
			want := reviewLine{d.Requests[lineOf(t, d, store)].Body.File, "/Subject"}
			if !slices.Contains(reportOf(t, out).Review, want) {
				t.Errorf("the kept Subject is not listed for review: %+v", reportOf(t, out).Review)
			}
		})
		t.Run("the same name at a URL that is no key store is replaced", func(t *testing.T) {
			out, _ := sanitized(t, small(t, nil, host, jsonAt(https, cert)), testKey)
			if got := cn(out, https); got == "Bios" {
				t.Errorf("the CommonName outside a key store was kept")
			}
		})
	})
}
