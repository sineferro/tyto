// SPDX-License-Identifier: BSD-3-Clause

package stubbmc

import (
	"net/http"
	"strings"

	"github.com/sineferro/tyto/internal/wire"
)

func (a *Auth) authorised(headers []wire.Header) bool {
	v, ok := headerValue(headers, "Authorization")
	if !ok {
		return false
	}
	user, pass, ok := (&http.Request{Header: http.Header{"Authorization": {v}}}).BasicAuth()
	return ok && user == a.User && pass == a.Password
}

func headerValue(headers []wire.Header, name string) (string, bool) {
	for _, h := range headers {
		if strings.EqualFold(h.Name, name) {
			return h.Value, true
		}
	}
	return "", false
}

// hasToken reports whether any name header lists token, the way Connection lists "close".
func hasToken(headers []wire.Header, name, token string) bool {
	for _, h := range headers {
		if !strings.EqualFold(h.Name, name) {
			continue
		}
		for _, t := range strings.Split(h.Value, ",") {
			if strings.EqualFold(strings.TrimSpace(t), token) {
				return true
			}
		}
	}
	return false
}
