// SPDX-License-Identifier: BSD-3-Clause

package strictjson_test

import (
	"strings"
	"testing"
	"time"

	"github.com/sineferro/tyto/internal/format/strictjson"
)

// TestDecodeNeverQuotesInput holds that a line the decoder refuses is refused in fixed words, as the checks refuse
// one: the JSON library's own words quote member names, numbers, times and bytes of what it read.
func TestDecodeNeverQuotesInput(t *testing.T) {
	for name, line := range map[string]string{
		"an unknown member":   `{"seq":1,"SECRET-VALUE":1}`,
		"a number too large":  `{"seq":98765432109876543210987}`,
		"a time":              `{"start":"SECRET-VALUE"}`,
		"a byte out of place": "{\"seq\":1\x01}",
		"a control character": "{\"phase\":\"SECRET\x01VALUE\"}",
	} {
		var into struct {
			Seq   int       `json:"seq"`
			Start time.Time `json:"start"`
			Phase string    `json:"phase"`
		}
		err := strictjson.Decode([]byte(line), &into)
		switch {
		case err == nil:
			t.Errorf("%s: accepted", name)
		case strings.Contains(err.Error(), "SECRET"), strings.Contains(err.Error(), "98765"),
			strings.Contains(err.Error(), "\x01"), strings.Contains(err.Error(), `\x01`):
			t.Errorf("%s: an error that quotes the input: %v", name, err)
		}
	}
}
