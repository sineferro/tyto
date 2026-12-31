// SPDX-License-Identifier: BSD-3-Clause

package nodeapi

import "encoding/json"

// ScheduleFailed is the member of a node's validity that counts the entries of its schedule which failed.
const ScheduleFailed = "scheduleFailed"

// wrong is the members of a node's validity that count or list what went wrong in its run. All others say what is assumed, or
// what a log had no room for, and tyto itself does not yet say which are which.
var wrong = []string{"failures", ScheduleFailed, "solCharactersLost"}

// Wrong is how much went wrong in the node's run so far, by the member that has it, without those that have nothing.
func (s Status) Wrong() map[string]uint64 {
	var members map[string]json.RawMessage
	if json.Unmarshal(s.Validity, &members) != nil {
		return nil
	}
	all := map[string]uint64{}
	for _, name := range wrong {
		var count uint64
		var list []json.RawMessage
		if json.Unmarshal(members[name], &list) == nil {
			count = uint64(len(list))
		} else if json.Unmarshal(members[name], &count) != nil {
			continue
		}
		if count > 0 {
			all[name] = count
		}
	}
	return all
}
