// SPDX-License-Identifier: BSD-3-Clause

package credential

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"io"
	"strconv"
	"strings"
	"testing"
	"testing/iotest"
)

func TestScrub(t *testing.T) {
	const secret = `p@ss/w"rd<&` + "\u00e9"
	t.Run("every form of a secret", func(t *testing.T) {
		var s Scrub
		s.Add(secret)
		for _, f := range []string{secret, `p@ss/w\"rd<&` + "\u00e9", `p@ss/w\"rd<&` + "\u00e9",
			`p@ss\/w\"rd<&` + "\u00e9", "p%40ss%2Fw%22rd%3C%26%C3%A9", "p@ss%2Fw%22rd%3C&%C3%A9", "p%40ss%2fw%22rd%3c%26%c3%a9",
			"p@ss%2fw%22rd%3c&%c3%a9", base64.StdEncoding.EncodeToString([]byte(secret)),
			base64.URLEncoding.EncodeToString([]byte(secret)), base64.RawStdEncoding.EncodeToString([]byte(secret)),
			base64.RawURLEncoding.EncodeToString([]byte(secret)),
			// \u escapes of HTML's characters, of those past ASCII, or of all, in either case of hex
			`p@ss/w\"rd\u003c\u0026` + "\u00e9", `p@ss/w\"rd\u003C\u0026` + "\u00e9", `p@ss/w\"rd<&\u00e9`, `p@ss/w\"rd<&\u00E9`,
			`p@ss/w\"rd\u003c\u0026\u00e9`, `p@ss/w\"rd\u003C\u0026\u00E9`,
			`\u0070\u0040\u0073\u0073\u002f\u0077\u0022\u0072\u0064\u003c\u0026\u00e9`,
			`\u0070\u0040\u0073\u0073\u002F\u0077\u0022\u0072\u0064\u003C\u0026\u00E9`,
			// HTML entities, named, decimal and hex
			"p@ss/w&quot;rd&lt;&amp;\u00e9", "p@ss/w&#34;rd&#60;&#38;\u00e9", "p@ss/w&#x22;rd&#x3c;&#x26;\u00e9",
			// encodeURIComponent, then hex in either case
			"p%40ss%2Fw%22rd%3C%26%C3%A9", hex.EncodeToString([]byte(secret)),
			strings.ToUpper(hex.EncodeToString([]byte(secret))),
		} {
			if got, want := s.String("<"+f+">"), "<"+Redaction(len(f))+">"; got != want {
				t.Errorf("String(%q) = %q, want %q", "<"+f+">", got, want)
			}
		}
	})
	t.Run("a byte that is not UTF-8, as a JSON writer replaces it", func(t *testing.T) {
		var s Scrub
		s.Add("fake\xffpass")
		if f := `fake\ufffdpass`; s.String(f) != Redaction(len(f)) {
			t.Errorf("String(%q) = %q", f, s.String(f))
		}
	})
	t.Run("as encodeURIComponent writes it, unlike a query or a path", func(t *testing.T) {
		var s Scrub
		s.Add("fa&ke p*ss<\u00e9")
		if f := "fa%26ke%20p*ss%3C%C3%A9"; s.String(f) != Redaction(len(f)) {
			t.Errorf("String(%q) = %q", f, s.String(f))
		}
	})
	t.Run("base64 from any offset, where the stable part is long enough", func(t *testing.T) {
		var s Scrub
		s.Add(secret)
		s.Add("admin")
		for _, e := range []*base64.Encoding{base64.StdEncoding, base64.URLEncoding} {
			for _, pad := range []string{"", "x", "xy"} {
				enc := e.EncodeToString([]byte(pad + secret + "tail"))
				if got := s.String(enc); strings.Contains(got, enc[len(enc)/2-2:len(enc)/2+2]) {
					t.Errorf("%q, the secret after %d bytes, kept its middle: %q", enc, len(pad), got)
				}
			}
		}
		// The stable part of a five-byte secret at an offset is six characters: too short to match on.
		if enc := base64.StdEncoding.EncodeToString([]byte("xadmin")); s.String(enc) != enc {
			t.Errorf("%q, a short secret at an offset, became %q", enc, s.String(enc))
		}
	})
	t.Run("nothing else", func(t *testing.T) {
		var none, s Scrub
		s.Add(secret)
		held := len(s.needles)
		s.Add("")
		s.Add(secret)
		for _, v := range []string{"", "p@ss/w", `p@ss/w"rd<`, "plain text"} {
			if got := s.String(v); got != v {
				t.Errorf("String(%q) = %q, want it kept", v, got)
			}
		}
		if got := none.String(secret); got != secret {
			t.Errorf("a scrub holding none gave %q", got)
		}
		if len(s.needles) != held {
			t.Errorf("%d needles after the empty secret and the same one again, want %d", len(s.needles), held)
		}
	})
	t.Run("overlapping occurrences as one redaction of their union", func(t *testing.T) {
		var s Scrub
		for _, v := range []string{"fake-pass", "ssTAIL99", "L99x"} {
			s.Add(v)
		}
		for in, want := range map[string]string{"fake-passTAIL99": "<redacted:15>", "fake-passTAIL99x!": "<redacted:16>!",
			"fake-pass ssTAIL99": "<redacted:9> <redacted:8>"} {
			if got := s.String(in); got != want {
				t.Errorf("String(%q) = %q, want %q", in, got, want)
			}
		}
	})
	t.Run("the leftmost, then the longest", func(t *testing.T) {
		var s Scrub
		for _, v := range []string{"bcd", "abc", "abcdef"} {
			s.Add(v)
		}
		for in, want := range map[string]string{"xabcdx": "x<redacted:4>x", "xabcdefx": "x<redacted:6>x",
			"bcdabc": "<redacted:3><redacted:3>", "xbcdx": "x<redacted:3>x"} {
			if got := s.String(in); got != want {
				t.Errorf("String(%q) = %q, want %q", in, got, want)
			}
		}
	})
}

