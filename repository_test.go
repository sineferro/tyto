// SPDX-License-Identifier: BSD-3-Clause

package main_test

import (
	"testing"

	"github.com/sineferro/libhootl/testing/repocheck"
)

func TestEveryFileNamesItsLicense(t *testing.T) { repocheck.Open(t, ".").SPDX(t, "BSD-3-Clause") }

// make check runs every step of CI, but for these.
func TestWorkflows(t *testing.T) {
	repocheck.Open(t, ".").Workflows(t, repocheck.Workflows{
		Skip: map[string]string{
			"container.yml":   "it only publishes the image of a release",
			"integration.yml": "it needs checkouts of other projects and virtual machines",
			"release.yml":     "it only publishes a release",
		},
		Except: map[string]string{
			"make profile":                          "it measures, and judges nothing",
			"make -k -j2 -O ${{ matrix.journeys }}": "it needs virtual machines and firmware images",
			"make journeys":                         "it needs a virtual machine",
			"make test-container":                   "it needs containers",
			"does the change have code":             "it is of a pull request on GitHub",
			"install ipmitool":                      "it sets up the runner",
			"the QEMU of the guest":                 "it sets up the runner",
			"the QEMU and the images":               "it sets up the runner",
		},
		RollUp: "verdict",
	})
}
