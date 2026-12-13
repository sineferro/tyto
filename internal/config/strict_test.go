// SPDX-License-Identifier: BSD-3-Clause

package config

import (
	"strings"
	"testing"
)

func TestFileIsStrict(t *testing.T) {
	if e, err := Resolve(keys, Sources{File: []byte("out: a\nmode: b\n")}); err != nil || e["out"].Val != "a" {
		t.Fatalf("Resolve = %v, %v; want out from the file", e, err)
	}
	for what, f := range map[string]string{
		"an anchored value":                    "out: &v a\n",
		"an alias key under its anchor's name": "mode: &out x\n*out : a\n",
		"a tag":                                "out: !t a\n",
		"a key twice":                          "out: a\nmode: b\nout: c\n",
	} {
		_, err := Resolve(keys, Sources{File: []byte(f)})
		wantUsage(t, what, err)
	}
	t.Run("an unknown key is named by its line, not quoted", func(t *testing.T) {
		const planted = "PLANTEDzq"
		_, err := Resolve(keys, Sources{File: []byte("out: a\n" + planted + ": 1\n")})
		wantUsage(t, "an unknown key", err)
		if strings.Contains(err.Error(), planted) || !strings.Contains(err.Error(), "line 2") {
			t.Errorf("err = %q, want line 2 named and the key not quoted", err)
		}
	})
}
