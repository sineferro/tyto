// SPDX-License-Identifier: BSD-3-Clause

package machines

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sineferro/tyto/platform"
	"github.com/sineferro/tyto/platform/answerer"
	"github.com/sineferro/tyto/platform/profile"
	"github.com/sineferro/tyto/testing/testkit"
)

// The paths of the test roost's relay machine: its system and the processors of its relayed system, each accelerator
// with its ports.
const (
	QrySystem  = "/redfish/v1/Systems/1"
	QryRelayed = "/redfish/v1/Systems/Board_0"
	QryCPUs    = QrySystem + "/Processors"
)

// QryAccel is the path of accelerator n of the relayed system.
func QryAccel(n int) string { return fmt.Sprintf("%s/Processors/Accel_%d", QryRelayed, n) }

// QryLinkSet is the path of the ports of accelerator n.
func QryLinkSet(n int) string { return QryAccel(n) + "/Ports" }

// RelaySet is the file, in the relay machine's platform tree, that holds the BMC's stated settings.
const RelaySet = "platforms/relay/controllers/bmc/L1.yaml"

// PinnedReading is a sensor reading no machine of the test roost reports on its own.
const PinnedReading = "77.7"

// EditedRoost is a copy of m's roost, its families and the platform tree m names, that edit has changed in the tree.
func (m *M) EditedRoost(t *testing.T, edit func(tree string)) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "roost")
	for _, name := range []string{"roost.yaml", "families", "platforms/" + m.Machine.Platform} {
		at := filepath.Join(dir, filepath.FromSlash(name))
		testkit.Must(t, os.MkdirAll(filepath.Dir(at), 0o700))
		if name == "roost.yaml" {
			data, err := os.ReadFile(filepath.Join(m.Roost, name))
			testkit.Must(t, err)
			testkit.Must(t, os.WriteFile(at, data, 0o600))
			continue
		}
		testkit.Must(t, os.CopyFS(at, os.DirFS(filepath.Join(m.Roost, filepath.FromSlash(name)))))
	}
	edit(filepath.Join(dir, "platforms", m.Machine.Platform))
	return dir
}

// RelayAnswerer is the id of the controller m's family relays, as the answerer names it.
func (m *M) RelayAnswerer(t testing.TB) answerer.ID {
	t.Helper()
	return answerer.ID(m.RelayID(t))
}

// NotReady is the not-ready answer the machine's family gives its relay.
func (m *M) NotReady(t testing.TB) []byte {
	t.Helper()
	p, _ := m.Families(t).Select(profile.Key{Family: m.Machine.Family})
	body := p.Relays[string(m.RelayAnswerer(t))].NotReady.V
	if body == "" {
		t.Fatalf("the family %s gives its relay no not-ready answer", m.Machine.Family)
	}
	return []byte(body)
}

// Sensor is the path of the first sensor of m's BMC, and the signal pl has drive its reading.
func (m *M) Sensor(t *testing.T, pl *platform.Platform) (path, signal string) {
	t.Helper()
	path = m.Path("Sensor", 0)
	return path, SignalAt(t, pl, path+"#/Reading")
}

// SignalAt is the signal the platform states for the value at place, a path and a pointer joined by "#".
func SignalAt(t *testing.T, pl *platform.Platform, place string) string {
	t.Helper()
	for _, set := range pl.Sets {
		for _, row := range set.Stated {
			if signal, ok := strings.CutPrefix(row.Source, "q:"); ok && row.At == place {
				return signal
			}
		}
	}
	t.Fatalf("the platform states no signal for %s", place)
	return ""
}
