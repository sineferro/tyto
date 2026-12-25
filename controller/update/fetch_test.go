// SPDX-License-Identifier: BSD-3-Clause

package update

import (
	"encoding/json"
	"strings"
	"testing"
)

// The address fetched is the one judged: a protocol gives the scheme of an address that has none, and of no other.
func TestSimpleRequestAddress(t *testing.T) {
	both, secure := []string{"HTTP", "HTTPS"}, []string{"HTTPS"}
	bare := "192.0.2.1/" + strings.Repeat("a", maxImageURI-len("192.0.2.1/"))
	for _, c := range []struct {
		name, image, protocol string
		protocols             []string
		want                  string // the address taken, or "" where it is refused
		shown                 string // the address a refusal repeats
	}{
		{"no scheme, by HTTP", "192.0.2.1/fw.bin", "HTTP", both, "http://192.0.2.1/fw.bin", ""},
		{"no scheme, by HTTPS", "192.0.2.1/fw.bin", "HTTPS", both, "https://192.0.2.1/fw.bin", ""},
		{"no scheme before the slashes", "//192.0.2.1/fw.bin", "HTTPS", both, "https://192.0.2.1/fw.bin", ""},
		{"a path of two slashes", "fw.example//a/fw.bin", "HTTPS", both, "https://fw.example//a/fw.bin", ""},
		{"a name and its port", "fw.example:9000/fw.bin", "HTTP", both, "http://fw.example:9000/fw.bin", ""},
		{"an IPv6 host and its port", "[2001:db8::1]:8080/fw.bin", "HTTP", both, "http://[2001:db8::1]:8080/fw.bin", ""},
		{"a colon in the path", "192.0.2.1/a:b", "HTTP", both, "http://192.0.2.1/a:b", ""},
		{"an address in the query", "192.0.2.1/x?of=ftp://b", "HTTP", both, "http://192.0.2.1/x?of=ftp://b", ""},
		{"the longest", bare, "HTTPS", both, "https://" + bare, ""},
		{"one longer", bare + "a", "HTTPS", both, "", bare + "a"},
		{"no scheme and no protocol", "192.0.2.1/fw.bin", "", both, "", "192.0.2.1/fw.bin"},
		{"slashes and no protocol", "//192.0.2.1/fw.bin", "", both, "", "//192.0.2.1/fw.bin"},
		{"a login", "user@192.0.2.1/fw.bin", "HTTPS", both, "", "192.0.2.1/fw.bin"},
		{"a login that starts as a port does", "user:8pw@192.0.2.1/fw.bin", "HTTPS", both, "", "192.0.2.1/fw.bin"},
		{"a login after the slashes", "//user:pw@192.0.2.1/fw.bin", "HTTPS", both, "", "//192.0.2.1/fw.bin"},
		{"a scheme that is not the protocol's", "http://192.0.2.1/fw.bin", "HTTPS", both, "http://192.0.2.1/fw.bin", ""},
		{"a scheme not taken, of a protocol that is", "http://192.0.2.1/fw.bin", "HTTPS", secure, "",
			"http://192.0.2.1/fw.bin"},
		{"a scheme alone", "https:", "HTTPS", both, "", "https:"},
		{"a scheme and one slash", "http:/192.0.2.1/fw.bin", "HTTPS", both, "", "http:/192.0.2.1/fw.bin"},
		{"a query", "ftp://192.0.2.1/fw.bin?sig=x", "", both, "", "ftp://192.0.2.1/fw.bin"},
		{"a fragment before a query", "ftp://192.0.2.1/fw.bin#sig=x?y", "", both, "", "ftp://192.0.2.1/fw.bin"},
		{"a login and a query", "https://u:pw@192.0.2.1/fw.bin?sig=x", "HTTPS", both, "", "https://192.0.2.1/fw.bin"},
		{"a query that holds an @", "ftp://192.0.2.1/fw.bin?sig=x@y", "", both, "", "ftp://"},
		{"a login that holds a ?, and no scheme", "u:p?w@192.0.2.1/fw.bin", "HTTPS", both, "", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			body, _ := json.Marshal(map[string]string{"ImageURI": c.image, "TransferProtocol": c.protocol})
			u, _, bad := SimpleRequest(body, c.protocols)
			if c.want == "" {
				if want := (SimpleRefusal{NotAddress, "ImageURI", c.shown}); bad == nil || *bad != want {
					t.Fatalf("taken as %v, refused as %+v, want %+v", u, bad, want)
				}
				return
			}
			if bad != nil || u.String() != c.want {
				t.Fatalf("taken as %v, refused as %+v, want %s", u, bad, c.want)
			}
		})
	}
}
