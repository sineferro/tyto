// SPDX-License-Identifier: BSD-3-Clause

package profile

import (
	"flag"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/tyto/internal/dev/tagdump"
	"github.com/sineferro/tyto/internal/yamlread"
)

var update = flag.Bool("update", false, "rewrite testdata/roost-schema.txt")

const schemaGolden = "testdata/roost-schema.txt"

func schemaRoots() []tagdump.Root {
	return []tagdump.Root{
		{File: "families/*.yaml", Kind: "Family", Reader: "yaml", Type: reflect.TypeFor[family]()},
		{File: "families/*.yaml defaults, images[].profile", Reader: "yaml", Type: reflect.TypeFor[Profile]()},
	}
}

// wordsOf is the words an enumeration's name table gives.
func wordsOf[T comparable](table map[T]string) string {
	return strings.Join(slices.Sorted(maps.Values(table)), " ")
}

func schemaLayout() tagdump.Layout {
	const profileNode = "decoded as a Profile, merged over "
	return tagdump.Layout{
		Roots: schemaRoots(),
		Custom: map[reflect.Type]string{
			reflect.TypeFor[From]():          wordsOf(fromNames),
			reflect.TypeFor[Form]():          wordsOf(formNames),
			reflect.TypeFor[Envelope]():      wordsOf(envelopeNames),
			reflect.TypeFor[Support]():       wordsOf(supportNames),
			reflect.TypeFor[Surface]():       wordsOf(surfaceNames),
			reflect.TypeFor[Number]():        wordsOf(numberNames),
			reflect.TypeFor[Spelling]():      wordsOf(spellingNames),
			reflect.TypeFor[Unread]():        wordsOf(unreadNames),
			reflect.TypeFor[Listing]():       wordsOf(listingNames),
			reflect.TypeFor[Match]():         wordsOf(matchNames),
			reflect.TypeFor[Repeat]():        wordsOf(repeatNames),
			reflect.TypeFor[Level]():         wordsOf(levelNames),
			reflect.TypeFor[IPMIUsers]():     wordsOf(ipmiUsersNames),
			reflect.TypeFor[AuthType]():      wordsOf(authTypeNames),
			reflect.TypeFor[LoginStatus]():   wordsOf(loginStatusNames),
			reflect.TypeFor[WarmReset]():     wordsOf(warmResetNames),
			reflect.TypeFor[DeviceSupport](): wordsOf(deviceSupportNames),
		},
		Nodes: map[string]string{
			"profile.family.defaults":       profileNode + "the baseline's defaults",
			"profile.family.images.profile": profileNode + "the family's defaults",
		},
		Words: map[string][]string{"every file apiVersion": {yamlread.APIVersion}},
	}
}

func TestRoostSchema(t *testing.T) {
	out, err := tagdump.Dump(schemaLayout())
	if err != nil {
		t.Fatal(err)
	}
	if err := tagdump.Golden(schemaGolden, out, *update); err != nil {
		t.Error(err)
	}
}

func TestSchemaKinds(t *testing.T) {
	got, err := tagdump.KindsIn(".")
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"Family"}; !slices.Equal(got, want) {
		t.Errorf("the code decodes the kinds %v, the roots hold %v", got, want)
	}
}
