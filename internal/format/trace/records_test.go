// SPDX-License-Identifier: BSD-3-Clause

package trace_test

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/sineferro/tyto/internal/format/trace"
)

// The records other than a request's line, as written, so the reader is held to the format.
const (
	roleLine = `{"role":"ReadOnly"}`
	gapLine  = `{"gap":{"lost":3,"from":1.5,"to":4.25}}`
	stopLine = `{"stop":{"t":12.5,"cut":[3,1],"cutMore":0}}`
)

// second is validTrace's request line as seq 2.
func second() string {
	_, first := validTrace()
	return strings.Replace(strings.Replace(first, `"seq":1,`, `"seq":2,`, 1), "bodies/1.resp", "bodies/2.resp", 1)
}

// records reads every record of b, in order, and the error that ended them, nil at the end.
func records(b []byte, lim trace.Limits) (trace.Header, []trace.Record, error) {
	rd, err := trace.NewReader(bytes.NewReader(b), lim)
	if err != nil {
		return trace.Header{}, nil, err
	}
	var out []trace.Record
	for {
		rec, err := rd.Record()
		if errors.Is(err, io.EOF) {
			return rd.Header(), out, nil
		}
		if err != nil {
			return rd.Header(), out, err
		}
		out = append(out, rec)
	}
}

