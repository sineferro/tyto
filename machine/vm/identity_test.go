// SPDX-License-Identifier: BSD-3-Clause

package vm

import (
	"slices"
	"strings"
	"testing"
)

const aUUID = "9f3a1c52-0b7e-4d6a-8e21-5c4b7a90d3f1"

func TestIdentityArgs(t *testing.T) {
	t.Run("identity is given to the process as SMBIOS and uuid", func(t *testing.T) {
		t.Run("what is given is the system's, in type 1 and the uuid, and the chassis', in type 3", func(t *testing.T) {
			got := identityArgs(Identity{Manufacturer: "Maker", Product: "Box 1", Serial: "SYS-1", UUID: aUUID, SKU: "K-9",
				ChassisManufacturer: "Frames", ChassisSerial: "CH-1", ChassisAsset: "rack 7"})
			want := []string{"-uuid", aUUID,
				"-smbios", "type=1,manufacturer=Maker,product=Box 1,serial=SYS-1,sku=K-9",
				"-smbios", "type=3,manufacturer=Frames,serial=CH-1,asset=rack 7"}
			if !slices.Equal(got, want) {
				t.Errorf("got  %q\nwant %q", got, want)
			}
		})
		t.Run("what is not given is left out, and a table with nothing in it is not made", func(t *testing.T) {
			if got := identityArgs(Identity{}); len(got) != 0 {
				t.Errorf("nothing given gave %q", got)
			}
			got := identityArgs(Identity{Product: "Box 1", ChassisSerial: "CH-1"})
			want := []string{"-smbios", "type=1,product=Box 1", "-smbios", "type=3,serial=CH-1"}
			if !slices.Equal(got, want) {
				t.Errorf("got %q, want %q", got, want)
			}
		})
		t.Run("a comma is doubled, as the option's syntax takes one", func(t *testing.T) {
			got := identityArgs(Identity{Manufacturer: "A, B", Serial: "x,y"})
			if want := "type=1,manufacturer=A,, B,serial=x,,y"; !slices.Contains(got, want) {
				t.Errorf("no %q in %q", want, got)
			}
		})
		t.Run("a value that is not printable ASCII, too long or empty is left out, never cut", func(t *testing.T) {
			want := []string{"-smbios", "type=1,product=Box"}
			for _, bad := range []string{"", "tab\there", "new\nline", "caf\u00e9", "del\x7f", "nul\x00",
				strings.Repeat("x", maxIdentityText+1)} {
				if got := identityArgs(Identity{Manufacturer: bad, Product: "Box"}); !slices.Equal(got, want) {
					t.Errorf("%q gave %q", bad, got)
				}
			}
			long := strings.Repeat("x", maxIdentityText)
			if got := identityArgs(Identity{Product: long}); !slices.Contains(got, "type=1,product="+long) {
				t.Errorf("a value of the cap's length was left out: %q", got)
			}
		})
		t.Run("a uuid that QEMU would refuse is left out, and one it takes is passed as it is", func(t *testing.T) {
			for _, bad := range []string{"", "not-a-uuid", aUUID + "0", aUUID[:35], strings.Replace(aUUID, "-", "_", 1),
				strings.Replace(aUUID, "9f3a", "9g3a", 1), "{" + aUUID + "}", " " + aUUID} {
				if got := identityArgs(Identity{UUID: bad}); len(got) != 0 {
					t.Errorf("%q gave %q", bad, got)
				}
			}
			upper := strings.ToUpper(aUUID)
			if got := identityArgs(Identity{UUID: upper}); !slices.Equal(got, []string{"-uuid", upper}) {
				t.Errorf("got %q", got)
			}
		})
	})
}

func TestIdentityReachesTheProcess(t *testing.T) {
	t.Run("identity reaches the process", func(t *testing.T) {
		r := newRig(t)
		c := r.config()
		c.Identity = Identity{Manufacturer: "Maker", UUID: aUUID}
		f := r.start(r.openWith(c), 1)
		i := slices.Index(f.Args, "-uuid")
		if i < 0 || f.Args[i+1] != aUUID || !slices.Contains(f.Args, "type=1,manufacturer=Maker") {
			t.Errorf("args %q", f.Args)
		}
	})
}