func TestScrubReader(t *testing.T) {
	var s Scrub
	s.Add("tok-0123456789")
	s.Add("pw")
	body := strings.Repeat("a tok-0123456789 and pw, ", 5000)
	want := s.String(body)
	if want == body {
		t.Fatal("the body holds no secret")
	}
	for name, r := range map[string]io.Reader{"whole": strings.NewReader(body),
		"a byte at a time": iotest.OneByteReader(strings.NewReader(body)),
		"in halves":        iotest.HalfReader(strings.NewReader(body)),
		"an error at the end": io.MultiReader(strings.NewReader(body),
			iotest.ErrReader(io.ErrUnexpectedEOF))} {
		x := s.Reader(r).(*scrubbed)
		var got bytes.Buffer
		buf := make([]byte, 7)
		var err error
		for err == nil {
			var n int
			n, err = x.Read(buf)
			got.Write(buf[:n])
			if len(x.in) >= 2*s.longest {
				t.Fatalf("%s: it held %d bytes back, past twice the longest form's %d", name, len(x.in), s.longest)
			}
		}
		if got.String() != want {
			t.Errorf("%s: read %d bytes unlike String's %d", name, got.Len(), len(want))
		}
		if wantErr := io.EOF; name == "an error at the end" && err != io.ErrUnexpectedEOF || name != "an error at the end" &&
			err != wantErr {
			t.Errorf("%s: ended with %v", name, err)
		}
	}
}

// TestScrubReadsAhead pins that the Reader matches only once it holds twice the longest form, or the input has ended:
// matching on less would match its held-back bytes again on every read, as many times as reads are small.
func TestScrubReadsAhead(t *testing.T) {
	var s Scrub
	s.Add(strings.Repeat("<", 1<<10))
	src := &counting{r: iotest.OneByteReader(strings.NewReader(strings.Repeat("a", 64<<10)))}
	x := s.Reader(src)
	if n, err := x.Read(make([]byte, 1)); n != 1 || err != nil || src.n < 2*s.longest {
		t.Errorf("the first byte came after %d read (%d, %v), want at least %d", src.n, n, err, 2*s.longest)
	}
	short := s.Reader(strings.NewReader("ab"))
	if got, err := io.ReadAll(short); string(got) != "ab" || err != nil {
		t.Errorf("an input shorter than the longest form read %q, %v", got, err)
	}
}

type counting struct {
	r io.Reader
	n int
}

func (c *counting) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += n
	return n, err
}

// TestScrubLongUnion pins that a union longer than the Reader holds is written as adjacent redactions, every byte of
// it redacted, and that the Reader holds no more than the bound while it reads one.
func TestScrubLongUnion(t *testing.T) {
	var s Scrub
	s.Add("aa")
	run := strings.Repeat("a", 4*maxSpan+1)
	x := s.Reader(strings.NewReader("<" + run + ">")).(*scrubbed)
	var got bytes.Buffer
	buf := make([]byte, 512)
	for {
		n, err := x.Read(buf)
		got.Write(buf[:n])
		if len(x.in) > maxSpan+2*scrubChunk {
			t.Fatalf("it held %d bytes back, past the bound", len(x.in))
		}
		if err != nil {
			break
		}
	}
	out := strings.TrimSuffix(strings.TrimPrefix(got.String(), "<"), ">")
	total := 0
	for out != "" {
		m := MarkedAt(out)
		if m == 0 {
			t.Fatalf("%.40q is no redaction", out)
		}
		n, _ := strconv.Atoi(out[len(markerPrefix) : m-1])
		total, out = total+n, out[m:]
	}
	if total != len(run) {
		t.Errorf("the redactions cover %d bytes, want the run's %d", total, len(run))
	}
}

// TestScrubUncleanEnd pins that a Reader whose source fails redacts a last few bytes that begin a form, then
// returns the failure; a clean end keeps them.
func TestScrubUncleanEnd(t *testing.T) {
	var s Scrub
	s.Add("fake-pass")
	fault := errors.New("cut")
	got, err := io.ReadAll(s.Reader(io.MultiReader(strings.NewReader("a fake-pa"), iotest.ErrReader(fault))))
	if string(got) != "a "+Redaction(7) || err != fault {
		t.Errorf("read %q (%v), want the tail redacted and the fault", got, err)
	}
	if got, err := io.ReadAll(s.Reader(strings.NewReader("a fake-pa"))); string(got) != "a fake-pa" || err != nil {
		t.Errorf("read %q (%v), want it kept", got, err)
	}
}
