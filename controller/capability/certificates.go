// SPDX-License-Identifier: BSD-3-Clause

package capability

import (
	"net/http"
	"slices"
	"strings"

	"github.com/sineferro/roost/platform"
	"github.com/sineferro/tyto/controller"
)

// buildCertificates takes the collections that clients post certificates to, each as the capture holds it, with room for what it
// lists. The certificate that the service presents is of none of them, for one posted beside it would not be presented.
func buildCertificates(s *Set, b *building, caps platform.Capabilities) error {
	for _, c := range caps.Certificates.Collections {
		at, err := b.resolved(c.Collection)
		if err != nil {
			return err
		}
		var coll struct{ Members *[]ref }
		res, _ := b.ctx.Source.Captured(at)
		if !body(b.ctx.Source, at, &coll) || coll.Members == nil || len(*coll.Members) > c.Most ||
			allowed(res.Header) && !controller.Allows(res.Header, http.MethodPost) ||
			strings.HasPrefix(s.certificate.Path, at+"/") ||
			slices.ContainsFunc(s.certificates, func(o controller.CertificateCollection) bool { return o.Path == at }) {
			return ErrConfig
		}
		part, choice, _ := strings.Cut(c.Choice, ".")
		s.certificates = append(s.certificates, controller.CertificateCollection{Path: at, Most: c.Most, Component: part,
			Choice: choice, Task: c.Answer == platform.CertificateTask})
	}
	return nil
}
