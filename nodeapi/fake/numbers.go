// SPDX-License-Identifier: BSD-3-Clause

package fake

import (
	"encoding/json/v2"
	"maps"
	"slices"
	"strings"

	"github.com/sineferro/roost/platform/statekey"

	"github.com/sineferro/tyto/nodeapi"
)

type (
	numbersBody struct {
		Parts     map[string]map[string]string   `json:"parts,omitempty"`
		Resources map[string]map[string]string   `json:"resources,omitempty"`
		Waiting   map[string]map[string][]string `json:"waiting,omitempty"`
	}
	baselineBody struct {
		Again bool `json:"again"`
	}
)

// pointers is where a resource shows the numbers that an act names there.
var pointers = map[string]string{"mac": "/MACAddress", "serial": "/SerialNumber", "part-number": "/PartNumber", "uuid": "/UUID"}

func (b numbersBody) shaped() bool {
	all := append(slices.Collect(maps.Values(b.Parts)), slices.Collect(maps.Values(b.Resources))...)
	return len(all) > 0 && !slices.ContainsFunc(all, func(of map[string]string) bool { return len(of) == 0 })
}

// renumber gives the parts that are in other numbers, all of them or none. The GUID of a port that is made from its MAC address
// follows one that changes, and no other address does.
func (n *Node) renumber(b numbersBody) answer {
	stated := map[string]string{}
	for part, numbers := range b.Parts {
		for name, text := range numbers {
			stated[statekey.Quantity(part+"."+name).String()] = text
		}
	}
	for path, numbers := range b.Resources {
		for name, text := range numbers {
			stated[n.cfg.Shows[path+"#"+pointers[name]]] = text
		}
	}
	had, changed := n.held(), map[string]string{}
	for key, text := range stated {
		_, kind, _ := statekey.Key(key).Identity()
		switch was, has := had[key]; {
		case has && text == was:
		case !has, kind.Fits(was, text) != nil:
			return invalid
		default:
			changed[key] = text
		}
	}
	for key := range had {
		part, kind, port := statekey.Key(key).Identity()
		if _, is := stated[key]; !is && kind == statekey.PortGUIDKind {
			if text := madeFrom(had, key, statekey.MAC(part, port), changed); text != "" {
				changed[key] = text
			}
		}
	}
	for _, key := range slices.Sorted(maps.Keys(changed)) {
		n.put(key, nodeapi.Value{Text: changed[key]})
		if part, _, _ := statekey.Key(key).Identity(); !n.frozen && !n.renewed[part] {
			n.first[key] = changed[key]
		}
	}
	if len(changed) > 0 {
		n.seq++ // as for a new part
	}
	body, _ := json.Marshal(n.numbers())
	return answer{status: 200, body: string(body)}
}

// held is the numbers of the parts now, by key.
func (n *Node) held() map[string]string {
	all := map[string]string{}
	for key := range n.cfg.Numbers {
		all[key] = n.state[key].Text
	}
	return all
}

func (n *Node) numbers() any {
	all := numbersBody{Parts: map[string]map[string]string{}}
	for key, text := range n.held() {
		part, name, _ := strings.Cut(statekey.Key(key).Name(), ".")
		if all.Parts[part] == nil {
			all.Parts[part] = map[string]string{}
		}
		all.Parts[part][name] = text
	}
	return all
}

// places is where Redfish shows the numbers.
func (n *Node) places() any {
	type row struct {
		Controller string `json:"controller"`
		Path       string `json:"path"`
		Pointer    string `json:"pointer"`
		Key        string `json:"key"`
	}
	rows := []row{}
	for _, at := range slices.Sorted(maps.Keys(n.cfg.Shows)) {
		path, pointer, _ := strings.Cut(at, "#")
		rows = append(rows, row{"bmc", path, pointer, n.cfg.Shows[at]})
	}
	return map[string]any{"redfish": rows}
}

// baseline has the numbers of now be those that its parts started with.
func (n *Node) baseline(b baselineBody) answer {
	if n.frozen && !b.Again {
		return answer{status: 409, reason: "baseline-frozen"}
	}
	n.first, n.renewed, n.frozen = n.held(), map[string]bool{}, true
	return done
}
