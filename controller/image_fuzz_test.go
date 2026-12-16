// SPDX-License-Identifier: BSD-3-Clause

package controller

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"slices"
	"strings"
	"testing"
	"testing/iotest"
)

const (
	fuzzBoundary = "tytob"
	fuzzType     = "multipart/form-data; boundary=" + fuzzBoundary
	fuzzMax      = 1 << 12
)

func formOf(parts ...[2]string) []byte {
	var b strings.Builder
	for _, p := range parts {
		b.WriteString("--" + fuzzBoundary + "\r\n" + p[0] + "\r\n\r\n" + p[1] + "\r\n")
	}
	b.WriteString("--" + fuzzBoundary + "--\r\n")
	return []byte(b.String())
}

// FuzzFormImage holds the form reader to what the standard reader finds: it takes a form only whose file part it
// hashes as sent, and refuses the rest with one of its fixed errors, reading no more than the form holds.
func FuzzFormImage(f *testing.F) {
	const file = `Content-Disposition: form-data; name="UpdateFile"; filename="f.bin"`
	const params = `Content-Disposition: form-data; name="UpdateParameters"`
	f.Add(fuzzType, formOf([2]string{file, "image"}))
	f.Add(fuzzType, formOf([2]string{params, `{"Targets":["/redfish/v1/UpdateService/FirmwareInventory/BMC"]}`},
		[2]string{file, "image"}))
	f.Add(fuzzType, formOf([2]string{file, "a"}, [2]string{file, "b"}))
	f.Add(fuzzType, formOf([2]string{params, `{"x":1}`}, [2]string{file, "image"}))
	f.Add(fuzzType, formOf([2]string{params, `{"Targets":[],"ForceUpdate":true,"Oem":{}}`}, [2]string{file, "image"}))
	f.Add(fuzzType, formOf([2]string{params, `{"Targets":["/redfish/v1/UpdateService/FirmwareInventory/GPU",""]}`},
		[2]string{file, "image"}))
	f.Add(fuzzType, formOf([2]string{file, "image"}, [2]string{params, `{"Targets":["/a","/b"]}`}))
	f.Add(fuzzType, formOf([2]string{params, `{"@Redfish.OperationApplyTime":"OnTargetReset"}`}, [2]string{file, "image"}))
	f.Add(fuzzType, formOf([2]string{`Content-Disposition: form-data; name="OemX"`, "z"}, [2]string{file, "image"}))
	f.Add(fuzzType, formOf([2]string{file + "\r\nContent-Transfer-Encoding: quoted-printable", "=41=42"}))
	f.Add(fuzzType, []byte("--"+fuzzBoundary+"\r\n"+file+"\r\n\r\npartial"))
	f.Add("multipart/form-data", []byte("x"))
	f.Add("text/plain; boundary=tytob", []byte("x"))
	f.Fuzz(func(t *testing.T, ctype string, body []byte) {
		r := &tallied{r: bytes.NewReader(body)}
		sum, targets, err := formImage(r, ctype, fuzzMax)
		if len(targets) > maxTargets || slices.ContainsFunc(targets, func(t string) bool { return len(t) > maxTargetLen }) {
			t.Fatalf("a form names %d targets, one past its bound", len(targets))
		}
		if r.n > len(body) {
			t.Fatalf("read %d bytes of a body of %d", r.n, len(body))
		}
		if err != nil {
			if targets != nil {
				t.Fatalf("a form refused with %v names targets %q", err, targets)
			}
			if !errors.Is(err, errImage) && !errors.Is(err, errTooLarge) && !errors.Is(err, errTransfer) {
				t.Fatalf("refused with %v, want a fixed error", err)
			}
			return
		}
		want, ok := sentFile(ctype, body)
		if !ok || want != sum {
			t.Fatalf("hashed %x, the standard reader finds %x (%v)", sum, want, ok)
		}
	})
}

type tallied struct {
	r io.Reader
	n int
}

func (t *tallied) Read(p []byte) (int, error) {
	n, err := t.r.Read(p)
	t.n += n
	return n, err
}

// sentFile is the digest of the first UpdateFile part of a form, as the standard reader gives it unread.
func sentFile(ctype string, body []byte) ([32]byte, bool) {
	_, args, err := mime.ParseMediaType(ctype)
	boundary := args["boundary"]
	if err != nil || boundary == "" {
		return [32]byte{}, false
	}
	form := multipart.NewReader(bytes.NewReader(body), boundary)
	for {
		p, err := form.NextRawPart()
		if err != nil {
			return [32]byte{}, false
		}
		if p.FormName() == "UpdateFile" {
			h := sha256.New()
			if _, err := io.Copy(h, p); err != nil {
				return [32]byte{}, false
			}
			var sum [32]byte
			copy(sum[:], h.Sum(nil))
			return sum, true
		}
	}
}

// FuzzPushed holds the body reader to its bound: the digest of exactly the bytes, an image past the bound refused
// as too large, and a reader that breaks a broken transfer.
func FuzzPushed(f *testing.F) {
	f.Add([]byte("image"), uint16(5))
	f.Add([]byte("image"), uint16(4))
	f.Add([]byte{}, uint16(0))
	f.Fuzz(func(t *testing.T, body []byte, max uint16) {
		sum, err := pushed(bytes.NewReader(body), int64(max))
		switch {
		case len(body) > int(max):
			if !errors.Is(err, errTooLarge) {
				t.Fatalf("%d bytes under a bound of %d = %v, want too large", len(body), max, err)
			}
		case err != nil || sum != sha256.Sum256(body):
			t.Fatalf("%d bytes under a bound of %d = %x, %v, want their digest", len(body), max, sum, err)
		}
		if _, err := pushed(io.MultiReader(bytes.NewReader(body), iotest.ErrReader(io.ErrClosedPipe)), 1<<20); !errors.Is(err,
			errTransfer) {
			t.Fatalf("a transfer that broke = %v, want errTransfer", err)
		}
	})
}

// FuzzExpect holds a ledger to its expectations' forms: one taken is well formed and cleared by its id.
func FuzzExpect(f *testing.F) {
	f.Add(strings.Repeat("ab", 32), "gpu.firmware", "v1", "")
	f.Add(strings.Repeat("ab", 32), "", "", "bad-image")
	f.Add(strings.Repeat("AB", 32), "a.b", "1", "")
	f.Add("abc", "a.b", "1", "x")
	f.Fuzz(func(t *testing.T, sha, key, version, refuse string) {
		l := NewLedger()
		e := Expectation{SHA256: sha, Refuse: refuse}
		if key != "" || version != "" {
			e.Sets = map[string]string{key: version}
		}
		id, err := l.Expect(e)
		if err != nil {
			if !errors.Is(err, ErrExpectation) {
				t.Fatalf("refused with %v, want ErrExpectation", err)
			}
			return
		}
		got, found, _ := l.expectation(sha)
		if !found || got.ID != id || !digestText.MatchString(sha) || (len(e.Sets) == 0) == (refuse == "") {
			t.Fatalf("took %+v and holds %+v", e, got)
		}
		if err := l.ClearExpect(id); err != nil {
			t.Fatalf("clear = %v", err)
		}
	})
}
