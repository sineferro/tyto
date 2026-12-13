// SPDX-License-Identifier: BSD-3-Clause

package record

import (
	"bytes"
	"strings"
	"testing"

	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/internal/credential"
	"github.com/sineferro/tyto/internal/logx"
	"github.com/sineferro/tyto/internal/wire"
)

// A header a trace redacts is one the run's log never carries either: both read the one list in credential.
func TestLogRedactsEveryCredentialHeader(t *testing.T) {
	names := append(append([]string{}, credential.Headers...), credential.Challenges...)
	for _, name := range names {
		var out bytes.Buffer
		log := logx.New(&out, clock.Real(), "record", "local", "record", secrets)
		log.Info("sent", "head", wire.Header{Name: name, Value: "PLANTED-VALUE"}, strings.ToLower(name), "PLANTED-VALUE")
		if strings.Contains(out.String(), "PLANTED-VALUE") {
			t.Errorf("the log carries the value of %s: %s", name, out.String())
		}
	}
	var out bytes.Buffer
	logx.New(&out, clock.Real(), "record", "local", "record", secrets).Info("sent", "Accept", "application/json")
	if !strings.Contains(out.String(), "application/json") {
		t.Errorf("a header that is no credential is redacted too: %s", out.String())
	}
}
