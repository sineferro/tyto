// SPDX-License-Identifier: BSD-3-Clause

package serve

import (
	"strconv"

	"github.com/sineferro/libhootl/api/endpoint"
	"github.com/sineferro/libhootl/process/watch"
	"github.com/sineferro/roost/program/config"
	"github.com/sineferro/roost/program/exit"
)

// adminSettings are what the user gave for the operator API. The rules for them are package endpoint's.
func adminSettings(eff config.Effective) (endpoint.Config, error) {
	c := endpoint.Config{Address: eff["admin-addr"].Val, Profiles: watch.Profiles()}
	for _, of := range []struct {
		name, called string
		to           *string
	}{{"admin-token", "TYTO_ADMIN_TOKEN", &c.Token}, {"admin-token-file", "--admin-token-file", &c.TokenFile},
		{"admin-read-token", "TYTO_ADMIN_READ_TOKEN", &c.ReadToken},
		{"admin-read-token-file", "--admin-read-token-file", &c.ReadTokenFile},
		{"admin-cert", "--admin-cert", &c.Cert}, {"admin-key", "--admin-key", &c.Key}} {
		v := eff[of.name]
		if *of.to = v.Val; v.From != "" && v.Val == "" {
			return c, exit.Usagef("%s is given, and is empty", of.called) // which would be as if it were not given
		}
	}
	c.InsecureFiles, _ = strconv.ParseBool(eff["insecure-files"].Val)
	return c, nil
}
