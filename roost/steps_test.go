// SPDX-License-Identifier: BSD-3-Clause

package roost_test

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sineferro/tyto/platform"
	"github.com/sineferro/tyto/roost"
)

const stepsHead = "apiVersion: tyto/v1\nkind: FirmwareSteps\n"

func TestFirmwareSteps(t *testing.T) {
	two := "apiVersion: tyto/v1\nkind: Bundle\ncontrollers: {ctl: L1}\n"
	at := func(steps string) map[string]string {
		return platformAt("p1", map[string]string{"bundles/b2.yaml": two, "firmware-steps.yaml": steps})
	}
	t.Run("T-MODEL-409", func(t *testing.T) {
		t.Run("a tree whose steps name every bundle checks", func(t *testing.T) {
			if err := checks(made(t, at(stepsHead+"next: {b1: [b2], b2: []}\n"))); err != nil {
				t.Errorf("Check = %v", err)
			}
		})
		t.Run("a tree without the file checks", func(t *testing.T) {
			if err := checks(made(t, platformAt("p1", map[string]string{"bundles/b2.yaml": two}))); err != nil {
				t.Errorf("Check = %v", err)
			}
		})
		for _, c := range []struct{ name, body string }{
			{"a name that is no bundle", "next: {b1: [qq9], b2: []}\n"},
			{"an unknown key", "next: {b1: [], b2: []}\nqq9: x\n"},
		} {
			t.Run(c.name, func(t *testing.T) {
				err := checks(made(t, at(stepsHead+c.body)))
				if err == nil || !strings.Contains(err.Error(), "platforms/p1: platform: firmware-steps.yaml ") ||
					strings.Contains(err.Error(), "qq9") {
					t.Errorf("Check = %v, want the file refused, naming it and quoting none of it", err)
				}
			})
		}
		t.Run("a tree of another kind in the file's place is refused", func(t *testing.T) {
			err := checks(made(t, at("apiVersion: tyto/v1\nkind: Bundle\nnext: {b1: [], b2: []}\n")))
			if !errors.Is(err, platform.ErrVersion) {
				t.Errorf("Check = %v, want a refusal for the kind", err)
			}
		})
	})
	t.Run("T-MODEL-410", func(t *testing.T) {
		t.Run("the test roost checks with a scenario whose level step the steps do not allow", func(t *testing.T) {
			dir := filepath.Join("..", "testing", "roost")
			if err := checks(dir); err != nil {
				t.Fatalf("Check = %v", err)
			}
			r, err := roost.Open(dir)
			if err != nil {
				t.Fatal(err)
			}
			defer r.Close()
			p, err := r.Platform("levels", "b1")
			if err != nil || p.Steps == nil || p.Steps.Follows("b1", "b3") {
				t.Fatalf("the levels tree is %v, %+v; want steps that do not let b1 be followed by b3", err, p)
			}
		})
	})
}
