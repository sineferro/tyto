// SPDX-License-Identifier: BSD-3-Clause

package rfbody_test

import (
	"strings"
	"testing"

	"github.com/sineferro/tyto/internal/rfbody"
)

func TestNamespace(t *testing.T) {
	for in, want := range map[string]string{
		"#ComputerSystem.v1_20_0.ComputerSystem": "ComputerSystem",
		"ComputerSystem.v1_20_0.ComputerSystem":  "ComputerSystem",
		"#Drive.v1_0_0.Disk":                     "Drive",
		"#SessionCollection.SessionCollection":   "SessionCollection",
		"#Alone":                                 "Alone",
		"#":                                      "",
		"":                                       "",
		"#.":                                     "",
	} {
		if got := rfbody.Namespace(in); got != want {
			t.Errorf("Namespace(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestTypeNamespace(t *testing.T) {
	for body, want := range map[string]string{
		`{"@odata.type":"#Processor.v1_0_0.Processor"}`:   "Processor",
		`{"Id":"1","@odata.type":"Port.Port","Name":"n"}`: "Port",
		`{"@odata.type":"#"}`:                             "",
		`{"Id":"1"}`:                                      "",
		`{"@odata.type":7}`:                               "",
		`{"@odata.type":"#A.A","@odata.type":"#B.B"}`:     "",
		`{"@odata.type":"#A.A",`:                          "",
		`[]`:                                              "",
		`{"Links":{"@odata.type":"#A.A"},"@odata.type":"#B.v1.B"}`: "B",
	} {
		if got := rfbody.TypeNamespace([]byte(body)); got != want {
			t.Errorf("TypeNamespace(%s) = %q, want %q", body, got, want)
		}
	}
}

func FuzzNamespace(f *testing.F) {
	for _, s := range []string{"#ComputerSystem.v1_20_0.ComputerSystem", "#Drive.v1_0_0.Disk", "#A.B", "#A", "", "#..", "a.b"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		got, whole := rfbody.Namespace(s), strings.TrimPrefix(s, "#")
		if strings.Contains(got, ".") || whole != got && !strings.HasPrefix(whole, got+".") {
			t.Fatalf("Namespace(%q) = %q is not the part before the first dot", s, got)
		}
	})
}
