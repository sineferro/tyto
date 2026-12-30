// SPDX-License-Identifier: BSD-3-Clause

package capability_test

import (
	"errors"
	"reflect"
	"testing"

	"github.com/sineferro/libhootl/net/wire"
	"github.com/sineferro/roost/platform"
	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/controller/capability"
)

func TestCertificatesBuilt(t *testing.T) {
	const certs = sysAt + "/SecureBoot/Certificates"
	type collections = []platform.CertificateCollection
	src := func() neutral {
		n := capture()
		n[certs] = `{"Members":[{"@odata.id":"` + certs + `/1"}]}`
		n[certs+"/1"] = `{"CertificateString":"x"}`
		n[rootAt] = `{"CertificateService":{"@odata.id":"/service"}}`
		n["/service"] = `{"Actions":{"#CertificateService.ReplaceCertificate":{"target":"/replace"}}}`
		return n
	}
	one := platform.CertificateCollection{Collection: "{system}/SecureBoot/Certificates", Most: 2, Choice: "card.key",
		Answer: "task"}
	ctx := over(src())
	ctx.Source = answers{ctx.Source, 200, nil}
	got := built(t, ctx, platform.Capabilities{Certificates: &platform.Certificates{Collections: collections{one}}})
	want := []controller.CertificateCollection{{Path: certs, Most: 2, Component: "card", Choice: "key", Task: true}}
	if w := got.Writes(controller.Writes{}); !reflect.DeepEqual(w.Certificates, want) {
		t.Errorf("the writes have %+v, want %+v", w.Certificates, want)
	}
	for name, c := range map[string]struct {
		of    collections
		allow string
		ok    bool
	}{
		"as many as captured":       {collections{{Collection: certs, Most: 1}}, "", true},
		"fewer than captured":       {collections{{Collection: certs, Most: 0}}, "", false},
		"an Allow with POST":        {collections{{Collection: certs, Most: 1}}, "GET, POST", true},
		"an Allow without it":       {collections{{Collection: certs, Most: 1}}, "GET", false},
		"one not captured":          {collections{{Collection: certs + "/None", Most: 1}}, "", false},
		"one that is no collection": {collections{{Collection: certs + "/1", Most: 1}}, "", false},
		"one named in two forms":    {collections{one, {Collection: certs, Most: 1}}, "", false},
	} {
		ctx := over(src())
		var head []wire.Header
		if c.allow != "" {
			head = []wire.Header{{Name: "Allow", Value: c.allow}}
		}
		ctx.Source = answers{ctx.Source, 200, head}
		_, err := capability.New(ctx, platform.Capabilities{Certificates: &platform.Certificates{Collections: c.of}})
		if (err == nil) != c.ok || err != nil && !errors.Is(err, capability.ErrConfig) {
			t.Errorf("%s: New = %v, want taken %v", name, err, c.ok)
		}
	}
	both := platform.Capabilities{CertificateReplace: &platform.CertificateReplace{Certificate: certs + "/1"},
		Certificates: &platform.Certificates{Collections: collections{one}}}
	if _, err := capability.New(ctx, both); !errors.Is(err, capability.ErrConfig) {
		t.Errorf("New with the certificate that the service presents among them = %v, want it refused", err)
	}
	both.Certificates.Collections[0].Collection = mediaAt
	built(t, ctx, both)
}
