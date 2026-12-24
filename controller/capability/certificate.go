// SPDX-License-Identifier: BSD-3-Clause

package capability

import (
	"encoding/json"

	"github.com/sineferro/roost/platform"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/machine"
)

// certificateString is where a certificate resource holds its certificate.
const certificateString = "/CertificateString"

// certified is the certificate-replace capability: the certificate the Redfish service presents, at path, replaced by
// the certificate service's action at replace.
type certified struct {
	path, replace string
}

func buildCertified(s *Set, b *building, caps platform.Capabilities) error {
	path, err := b.resolved(caps.CertificateReplace.Certificate)
	if err != nil {
		return err
	}
	var c struct{ CertificateString *string }
	var root struct{ CertificateService ref }
	var svc struct {
		Actions struct {
			Replace struct {
				Target string `json:"target"`
			} `json:"#CertificateService.ReplaceCertificate"`
		}
	}
	if !body(b.ctx.Source, path, &c) || c.CertificateString == nil || !body(b.ctx.Source, "/redfish/v1", &root) ||
		!body(b.ctx.Source, root.CertificateService.ID, &svc) || svc.Actions.Replace.Target == "" {
		return ErrConfig
	}
	s.parts = append(s.parts, &certified{path: path, replace: svc.Actions.Replace.Target})
	s.certificate = controller.Place{Path: path, Pointer: certificateString}
	return nil
}

func (c *certified) claims() []controller.Place {
	return []controller.Place{{Path: c.path, Pointer: certificateString}}
}

func (c *certified) properties(out map[controller.Place]controller.WriteRule) {
	out[controller.Place{Path: c.path, Pointer: certificateString}] = controller.WriteRule{Class: controller.WriteActed}
}

func (*certified) shown(string, machine.Instant) []controller.Property { return nil }

// action replaces the certificate the service presents, which the request names, with the one it gives and its key:
// the certificate is kept to be read back, and both are served from then on. A refusal quotes no parameter: a client
// may have put its key in any of them.
func (c *certified) action(path string, props []controller.Property) controller.ActionOutcome {
	if path != c.replace {
		return controller.ActionOutcome{}
	}
	var bundle, typ, uri string
	for _, p := range props {
		var at *string
		switch p.Pointer {
		case "/CertificateString":
			at = &bundle
		case "/CertificateType":
			at = &typ
		case "/CertificateUri/@odata.id":
			at = &uri
		default:
			return controller.ActionOutcome{Verdict: controller.Malformed}
		}
		if p.Value[0] != '"' || json.Unmarshal(p.Value, at) != nil {
			name := p.Pointer[1:]
			if at == &uri {
				name = "CertificateUri"
			}
			return controller.ActionOutcome{Verdict: controller.TypeError, Property: name, Secret: true}
		}
	}
	switch {
	case typ != "PEM":
		return controller.ActionOutcome{Verdict: controller.NotInList, Property: "CertificateType", Secret: true}
	case uri != c.path:
		return controller.ActionOutcome{Verdict: controller.NotInList, Property: "CertificateUri", Secret: true}
	}
	sv, err := controller.ParseServiceCertificate([]byte(bundle))
	if err != nil {
		return controller.ActionOutcome{Verdict: controller.FormatError, Property: "CertificateString", Secret: true}
	}
	return controller.ActionOutcome{Verdict: controller.Passed, Serve: sv,
		Keep: []controller.StoredValue{{Place: controller.Place{Path: c.path, Pointer: certificateString},
			Value: quoted(sv.Certs)}}}
}
