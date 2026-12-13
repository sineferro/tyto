// SPDX-License-Identifier: BSD-3-Clause

package capture

import (
	"cmp"
	"encoding/json/jsontext"
	"strings"

	"github.com/sineferro/tyto/internal/redfish"
)

// picked are the targets a crawl's bodies offer the probes, each the first of its kind in the order read: the
// relay's GPU and the GPU's Ports apart from any system's, since the relay's is preferred. relays are the path
// prefixes of the systems the family names as relays.
type picked struct {
	relays                           []string
	gpu, relayGPU, ports, relayPorts string
	sensors, many, one               string
}

// consider takes what the probes need from the body of the resource at path, which doc is.
func (p *picked) consider(path string, doc redfish.Doc, body []byte) {
	first := func(to *string, v string) { *to = cmp.Or(*to, v) }
	if strings.HasPrefix(doc.Type, "#SensorCollection.") {
		first(&p.sensors, path)
	}
	switch {
	case doc.Members >= 2:
		first(&p.many, path)
	case doc.Members == 1:
		first(&p.one, path)
	}
	if !strings.HasPrefix(doc.Type, "#Processor.") || !isGPU(body) {
		return
	}
	ports := ""
	for _, l := range doc.Links {
		if l.Pointer == "/Ports/@odata.id" {
			ports = l.Raw
		}
	}
	first(&p.gpu, path)
	first(&p.ports, ports)
	for _, r := range p.relays {
		if strings.HasPrefix(path, r) {
			first(&p.relayGPU, path)
			first(&p.relayPorts, ports)
			break
		}
	}
}

// isGPU says whether the object in body has a top-level ProcessorType of exactly GPU. A body that names the member
// twice, or in another case, is none.
func isGPU(body []byte) bool {
	var top struct{ ProcessorType string }
	return redfish.Strict(body, len(body), &top) == nil && top.ProcessorType == "GPU"
}

// rootCollections are the Systems and Chassis collections a service root's body names, each by the @odata.id of its link.
// A root that is not read strictly names neither, and a member that is no link names none.
func rootCollections(body []byte) (systems, chassis string) {
	var top struct{ Systems, Chassis jsontext.Value }
	if redfish.Strict(body, len(body), &top) != nil {
		return "", ""
	}
	id := func(v jsontext.Value) string {
		var link struct {
			ID string `json:"@odata.id"`
		}
		if redfish.Strict(v, len(v), &link) != nil {
			return ""
		}
		return link.ID
	}
	return id(top.Systems), id(top.Chassis)
}
