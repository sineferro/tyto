// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package rules

import "embed"

//go:embed testfiles/*.yaml
var testFiles embed.FS

// testFile is a rule file only a test build ships, so tests can add rules no release carries.
func testFile(name string) ([]byte, error) { return testFiles.ReadFile("testfiles/" + name + ".yaml") }
