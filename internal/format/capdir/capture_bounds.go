// SPDX-License-Identifier: BSD-3-Clause

package capdir

import (
	"errors"
	"os"

	"github.com/sineferro/tyto/internal/atrest"
)

const (
	// DefaultTotal is the most bytes a capture directory's files and bodies total for a reader that holds them,
	// unless its operator raises it.
	DefaultTotal = 4 << 30
	// DefaultBody is the most bytes such a reader holds of one body, the capture tool's default largest body,
	// whatever capture.json records past it, unless its operator raises it.
	DefaultBody = 64 << 20
)

// The bounds of a capture directory the capture tool does not set itself: its lines past any request limit, the
// headers of one list of one line and of every line, one header's bytes, volatile.json's bytes, the share of the
// total the decoded lines may hold, and the lines of links.jsonl.
const (
	maxCaptureLines = 1 << 20
	maxLineHeaders  = 4096
	maxListHeaders  = 1 << 21
	// A header is one wire line of at most 64 KiB, each byte of it written as at most four.
	maxHeader   = 4 * 64 << 10
	maxVolatile = 16 << 20
	heldShare   = 16
	// Four runs at the capture tool's default link limit.
	maxCaptureLinks = 1 << 21
)

// ReadCapture reads capture.json of the directory root is open on, refused as Open refuses it.
func ReadCapture(root *os.Root) (Capture, error) {
	data, err := atrest.ReadRegular(root, "capture.json", MaxLine)
	if err != nil {
		return Capture{}, in("capture.json", err)
	}
	return parseCapture(data)
}

// CaptureBounds bound a capture directory whose capture.json records c by what the capture tool writes under c's
// limits, its files and bodies to total bytes in all, and what its lines hold once decoded to a sixteenth of that.
// capture.json is the directory's own word, so each bound has a ceiling of its own.
func CaptureBounds(c Capture, total int64) Bounds {
	lines := maxCaptureLines
	if n := c.Limits.MaxRequests; n > 0 {
		// Past its request limit a run writes only session DELETEs: its logout, a relogin's, and one for each earlier
		// run's session.
		runs := max(1, len(c.Runs))
		lines = min(n+runs*(runs+2), maxCaptureLines)
	}
	return Bounds{Bytes: total, Lines: lines, Headers: maxLineHeaders, Header: maxHeader, AllHeaders: 2 * maxListHeaders,
		ListHeaders: maxListHeaders, Volatile: maxVolatile, Held: total / heldShare, Links: maxCaptureLinks}
}

// BodyLimit is the most bytes one body of a directory recording c holds: the limit c records, if any, but no more
// than ceiling.
func BodyLimit(c Capture, ceiling int64) int64 {
	if n := c.Limits.MaxBody; n > 0 {
		return min(n, ceiling)
	}
	return ceiling
}

// OpenCapture opens the capture directory at path under CaptureBounds of its capture.json and total, read through
// one root, which Close releases.
func OpenCapture(path string, total int64) (*Dir, error) {
	root, err := os.OpenRoot(path)
	if err != nil {
		return nil, err
	}
	c, err := ReadCapture(root)
	if err != nil {
		return nil, errors.Join(err, root.Close())
	}
	d, err := OpenRoot(root, CaptureBounds(c, total))
	if err != nil {
		return nil, errors.Join(err, root.Close())
	}
	d.borrowed = false
	return d, nil
}