// replay writes h and recs anew, in order, and returns the trace file's bytes.
func replay(t *testing.T, h trace.Header, recs []trace.Record) []byte {
	t.Helper()
	dir := newDir(t)
	w, err := trace.Create(dir, h, 1<<30)
	if err != nil {
		t.Fatalf("Create refused a header the reader took: %v", err)
	}
	for i, rec := range recs {
		switch {
		case rec.Line != nil:
			err = w.Add(*rec.Line)
		case rec.Gap != nil:
			err = w.Gap(*rec.Gap)
		case rec.Stop != nil:
			err = w.Stop(*rec.Stop)
		default:
			err = w.Role(rec.Role)
		}
		if err != nil {
			t.Fatalf("record %d, which the reader took, was refused: %v", i+1, err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(dir, trace.File))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// kindsOf names each record's kind, in order.
func kindsOf(recs []trace.Record) string {
	var out []string
	for _, r := range recs {
		switch {
		case r.Line != nil:
			out = append(out, "line "+strconv.Itoa(r.Line.Seq))
		case r.Gap != nil:
			out = append(out, "gap")
		case r.Stop != nil:
			out = append(out, "stop")
		default:
			out = append(out, "role "+r.Role)
		}
	}
	return strings.Join(out, ", ")
}

func seqs(n int) []int {
	out := make([]int, n)
	for i := range out {
		out[i] = i + 1
	}
	return out
}

func TestRecords(t *testing.T) {
	head, first := validTrace()
	t.Run("role, gap and stop lines written by hand read back in stream order, as the writer writes them", func(t *testing.T) {
		data := head + "\n" + first + "\n" + roleLine + "\n" + gapLine + "\n" + second() + "\n" + stopLine + "\n"
		h, recs, err := records([]byte(data), trace.DefaultLimits)
		if err != nil {
			t.Fatalf("reading: %v", err)
		}
		if got := kindsOf(recs); got != "line 1, role ReadOnly, gap, line 2, stop" {
			t.Fatalf("records %q", got)
		}
		if *recs[2].Gap != (trace.Gap{Lost: 3, From: 1.5, To: 4.25}) ||
			!reflect.DeepEqual(*recs[4].Stop, trace.Stop{T: 12.5, Cut: []int{3, 1}}) {
			t.Errorf("gap %+v stop %+v", *recs[2].Gap, *recs[4].Stop)
		}
		if got := replay(t, h, recs); string(got) != data {
			t.Errorf("written again\n%s\nwant\n%s", got, data)
		}
		tr, err := readBytes([]byte(data), trace.DefaultLimits)
		if err != nil {
			t.Fatal(err)
		}
		if tr.Role != "ReadOnly" || len(tr.Lines) != 2 || len(tr.Gaps) != 1 || tr.Stop == nil {
			t.Errorf("Read: role %q, %d lines, gaps %+v, stop %+v", tr.Role, len(tr.Lines), tr.Gaps, tr.Stop)
		}
	})
	t.Run("a trace of lines alone reads with no role, gap or stop", func(t *testing.T) {
		tr, err := readBytes([]byte(head+"\n"+first+"\n"), trace.DefaultLimits)
		if err != nil || tr.Role != "" || len(tr.Gaps) != 0 || tr.Stop != nil || len(tr.Lines) != 1 {
			t.Errorf("Read: %+v, %v; want the line alone", tr, err)
		}
	})
	t.Run("Next passes over the role and gap and ends at the stop; Record gives every kind", func(t *testing.T) {
		data := head + "\n" + roleLine + "\n" + first + "\n" + gapLine + "\n" + second() + "\n" + stopLine + "\n"
		rd, err := trace.NewReader(strings.NewReader(data), trace.DefaultLimits)
		if err != nil {
			t.Fatal(err)
		}
		var got []int
		for {
			l, err := rd.Next()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				t.Fatalf("Next after seqs %v: %v", got, err)
			}
			got = append(got, l.Seq)
		}
		if !reflect.DeepEqual(got, []int{1, 2}) {
			t.Errorf("Next gave seqs %v, want 1 and 2", got)
		}
		if _, recs, err := records([]byte(data), trace.DefaultLimits); err != nil || len(recs) != 5 {
			t.Errorf("Record gave %q (%v), want five records", kindsOf(recs), err)
		}
	})
	t.Run("Next refuses a record it passes over that is malformed, and anything after the stop", func(t *testing.T) {
		for name, data := range map[string]string{
			"a bad role":            head + "\n" + `{"role":""}` + "\n" + first + "\n",
			"a bad gap":             head + "\n" + `{"gap":{"lost":0,"from":1,"to":1}}` + "\n" + first + "\n",
			"a line after the stop": head + "\n" + stopLine + "\n" + first + "\n",
			"a role after the stop": head + "\n" + first + "\n" + stopLine + "\n" + roleLine + "\n",
		} {
			rd, err := trace.NewReader(strings.NewReader(data), trace.DefaultLimits)
			if err != nil {
				t.Fatal(err)
			}
			var last error
			for range 4 {
				if _, last = rd.Next(); last != nil {
					break
				}
			}
			if !errors.Is(last, trace.ErrMalformed) {
				t.Errorf("%s: Next ended with %v, want ErrMalformed", name, last)
			}
		}
	})
	t.Run("a record broken one way is refused without quoting it", func(t *testing.T) {
		over := make([]string, trace.MaxCut+1)
		for i := range over {
			over[i] = strconv.Itoa(i + 1)
		}
		for name, c := range map[string]struct {
			lines string
			want  error
		}{
			"an unknown key in a stop":   {`{"stop":{"t":1,"cut":[],"cutMore":0,"` + planted + `":1}}`, trace.ErrMalformed},
			"an unknown record":          {`{"` + planted + `":1}`, trace.ErrMalformed},
			"two kinds in one record":    {`{"role":"ReadOnly","gap":{"lost":1,"from":0,"to":0}}`, trace.ErrMalformed},
			"a key twice":                {`{"role":"` + planted + `","role":"ReadOnly"}`, trace.ErrMalformed},
			"the same role twice":        {roleLine + "\n" + roleLine, trace.ErrMalformed},
			"a gap after the stop":       {stopLine + "\n" + gapLine, trace.ErrMalformed},
			"two stops":                  {stopLine + "\n" + stopLine, trace.ErrMalformed},
			"an empty role":              {`{"role":""}`, trace.ErrMalformed},
			"a role that is not text":    {`{"role":7}`, trace.ErrMalformed},
			"a role in base64":           {`{"role":{"base64":"/w=="}}`, trace.ErrMalformed},
			"a role with a control byte": {`{"role":"Read\u0001Only"}`, trace.ErrMalformed},
			"a role over 64 bytes":       {`{"role":"` + strings.Repeat("r", trace.MaxRole+1) + `"}`, trace.ErrMalformed},
			"a gap that lost nothing":    {`{"gap":{"lost":0,"from":1,"to":1}}`, trace.ErrMalformed},
			"a gap ending before it starts": {`{"gap":{"lost":2,"from":5,"to":4}}`,
				trace.ErrMalformed},
			"a gap before the trace":     {`{"gap":{"lost":1,"from":-1,"to":0}}`, trace.ErrMalformed},
			"a stop before the trace":    {`{"stop":{"t":-1,"cut":[],"cutMore":0}}`, trace.ErrMalformed},
			"a cut seq 0":                {`{"stop":{"t":1,"cut":[0],"cutMore":0}}`, trace.ErrMalformed},
			"a cut seq twice":            {`{"stop":{"t":1,"cut":[2,2],"cutMore":0}}`, trace.ErrMalformed},
			"a cutMore below 0":          {`{"stop":{"t":1,"cut":[],"cutMore":-1}}`, trace.ErrMalformed},
			"a cutMore with room in cut": {`{"stop":{"t":1,"cut":[2],"cutMore":1}}`, trace.ErrMalformed},
			"a stop without cutMore":     {`{"stop":{"t":1,"cut":[]}}`, trace.ErrMalformed},
			"a cut over its cap": {`{"stop":{"t":1,"cut":[` + strings.Join(over, ",") + `],"cutMore":0}}`,
				trace.ErrOver},
		} {
			data := head + "\n" + first + "\n" + c.lines + "\n"
			_, err := readBytes([]byte(data), trace.DefaultLimits)
			if !errors.Is(err, c.want) || strings.Contains(fmtErr(err), planted) {
				t.Errorf("%s: %v, want %v without quoting the trace", name, err, c.want)
			}
		}
	})
	t.Run("a stop names at most 512 seqs, cutMore counting the rest", func(t *testing.T) {
		for _, stop := range []trace.Stop{{T: 2, Cut: seqs(trace.MaxCut)}, {T: 2, Cut: seqs(trace.MaxCut), CutMore: 1},
			{T: 2, Cut: seqs(trace.MaxCut), CutMore: 4000}} {
			tr := read(t, stopped(t, 0, stop))
			if tr.Stop == nil || !reflect.DeepEqual(*tr.Stop, stop) {
				t.Errorf("stop with %d cut and %d more read back as %+v", len(stop.Cut), stop.CutMore, tr.Stop)
			}
		}
		dir := newDir(t)
		w := create(t, dir)
		before, err := os.ReadFile(filepath.Join(dir, trace.File))
		if err != nil {
			t.Fatal(err)
		}
		if err := w.Stop(trace.Stop{T: 2, Cut: seqs(trace.MaxCut + 1)}); !errors.Is(err, trace.ErrOver) {
			t.Errorf("a stop naming 513 seqs: %v, want ErrOver", err)
		}
		if after, err := os.ReadFile(filepath.Join(dir, trace.File)); err != nil || !bytes.Equal(after, before) {
			t.Errorf("the refused stop changed the trace (%v)", err)
		}
		if err := w.Stop(trace.Stop{T: 2, Cut: seqs(trace.MaxCut), CutMore: 1}); err != nil {
			t.Errorf("the stop with its cut at the cap: %v", err)
		}
	})
	t.Run("the writer refuses a role that is empty, over 64 bytes or not plain, writing nothing", func(t *testing.T) {
		for _, role := range []string{"", strings.Repeat("r", trace.MaxRole+1), "caf\xe9",
			"Read\u007fOnly"} {
			dir := newDir(t)
			w := create(t, dir)
			before := size(t, filepath.Join(dir, trace.File))
			if err := w.Role(role); !errors.Is(err, trace.ErrMalformed) {
				t.Errorf("Role(%q): %v, want ErrMalformed", role, err)
			}
			if size(t, filepath.Join(dir, trace.File)) != before {
				t.Errorf("Role(%q) wrote to the trace", role)
			}
			if err := w.Role(strings.Repeat("r", trace.MaxRole)); err != nil {
				t.Errorf("a role of 64 bytes after the refused one: %v", err)
			}
		}
	})
	t.Run("after the stop the writer takes neither a role nor a gap", func(t *testing.T) {
		dir := newDir(t)
		w := create(t, dir)
		if err := w.Stop(trace.Stop{T: 1, Cut: []int{}}); err != nil {
			t.Fatalf("Stop: %v", err)
		}
		before := size(t, filepath.Join(dir, trace.File))
		if err := w.Role("ReadOnly"); err == nil {
			t.Error("a role after the stop was taken")
		}
		if err := w.Gap(trace.Gap{Lost: 1, From: 1, To: 1}); err == nil {
			t.Error("a gap after the stop was taken")
		}
		if size(t, filepath.Join(dir, trace.File)) != before {
			t.Error("the refused records were written")
		}
	})
}

func fmtErr(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
