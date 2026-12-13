// SPDX-License-Identifier: BSD-3-Clause

package capture

import (
	"bytes"
	"compress/gzip"
	"errors"
	"io"
	"testing"

	"github.com/sineferro/tyto/internal/wire"
)

// FuzzDecoded holds that a coded body reads to no more than its bound, whatever its bytes, and ends short only with
// the error that says why, one the run tells apart.
func FuzzDecoded(f *testing.F) {
	var gz bytes.Buffer
	w := gzip.NewWriter(&gz)
	_, _ = w.Write([]byte(`{"a":"fake-pass"}`))
	_ = w.Close()
	f.Add("gzip", gz.Bytes(), int64(64))
	f.Add("gzip", gz.Bytes(), int64(3))
	f.Add("deflate", []byte{0x78, 0x9c, 0x03, 0x00, 0x00, 0x00, 0x00, 0x01}, int64(8))
	f.Add("deflate", []byte("not deflate"), int64(8))
	f.Add("gzip", []byte{}, int64(8))
	f.Fuzz(func(t *testing.T, coding string, body []byte, limit int64) {
		if coding != "gzip" {
			coding = "deflate"
		}
		limit = max(0, limit%(1<<16))
		d := decodedOf(coding, bytes.NewReader(body), limit)
		got, err := io.ReadAll(io.LimitReader(d, 1<<20))
		switch {
		case err != d.err:
			t.Fatalf("the read ended with %v, but for %v", err, d.err)
		case int64(len(got)) > limit:
			t.Fatalf("it read %d bytes past a bound of %d", len(got), limit)
		case err != nil && !errors.Is(err, errCoding) && !errors.Is(err, wire.ErrBodyOver):
			t.Fatalf("it ended for %v", err)
		}
	})
}
