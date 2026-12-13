// SPDX-License-Identifier: BSD-3-Clause

package d

import (
	"fmt"
	"testing"
)

func TestFine(t *testing.T) {}

func Example() {
	fmt.Println("fine")
	// Output: fine
}

func Example_broken() {
	fmt.Println("got")
	// Output: want
}
