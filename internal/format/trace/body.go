// SPDX-License-Identifier: BSD-3-Clause

package trace

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"

	"github.com/sineferro/tyto/internal/atrest"
)

// ErrBody is the refusal of a body that is not the sidecar its line records.
var ErrBody = errors.New("trace: a body is not as its line says")

// ReadBody reads the sidecar of b, a body stored whole, from root, which holds the trace. It reads at most most bytes
// of a regular file with one name, as the files of a capture directory are read, and refuses with ErrBody a file
// whose length or SHA-256 is not the one b records, or that cannot be read as one; a file longer than b says is
// refused with atrest.ErrLimit. Nothing of b's text is in an error.
func ReadBody(root *os.Root, b *Body, most int64) ([]byte, error) {
	if b == nil || b.File == "" || b.Stored != b.Len || b.Len > most {
		return nil, ErrBody
	}
	data, err := atrest.ReadRegular(root, b.File, b.Len)
	if errors.Is(err, atrest.ErrLimit) {
		return nil, err
	}
	if err != nil {
		return nil, ErrBody
	}
	if sum := sha256.Sum256(data); int64(len(data)) != b.Len || hex.EncodeToString(sum[:]) != b.SHA256 {
		return nil, ErrBody
	}
	return data, nil
}
