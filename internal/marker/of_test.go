// SPDX-License-Identifier: BSD-3-Clause

package marker_test

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sineferro/tyto/internal/marker"
	"github.com/sineferro/tyto/internal/version"
)

var allTools = map[string]marker.Tool{
	"capture": marker.Capture, "record": marker.Record, "fixtures": marker.Fixtures, "sanitize": marker.Sanitize,
}

// line is a marker line as a writer would leave it, but for the tool text.
func line(tool string) []byte {
	return fmt.Appendf(nil, "{\"unsanitized\":1,\"tool\":%q,\"format\":1,\"created\":\"2026-12-01T09:00:00Z\"}\n", tool)
}

func markerLine(t *testing.T, dir string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, marker.Name))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestOf(t *testing.T) {
	for name, tool := range allTools {
		t.Run("a marker "+name+" wrote gives that tool and this version", func(t *testing.T) {
			dir := t.TempDir()
			if err := marker.Create(dir, tool, 1, created); err != nil {
				t.Fatal(err)
			}
			data := markerLine(t, dir)
			got, ver, err := marker.Of(data)
			if err != nil || got != tool || ver != version.String() {
				t.Errorf("Of = %v, %q, %v; want %v, %q", got, ver, err, tool, version.String())
			}
		})
	}
	for name, data := range map[string][]byte{
		"a longer tool name":       line("tyto sanitizer v1"),
		"two spaces":               line("tyto  sanitize v1"),
		"no version":               line("tyto sanitize"),
		"an empty version":         line("tyto sanitize "),
		"a version with a space":   line("tyto sanitize v1 v2"),
		"a version with a newline": line("tyto record \n"),
		"another tool":             line("other capture v1"),
		"no tool text":             line(""),
		"no tool member":           []byte(`{"unsanitized":1,"format":1,"created":"x"}` + "\n"),
		"a tool that is no string": []byte(`{"unsanitized":1,"tool":7,"format":1,"created":"x"}` + "\n"),
		"an unknown member":        []byte(`{"unsanitized":1,"tool":"tyto capture v1","extra":1}` + "\n"),
		"a repeated tool member":   []byte(`{"tool":"tyto capture v1","tool":"tyto capture v1"}` + "\n"),
		"trailing bytes":           append(line("tyto capture v1"), '{', '}'),
		"not JSON":                 []byte("tyto sanitize v1\n"),
		"nothing":                  nil,
		"a line over the bound":    line("tyto capture " + strings.Repeat("v", marker.MaxLine)),
	} {
		t.Run("refuses "+name, func(t *testing.T) {
			if tool, ver, err := marker.Of(data); err == nil || tool != (marker.Tool{}) || ver != "" {
				t.Errorf("Of = %v, %q, %v; want no tool and an error", tool, ver, err)
			}
		})
	}
	t.Run("a line at the bound is read", func(t *testing.T) {
		data := line("tyto capture v1")
		pad := marker.MaxLine - len(data)
		data = bytes.Replace(data, []byte(`"format":1`), []byte(`"format":1`+strings.Repeat(" ", pad)), 1)
		if len(data) != marker.MaxLine {
			t.Fatalf("test line is %d bytes", len(data))
		}
		if tool, _, err := marker.Of(data); err != nil || tool != marker.Capture {
			t.Errorf("Of = %v, %v; want capture", tool, err)
		}
	})
}

func TestMade(t *testing.T) {
	for name, tool := range allTools {
		for otherName, other := range allTools {
			dir := t.TempDir()
			if err := marker.Create(dir, other, 1, created); err != nil {
				t.Fatal(err)
			}
			if got := tool.Made(markerLine(t, dir)); got != (name == otherName) {
				t.Errorf("%s.Made(a %s marker) = %v", name, otherName, got)
			}
		}
	}
	zero := marker.Tool{}
	if marker.Sanitize.Made(line("tyto sanitizer v1")) || marker.Sanitize.Made(nil) || zero.Made(line("tyto sanitize v1")) {
		t.Error("Made accepted a line that names no tool, or the zero tool")
	}
}

func TestParse(t *testing.T) {
	if tool, ver, err := marker.Parse(marker.Capture.Name()); err != nil || tool != marker.Capture || ver != version.String() {
		t.Errorf("Parse = %v, %q, %v", tool, ver, err)
	}
	if _, _, err := marker.Parse("tyto capture"); err == nil {
		t.Error("Parse took a text with no version")
	}
}

func FuzzOf(f *testing.F) {
	for _, tool := range allTools {
		f.Add(line(tool.Name()))
	}
	f.Add(line("tyto  sanitize v1"))
	f.Add(line("tyto sanitize"))
	f.Add([]byte("{}\n"))
	f.Fuzz(func(t *testing.T, data []byte) {
		tool, ver, err := marker.Of(data)
		if err != nil {
			if tool != (marker.Tool{}) || ver != "" {
				t.Fatalf("Of = %v, %q with %v", tool, ver, err)
			}
			return
		}
		if len(data) > marker.MaxLine || ver == "" || strings.ContainsAny(ver, " \n") || !tool.Made(data) {
			t.Fatalf("Of accepted %q as %v, %q", data, tool, ver)
		}
	})
}
