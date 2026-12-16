// SPDX-License-Identifier: BSD-3-Clause

package controller

import (
	"crypto/sha256"
	jsonv2 "encoding/json/v2"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"slices"
	"strings"
)

// The bounds on a multipart image: the parts, the head of a part, the parameters and an extension part, the targets the
// parameters name, and the room the form's own framing takes beside the image.
const (
	maxParts     = 4
	maxPartHead  = 8 << 10
	maxParamText = 4 << 10
	maxTargets   = 16
	maxTargetLen = 256
	maxBoundary  = 70
	maxFormType  = 256
	// headRoom is what the multipart reader may pull while it reads one part's head: the head, its read-ahead
	// and the delimiter before it, or the preamble before the first of them.
	headRoom = 2*maxPartHead + 1<<10
	// envelope is the most bytes a form may hold besides its image: what the parts' heads, the parameters and the
	// delimiters of four parts take, and a preamble, with room over.
	envelope = 64 << 10
)

// The ways an image cannot be read, none quoting what the client sent.
var (
	errImage    = errors.New("controller: an image that is no well formed upload")
	errTooLarge = errors.New("controller: an image over the bound")
	errTransfer = errors.New("controller: an image whose transfer broke")
)

// applyTimes are the words a form's parameters may name as when the update applies.
var applyTimes = []string{"Immediate", "OnReset", "AtMaintenanceWindowStart", "InMaintenanceWindowOnReset",
	"OnStartUpdateRequest", "OnTargetReset"}

// hashed is the SHA-256 of what r holds, which may be no more than max bytes, or the error r gave first.
func hashed(r io.Reader, max int64) (sum [32]byte, err error) {
	h := sha256.New()
	n, err := io.CopyBuffer(h, io.LimitReader(r, max+1), make([]byte, 32<<10))
	switch {
	case err != nil:
		return sum, err
	case n > max:
		return sum, errTooLarge
	}
	copy(sum[:], h.Sum(nil))
	return sum, nil
}

// pushed is the digest of a pushed image: any error reading it is the transfer's.
func pushed(r io.Reader, max int64) ([32]byte, error) {
	sum, err := hashed(r, max)
	if err != nil && err != errTooLarge {
		err = errTransfer
	}
	return sum, err
}

// roomed is a reader that gives at most room bytes while room is not negative, and notes the first error its source
// gives but the end of its stream, which no form can be read past.
type roomed struct {
	r    io.Reader
	room int64
	err  error
}

var errRoom = errors.New("controller: a part head past its room")

func (m *roomed) Read(p []byte) (int, error) {
	if m.room == 0 {
		return 0, errRoom
	}
	if m.room > 0 && int64(len(p)) > m.room {
		p = p[:m.room]
	}
	n, err := m.r.Read(p)
	if m.room > 0 {
		m.room -= int64(n)
	}
	if err != nil && err != io.EOF {
		m.err = err
	}
	return n, err
}

// formParams are the parameters a multipart update names that tyto reads: the resources it is for, and when it applies.
// Members it does not read, such as ForceUpdate or Oem, are let be: clients send them.
type formParams struct {
	Targets   []string `json:"Targets"`
	ApplyTime string   `json:"@Redfish.OperationApplyTime"`
}

func (p formParams) valid() bool {
	long := func(t string) bool { return len(t) > maxTargetLen }
	return len(p.Targets) <= maxTargets && !slices.ContainsFunc(p.Targets, long) &&
		(p.ApplyTime == "" || slices.Contains(applyTimes, p.ApplyTime))
}

// formImage is the SHA-256 of the file part of a multipart form of content type ctype that r holds, and the targets its
// parameters name, its parameters held to their form and each bound above. The digest is of the part's bytes as sent,
// whatever transfer encoding its head claims. A form may hold the parameters part and the file part once each, and parts
// of extension names, at most maxParts parts in all; the image may be no more than max bytes.
func formImage(r io.Reader, ctype string, max int64) (sum [32]byte, targets []string, err error) {
	media, args, err := mime.ParseMediaType(ctype)
	boundary := args["boundary"]
	if len(ctype) > maxFormType || err != nil || media != "multipart/form-data" || boundary == "" || len(boundary) > maxBoundary {
		return sum, nil, errImage
	}
	in := &roomed{r: r}
	form := multipart.NewReader(in, boundary)
	var haveFile, haveParams bool
	for parts := 0; ; parts++ {
		in.room = headRoom
		p, err := form.NextRawPart()
		in.room = -1
		switch {
		case in.err != nil:
			return sum, nil, errTransfer
		case err == io.EOF:
			if !haveFile {
				return sum, nil, errImage
			}
			return sum, targets, nil
		case err != nil || parts == maxParts || headSize(p.Header) > maxPartHead:
			return sum, nil, errImage
		}
		switch name := p.FormName(); {
		case name == "UpdateFile" && !haveFile:
			haveFile = true
			switch sum, err = hashed(p, max); {
			case errors.Is(err, errTooLarge):
				return sum, nil, err
			case err != nil:
				return sum, nil, partial(in, errImage)
			}
		case name == "UpdateParameters" && !haveParams:
			haveParams = true
			b, err := io.ReadAll(io.LimitReader(p, maxParamText+1))
			var fp formParams
			if err != nil || len(b) > maxParamText || jsonv2.Unmarshal(b, &fp) != nil || !fp.valid() {
				return sum, nil, partial(in, errImage)
			}
			targets = fp.Targets
		case strings.HasPrefix(name, "Oem") && !badToken(name):
			if n, err := io.Copy(io.Discard, io.LimitReader(p, maxParamText+1)); err != nil || n > maxParamText {
				return sum, nil, partial(in, errImage)
			}
		default:
			return sum, nil, errImage
		}
	}
}

// partial is err, unless the transfer itself broke, which it then is.
func partial(in *roomed, err error) error {
	if in.err != nil {
		return errTransfer
	}
	return err
}

// badToken says whether name is no extension name: it may hold only letters, digits and a few marks.
func badToken(name string) bool {
	return len(name) > maxTargetLen || strings.ContainsFunc(name, func(r rune) bool {
		letter, digit := r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z', r >= '0' && r <= '9'
		return !letter && !digit && r != '.' && r != '_' && r != '-'

	})
}

// headSize is the bytes a part's head holds, as its names and values and their framing.
func headSize(h map[string][]string) int {
	n := 0
	for k, vs := range h {
		for _, v := range vs {
			n += len(k) + len(v) + 4
		}
	}
	return n
}
