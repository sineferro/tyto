// SPDX-License-Identifier: BSD-3-Clause

package replica

import (
	"strings"
	"testing"

	"github.com/sineferro/tyto/internal/identity"
)

// A host found in any string is an address standing in it, at a URL's authority, and nothing past its path.
func FuzzURLHost(f *testing.F) {
	for _, s := range []string{"http://9.8.7.6:8080/media/boot.iso", "192.0.2.7/share/x.iso", "https://user@[2001:db8::7]/x",
		"http://example.com/9.8.7.5/x", "build 9.8.7.4 ok", "/redfish/v1/Systems/9.8.7.3", "9.8.7.2:443",
		"http://9.8.7.1x/x", "http://[2001:db8::8]x/y", "http://2001:db8::9/y", "", "://", "a://[", "x@y@1.2.3.4/z"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, v string) {
		start, end, ok := urlHost(v)
		if !ok {
			if start != 0 || end != 0 {
				t.Fatalf("no host, but a span %d..%d", start, end)
			}
			return
		}
		if start < 0 || start >= end || end > len(v) {
			t.Fatalf("span %d..%d of %d bytes", start, end, len(v))
		}
		if _, suffix, _, parsed := identity.ParseAddr(v[start:end]); !parsed || suffix != "" {
			t.Fatal("the host found is no bare address")
		}
		path := strings.IndexAny(v[min(start, len(v)):], "/?#")
		if path >= 0 && start+path < end {
			t.Fatal("the host found runs past the authority")
		}
		if again, againEnd, _ := urlHost(v); again != start || againEnd != end {
			t.Fatal("two reads disagree")
		}
	})
}
