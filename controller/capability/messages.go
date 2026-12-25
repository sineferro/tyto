// SPDX-License-Identifier: BSD-3-Clause

package capability

import (
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/sineferro/roost/platform"
	dmtf "github.com/sineferro/roost/platform/registry"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/controller/update"
)

// saying is what is known of each message that a Task of p's updates may show: its text as p states it, or as the registry
// that the capture src holds does, and its arguments as p states them. A text with a place that no argument fills is not
// known, and one with no place is known to have no arguments.
func saying(src controller.Recorded, p *platform.FirmwareUpdate) map[string]update.Said {
	texts := registered{src: src, read: map[string]map[string]string{}}
	out := map[string]update.Said{}
	for _, id := range p.TaskMessages() {
		stated := p.Task.Messages[id]
		said := update.Said{Args: slices.Clone(stated.MessageArgs)}
		text := stated.Message
		if text == "" {
			text = texts.text(id)
		}
		if full, ok := filled(text, stated.MessageArgs); ok && text != "" {
			said.Text, said.Args = full, append([]string{}, said.Args...)
		}
		if said.Text != "" || said.Args != nil {
			out[id] = said
		}
	}
	return out
}

// unsaid remarks on each message that p names for a Task and that says gives no text of.
func unsaid(p *platform.FirmwareUpdate, says map[string]update.Said) []string {
	named := *p
	named.Fetch = nil // as p does not name the message that a failed fetch then ends in
	var out []string
	for _, id := range named.TaskMessages() {
		if says[id].Text == "" {
			out = append(out, "names the task message "+id+", and neither it nor a registry of its capture gives a text "+
				"for that with each of its places filled, so that a task shows it with no Message: give its text in the set's "+
				"task.messages")
		}
	}
	return out
}

// place is where an argument goes in a message's text: the first at %1.
var place = regexp.MustCompile(`%[1-9][0-9]*`)

// filled is text with args in its places, and whether there is one for each.
func filled(text string, args []string) (string, bool) {
	ok := true
	out := place.ReplaceAllStringFunc(text, func(at string) string {
		n, err := strconv.Atoi(at[1:])
		if err != nil || n > len(args) {
			ok = false
			return at
		}
		return args[n-1]
	})
	return out, ok
}

// registered are the texts of the message registries that src holds, each registry read once, by its name and version.
type registered struct {
	src  controller.Recorded
	read map[string]map[string]string
}

// maxText is the most bytes of a registry's text of one message that is taken.
const maxText = 4 << 10

// text is what the registry that id names says of its message: the one the capture holds, else the DMTF's own for a Base
// message; "" for none.
func (r registered) text(id string) string {
	parts := strings.Split(id, ".")
	if len(parts) < 4 {
		return ""
	}
	// A message's id may give its registry's version to the patch, which the registry's own name may leave out.
	name, message := strings.Join(parts[:3], "."), parts[len(parts)-1]
	texts, seen := r.read[name]
	if !seen {
		texts = r.held(name)
		r.read[name] = texts
	}
	if t := texts[message]; t != "" || texts != nil {
		return t
	}
	if parts[0] == "Base" && parts[1] == "1" {
		m, _ := dmtf.Lookup(message)
		return m.Text
	}
	return ""
}

// held are the texts of the messages of the registry name, as its prefix, major and minor version, by message; nil where the
// capture holds no such registry, or not whole.
func (r registered) held(name string) map[string]string {
	files, _ := members(r.src, "/redfish/v1/Registries")
	for _, at := range files {
		var file struct {
			Registry string
			Location []location
		}
		if !body(r.src, at, &file) || file.Registry != name && !strings.HasPrefix(file.Registry, name+".") {
			continue
		}
		var doc struct {
			Messages map[string]struct{ Message string }
		}
		i := slices.IndexFunc(file.Location, func(l location) bool { return l.URI != "" })
		if i < 0 || !body(r.src, file.Location[i].URI, &doc) || doc.Messages == nil {
			continue
		}
		out := map[string]string{}
		for m, said := range doc.Messages {
			if len(said.Message) <= maxText {
				out[m] = said.Message
			}
		}
		return out
	}
	return nil
}
