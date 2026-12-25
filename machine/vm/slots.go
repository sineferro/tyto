// SPDX-License-Identifier: BSD-3-Clause

package vm

import (
	"encoding/json"
	"fmt"
	"maps"
	"runtime"
	"slices"
	"strconv"
	"unicode/utf8"

	"github.com/sineferro/tyto/internal/unixsocket"
)

// MaxSlots is the most PCIe slots a VM has.
const MaxSlots = 8

// Slots is what the guest has in its PCIe slots, by their numbers, 1 to MaxSlots: the unix socket on which another program
// serves the slot's device by vfio-user. "%n" in it is the node's number once a node has it. Only Linux's program has them.
//
// The process that runs the host connects to each socket as it starts, so the device has its power from then until the process
// ends. The one that proves the settings has the ports alone, and one whose boot finds nothing has neither.
type Slots map[int]string

// slotDevice is the type of the program's device that another program serves.
const slotDevice = "vfio-user-pci"

// slotMemory is the name of the guest's memory where it has a device in a slot.
const slotMemory = "slotmem"

// Check says whether s can be used, with ErrSettings if not. Nobody need listen yet.
func (s Slots) Check() error {
	for n, path := range s {
		if runtime.GOOS != "linux" || n < 1 || n > MaxSlots || !socketPath(path) || !utf8.ValidString(path) {
			return ErrSettings
		}
	}
	return nil
}

// For is s as the node numbered index has it.
func (s Slots) For(index int) Slots {
	out := maps.Clone(s)
	for n, path := range out {
		out[n] = withNumber(path, index)
	}
	return out
}

// args give the guest a root port for each slot, and the device behind it where the process is to join them: one that does not
// leaves the other program without a guest that comes and goes. The device reads and writes the guest's memory, which has to be
// one that two processes can share.
func (s Slots) args(memory int, join bool) []string {
	if len(s) == 0 {
		return nil
	}
	args := []string{"-object", fmt.Sprintf("memory-backend-memfd,id=%s,size=%dM,share=on", slotMemory, memory),
		"-machine", "memory-backend=" + slotMemory}
	for _, n := range slices.Sorted(maps.Keys(s)) {
		port := "slot" + strconv.Itoa(n)
		args = append(args, "-device", fmt.Sprintf("pcie-root-port,id=%s,chassis=%d,slot=%d,x-speed=32,x-width=16", port, n, n)+
			guestPCI.option(slotPort, n-1))
		if join {
			type socket struct {
				Type string `json:"type"`
				Path string `json:"path"`
			}
			device, _ := json.Marshal(struct {
				Driver string `json:"driver"`
				ID     string `json:"id"`
				Bus    string `json:"bus"`
				Socket socket `json:"socket"`
			}{slotDevice, "slotdev" + strconv.Itoa(n), port, socket{"unix", s[n]}})
			args = append(args, "-device", string(device))
		}
	}
	return args
}

// absent are the slots whose sockets no program listens at.
func (s Slots) absent() []int {
	return slices.DeleteFunc(slices.Sorted(maps.Keys(s)), func(n int) bool { return unixsocket.Served(s[n]) })
}

// slotWithout is what Unmet says of a slot at whose socket no program is as the host starts, or is lost.
func slotWithout(n int) string { return fmt.Sprintf("slot %d with no program at its socket", n) }

// hasSlots says whether the program that p runs has the device that a slot takes.
func (p *proc) hasSlots() bool {
	types, _, _ := p.client.Query("qom-list-types", map[string]string{"implements": slotDevice}, "")
	var found []json.RawMessage
	return json.Unmarshal(types, &found) == nil && len(found) > 0
}
