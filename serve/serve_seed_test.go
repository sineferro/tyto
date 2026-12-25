// SPDX-License-Identifier: BSD-3-Clause

package serve

import (
	"strings"
	"testing"
)

func TestServeSeed(t *testing.T) {
	t.Setenv("TYTO_ADMIN_TOKEN", adminSecret)
	env := Env{Getenv: func(k string) (string, bool) {
		return map[string]string{"TYTO_ADMIN_TOKEN": adminSecret}[k], k == "TYTO_ADMIN_TOKEN"
	}}
	read := func(set map[string]string) ([]byte, error) {
		set["replay"] = rootDump(t)
		cfg, _, _, _, err := settings(env, set)
		return cfg.Seed, err
	}
	t.Run("a seed in hex is the node's, whatever its case", func(t *testing.T) {
		for in, want := range map[string]string{"00ff10": "\x00\xff\x10", "AbCd": "\xab\xcd", "7": ""} {
			got, err := read(map[string]string{"seed": in})
			if want == "" {
				if err == nil {
					t.Errorf("--seed %s = %q, want it refused", in, got)
				}
				continue
			}
			if err != nil || string(got) != want {
				t.Errorf("--seed %s = %q, %v; want %q", in, got, err, want)
			}
		}
	})
	t.Run("no seed leaves the draw to the node", func(t *testing.T) {
		if got, err := read(map[string]string{}); err != nil || len(got) != 0 {
			t.Errorf("no --seed gave %q, %v; want none", got, err)
		}
	})
	t.Run("a seed that is not hex, or is empty, or is too long, is a usage error", func(t *testing.T) {
		for name, in := range map[string]string{"empty": "", "not hex": "zz", "a space": "00 ff", "a prefix": "0x00",
			"65 bytes": strings.Repeat("00", 65)} {
			_, err := read(map[string]string{"seed": in})
			if err == nil || !strings.Contains(err.Error(), "--seed") {
				t.Errorf("%s: --seed %q = %v, want a usage error naming --seed", name, in, err)
			}
		}
		if _, err := read(map[string]string{"seed": strings.Repeat("00", 64)}); err != nil {
			t.Errorf("a seed of 64 bytes: %v", err)
		}
	})
}
