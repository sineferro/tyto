// SPDX-License-Identifier: BSD-3-Clause

package qemutest

import (
	"strings"
	"testing"
)

func TestReadRecording(t *testing.T) {
	t.Run("a head and its steps in order", func(t *testing.T) {
		rec, err := ReadRecording(strings.NewReader(MadeUp))
		if err != nil || rec.QEMU != "11.1.3" || rec.Guest != "made up" || len(rec.Steps) != 9 {
			t.Fatalf("%+v, %v", rec, err)
		}
		if s := rec.Steps[1]; string(s.To) != `{"execute":"qmp_capabilities"}` || s.From != nil {
			t.Errorf("step 1: %+v", s)
		}
		if s := rec.Steps[5]; s.Console != "hello\r\n" || s.To != nil || s.From != nil {
			t.Errorf("step 5: %+v", s)
		}
		if s := rec.Steps[0]; len(s.From) == 0 {
			t.Errorf("step 0: %+v", s)
		}
	})
	t.Run("what is not a recording", func(t *testing.T) {
		for name, text := range map[string]string{
			"empty":                           "",
			"no head":                         `{"to":{"execute":"cont"}}` + "\n",
			"not json":                        `{"qemu":"11.1.3"}` + "\nnot json\n",
			"a line of none":                  `{"qemu":"11.1.3"}` + "\n{}\n",
			"a message that is not an object": `{"qemu":"11.1.3"}` + "\n" + `{"to":3}` + "\n",
		} {
			if _, err := ReadRecording(strings.NewReader(text)); err == nil {
				t.Errorf("%s: read", name)
			}
		}
	})
}
