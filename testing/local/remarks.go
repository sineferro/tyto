// SPDX-License-Identifier: BSD-3-Clause

package local

import (
	"slices"
	"strings"
)

const invented = ": every number is invented"

// Remarks are what a check says of tyto's test roost as it is, as Fold tells them.
var Remarks = []string{
	"platforms/gpu-node/hardware.yaml" + invented,
	"platforms/liquid-tray/hardware.yaml" + invented,
	"platforms/sealed-cdu/hardware.yaml: /physics: has no numbers for what the streams of layout.yaml pass: exchanger",
	"platforms/sealed-cdu/hardware.yaml" + invented,
	"platforms/sealed-leaf/hardware.yaml: /physics: has no numbers for what the streams of layout.yaml pass: " +
		"asic, fan1, fan2, fan3, fan4, psu1, psu2",
	"platforms/sealed-leaf/hardware.yaml" + invented,
	"platforms/sealed-cdu/layout.yaml: no place is given for controls",
	"platforms/sealed-leaf/layout.yaml: no place is given for controls",
	"racks/sealed-door-rack.yaml" + invented,
	"racks/sealed-own-rack.yaml" + invented,
	"racks/sealed-rack.yaml" + invented,
	"racks/sealed-tray-rack.yaml" + invented,
	"racks/small-server-rack.yaml" + invented,
	"racks/small-tray-rack.yaml" + invented,
	"halls/sealed.yaml" + invented,
	"halls/small.yaml" + invented,
	"devices/node.yaml" + invented,
	"devices/tray.yaml" + invented,
	"plants/chain.yaml" + invented,
	"plants/generator.yaml" + invented,
	"plants/generator.yaml: /stands: nothing is said to stand at c/1 of the hall small",
	"plants/sealed.yaml" + invented,
}

// Fold tells once for each file that it has invented numbers, however many places of it the lines name, so that an
// expectation does not follow what is added to a file whose numbers are invented already.
func Fold(lines []string) []string {
	folded := make([]string, len(lines))
	for i, line := range lines {
		folded[i] = line
		if file, _, ok := strings.Cut(line, ": "); ok && strings.HasSuffix(line, invented) {
			folded[i] = file + invented
		}
	}
	return slices.Compact(folded)
}
