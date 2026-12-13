// SPDX-License-Identifier: BSD-3-Clause

package record

import (
	"reflect"
	"strings"
	"testing"

	"github.com/sineferro/tyto/internal/format/trace"
)

func TestPartSplitterBounds(t *testing.T) {
	t.Run("a part head over 16 KiB ends the split, one under it is read", func(t *testing.T) {
		for _, n := range []int{maxPartHead - 100, maxPartHead + 100} {
			s, _ := newPartSplitter("multipart/form-data; boundary=a")
			head := "X: " + strings.Repeat("h", n-len("X: "))
			for _, piece := range []string{"--a\r\n" + head[:n/2], head[n/2:] + "\r\n\r\nv\r\n--a--"} {
				if _, err := s.Write([]byte(piece)); err != nil {
					t.Fatal(err)
				}
			}
			parts := s.Parts()
			if n < maxPartHead && (len(parts) != 1 || len(parts[0].Headers) != 1) {
				t.Errorf("a head of %d bytes: %d parts", n, len(parts))
			}
			if n > maxPartHead && len(parts) != 0 {
				t.Errorf("a head of %d bytes, over the %d cap, was read", n, maxPartHead)
			}
		}
	})
	t.Run("padding after a boundary is read alike however the body is split", func(t *testing.T) {
		split := func(body string, n int) []trace.Part {
			s, _ := newPartSplitter("multipart/form-data; boundary=a")
			fzFeed(t, s, []byte(body), n)
			return s.Parts()
		}
		for pad, want := range map[int]int{maxPadding: 1, maxPadding + 1: 0} {
			body := "--a\r\n\r\nv\r\n--a" + strings.Repeat(" ", pad) + "\r\n"
			for _, n := range []int{1, len(body)} {
				if got := split(body, n); len(got) != want {
					t.Errorf("%d bytes of padding, fed %d at a time: %d parts, want %d", pad, n, len(got), want)
				}
			}
		}
	})
	t.Run("a part head that ends at its cap is read alike however the body is split", func(t *testing.T) {
		for n, want := range map[int]int{maxPartHead: 1, maxPartHead + 1: 0} {
			body := "--a\r\nX: " + strings.Repeat("h", n-len("X: ")) + "\r\n\r\nv\r\n--a--"
			for _, k := range []int{1, len(body)} {
				s, _ := newPartSplitter("multipart/form-data; boundary=a")
				fzFeed(t, s, []byte(body), k)
				if got := s.Parts(); len(got) != want {
					t.Errorf("a head of %d bytes, fed %d at a time: %d parts, want %d", n, k, len(got), want)
				}
			}
		}
	})
	t.Run("a run of false boundaries is stepped over without copying what is buffered", func(t *testing.T) {
		// Copying the buffer at each false boundary costs in proportion to what is buffered; reslicing it does not.
		hostile := []byte("--a\r\n\r\n" + strings.Repeat("\r\n--aX", 10000))
		s, _ := newPartSplitter("multipart/form-data; boundary=a")
		s.buf = append(s.buf, hostile...)
		whole := s.buf
		for steps, more := 0, true; more; steps++ {
			more = s.step()
			if len(s.buf) == 0 || &s.buf[0] != &whole[len(whole)-len(s.buf)] {
				t.Fatalf("step %d left %d bytes that are not the tail of the buffer", steps, len(s.buf))
			}
		}
		if !s.inPart || s.cur.n < int64(len(hostile))/2 {
			t.Fatalf("the false boundaries were taken for %d bytes of part", s.cur.n)
		}
	})
}

const fzBoundary = "fz-boundary"

func FuzzParts(f *testing.F) {
	two := "--" + fzBoundary + "\r\nContent-Disposition: form-data; name=\"UpdateParameters\"\r\n\r\n{}\r\n" +
		"--" + fzBoundary + "\r\nContent-Disposition: form-data; name=\"UpdateFile\"; filename=\"f\"\r\n\r\nFIRM\r\n" +
		"--" + fzBoundary + "--\r\n"
	f.Add([]byte(two), 3)
	f.Add([]byte("--"+fzBoundary+"\r\n\r\nunterminated"), 1)
	f.Add([]byte(strings.Repeat("--"+fzBoundary+"\r\n\r\nx\r\n", 100)), 7)
	f.Add([]byte("no boundary at all"), 5)
	f.Add([]byte("--"+fzBoundary+"\r\nX: "+strings.Repeat("h", maxPartHead)+"\r\n\r\nv\r\n--"+fzBoundary+"--"), 4096)
	f.Add([]byte("--"+fzBoundary+"\r\n\r\n"+strings.Repeat("\r\n--"+fzBoundary+"X", 500)), 64)
	f.Fuzz(func(t *testing.T, body []byte, split int) {
		parts := func(n int) []trace.Part {
			s, ok := newPartSplitter("multipart/form-data; boundary=" + fzBoundary)
			if !ok {
				t.Fatal("a multipart type with a boundary was not taken")
			}
			fzFeed(t, s, body, n)
			return s.Parts()
		}
		got := parts(split)
		if string(body) == two {
			if len(got) != 2 || got[0].Len != 2 || got[0].SHA256 != fzSum([]byte("{}")) || got[1].Len != 4 ||
				got[1].SHA256 != fzSum([]byte("FIRM")) {
				t.Fatalf("the two-part seed: %+v", got)
			}
		}
		if len(got) > trace.MaxParts {
			t.Fatalf("%d parts, the most is %d", len(got), trace.MaxParts)
		}
		var total int64
		for _, p := range got {
			total += p.Len
		}
		if total > int64(len(body)) {
			t.Fatalf("parts of %d bytes in a body of %d", total, len(body))
		}
		if whole := parts(len(body) + 1); !reflect.DeepEqual(whole, got) {
			t.Fatalf("pieces of %d found %+v, the whole body %+v", split, got, whole)
		}
	})
}
