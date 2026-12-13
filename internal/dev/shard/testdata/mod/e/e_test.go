// SPDX-License-Identifier: BSD-3-Clause

package e

import (
	"fmt"
	"os"
	"testing"
)

// TestMain refuses to run tests when the variable is set, listing included, as a test binary reading a capture's
// variable at start would.
func TestMain(m *testing.M) {
	if os.Getenv("TYTO_TEST_SHARDFX") != "" {
		fmt.Println("the variable is set")
		os.Exit(3)
	}
	os.Exit(m.Run())
}

func TestE1(t *testing.T) {}

func TestE2(t *testing.T) {}
