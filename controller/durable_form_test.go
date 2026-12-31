// SPDX-License-Identifier: BSD-3-Clause

package controller

import (
	"errors"
	"testing"

	"github.com/sineferro/libhootl/encoding/jsonwalk"
)

// State that is odd is refused in jsonwalk's words, which quote none of it.
func TestReadDurableRefuses(t *testing.T) {
	const whole = `{"store":[],"reports":[],"lockdown":false,"accounts":[],"nextAccount":0`
	if _, err := ReadDurable(jsonwalk.New([]byte(whole+"}")), 0, 0, 0); err != nil {
		t.Fatalf("the state that the cases add to is refused: %v", err)
	}
	for name, member := range map[string]string{
		"suites that are not hex":     `"ipmiSuites":{"ids":"zz","levels":"00"}`,
		"suites of half an octet":     `"ipmiSuites":{"ids":"000","levels":"00"}`,
		"an octet past 255":           `"ipmiChannel":{"mode":256,"limit":1}`,
		"an instant that is not one":  `"dated":[{"key":"k","at":"yesterday","shown":"2026-01-01T00:00:00Z"}]`,
		"a member that it has not":    `"other":1`,
		"a clock ahead past an int64": `"clockAhead":1e400`,
	} {
		if _, err := ReadDurable(jsonwalk.New([]byte(whole+","+member+"}")), 0, 0, 1); !errors.Is(err, jsonwalk.ErrShape) {
			t.Errorf("%s: %v, want %v", name, err, jsonwalk.ErrShape)
		}
	}
}
