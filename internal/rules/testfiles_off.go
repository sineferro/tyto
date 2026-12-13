// SPDX-License-Identifier: BSD-3-Clause

//go:build !testhooks

package rules

import "errors"

func testFile(string) ([]byte, error) {
	return nil, errors.New("rules: no test rule files in this build")
}
