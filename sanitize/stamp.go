// SPDX-License-Identifier: BSD-3-Clause

package sanitize

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"hash"
	"io"
	"os"
	"syscall"

	"github.com/sineferro/tyto/internal/format/trace"
	"github.com/sineferro/tyto/internal/marker"
	"github.com/sineferro/tyto/internal/rules"
	"github.com/sineferro/tyto/internal/version"
)

// headHash hashes a trace file as it is read, its header line without a stamp, so a stamp can name the hash of the
// output it is written on.
type headHash struct {
	h    hash.Hash
	head []byte
	done bool
}

func (x *headHash) Write(p []byte) (int, error) {
	n := len(p)
	if !x.done {
		i := bytes.IndexByte(p, '\n')
		if i < 0 && len(x.head)+len(p) <= trace.MaxLine {
			x.head = append(x.head, p...)
			return n, nil
		}
		if i >= 0 {
			x.head, p = append(x.head, p[:i+1]...), p[i+1:]
		}
		x.h.Write(unstamped(x.head))
		x.head, x.done = nil, true
	}
	x.h.Write(p)
	return n, nil
}

// sum is the hash of all that was written.
func (x *headHash) sum() []byte {
	if !x.done {
		x.h.Write(unstamped(x.head))
		x.head, x.done = nil, true
	}
	return x.h.Sum(nil)
}

// unstamped is a trace's header line without its stamp; a line that is no header is left as it is, for the reader
// refuses it.
func unstamped(line []byte) []byte {
	rd, err := trace.NewReader(bytes.NewReader(line), trace.Limits{Bytes: trace.MaxLine})
	if err != nil {
		return line
	}
	h := rd.Header()
	if h.Sanitized == nil {
		return line
	}
	h.Sanitized = nil
	out, err := trace.HeaderLine(h)
	if err != nil {
		return line
	}
	return out
}

// treeSum is the hash of an output's files as a report defines it, from each file's sha256 by its path.
func treeSum(sums map[string][sha256.Size]byte) string {
	lines := make([]string, 0, len(sums))
	for name, s := range sums {
		lines = append(lines, sumLine(name, s[:]))
	}
	return hashLines(lines)
}

// stampTrace rewrites the header of the trace output at dir with the stamp of a clean run: this build, the rule
// files, the output's hash and the hash of the report at reportPath. It is the last thing a clean run writes.
func stampTrace(dir, reportPath string, set *rules.Set) error {
	rep, err := os.ReadFile(reportPath)
	if err != nil {
		return err
	}
	lines, err := treeLines(dir, "", func(name string) bool { return name == marker.Name })
	if err != nil {
		return err
	}
	sum := sha256.Sum256(rep)
	z := &trace.Sanitized{Sanitizer: version.String(), Rules: []trace.RuleFile{}, Output: hashLines(lines),
		Report: hex.EncodeToString(sum[:])}
	for _, f := range set.Files() {
		z.Rules = append(z.Rules, trace.RuleFile{Name: f.Name, Version: f.Version, SHA256: f.SHA256})
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	in, err := root.OpenFile(trace.File, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return err
	}
	defer in.Close()
	br := bufio.NewReaderSize(in, 64<<10)
	first, err := br.ReadSlice('\n')
	if err != nil {
		return err
	}
	rd, err := trace.NewReader(bytes.NewReader(first), trace.Limits{Bytes: trace.MaxLine})
	if err != nil {
		return err
	}
	h := rd.Header()
	h.Sanitized = z
	line, err := trace.HeaderLine(h)
	if err != nil {
		return err
	}
	// The stamped trace is written beside the trace, synced and renamed over it, so a failure leaves it unstamped.
	const tmp = trace.File + ".stamp"
	out, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return err
	}
	_, err = out.Write(line)
	if err == nil {
		_, err = io.Copy(out, br)
	}
	if err == nil {
		err = out.Sync()
	}
	if err = errors.Join(err, out.Close()); err == nil {
		err = root.Rename(tmp, trace.File)
	}
	if err != nil {
		return errors.Join(err, root.Remove(tmp))
	}
	return nil
}
