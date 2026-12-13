// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package roost_test

import "testing"

func TestSanitizerEmbedded(t *testing.T) {
	t.Run("a family may name a rule file the binary holds, though the roost has none", func(t *testing.T) {
		body := "apiVersion: tyto/v1\nkind: Family\nbaseline: dmtf\nsanitizerRules: [testvendor]\n"
		if err := checks(made(t, map[string]string{"families/fam.yaml": body})); err != nil {
			t.Errorf("Check = %v, want none", err)
		}
	})
}
