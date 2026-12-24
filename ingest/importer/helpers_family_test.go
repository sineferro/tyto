// SPDX-License-Identifier: BSD-3-Clause

package importer_test

import (
	"testing/fstest"

	"github.com/sineferro/roost/platform/answerer"
	"github.com/sineferro/roost/platform/profile"
	"github.com/sineferro/tyto/ingest/importer"
)

// markedFamily is the crafted family the literal captures are read by: the rules no family of the test roost gives. It
// tells two controllers apart by a bare answer and by a generated one, and reads an image name, a model and a board for
// its key, so a case needs no family of a machine.
const markedFamily = "marked"

// imagePattern cuts an image name into the parts of an image key, as the crafted family's key names them.
const imagePattern = `^fw-(?P<line>[a-z0-9]+(?:-[a-z0-9]+)*)-(?P<channel>[A-Z]{3})-` +
	`(?P<version>[0-9]+(?:\.[0-9]+)+)(?:\+[a-z0-9]*)?\.img$`

// relayCtl is the id of the controller the crafted families relay.
const relayCtl answerer.ID = "satellite"

const markedYAML = `apiVersion: tyto/v1
kind: Family
baseline: dmtf
fingerprint:
  controllers:
    bmc: {etag: 24, bare: true, charset: true, pragma: false}
    ` + string(relayCtl) + `: {etag: 10, charset: false, pragma: true}
  generated: {pathContains: /RELAY_}
roles:
  system: /redfish/v1/Systems/1
  chassis: /redfish/v1/Chassis/1
  image: /redfish/v1/UpdateService/FirmwareInventory/BMC
  relaymgr: /redfish/v1/Managers/Board_0
key:
  image:
    role: image
    pointer: /Oem/Vendor/ImageName
    pattern: '` + imagePattern + `'
  model: {role: system, pointer: /Model}
  board: {role: chassis, pointer: /Model}
  relays:
    ` + string(relayCtl) + `: {role: relaymgr, pointer: /FirmwareVersion, pattern: '^SAT-(?P<version>L[0-9]+)$'}
aliases: {sensorNumber: /Oem/Vendor/SensorNumber}
`

var markedTable = func() profile.Table {
	t, err := profile.Families(fstest.MapFS{markedFamily + ".yaml": {Data: []byte(markedYAML)}})
	if err != nil {
		panic("the crafted family does not load")
	}
	return t
}()

// byMarked reads a capture by the crafted family.
func byMarked() importer.Options {
	return importer.Options{Family: markedFamily, Families: markedTable}
}

// withTable is opts, holding the crafted family where it holds no families of its own.
func withTable(opts importer.Options) importer.Options {
	if opts.Families.Defaults == nil {
		opts.Families = markedTable
	}
	return opts
}
