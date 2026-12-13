// SPDX-License-Identifier: BSD-3-Clause

package roost

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"slices"
	"strings"

	"github.com/sineferro/tyto/internal/atrest"
	"github.com/sineferro/tyto/internal/yamlread"
)

// goldens is the layout's directory of goldens: a file each, <name>, which a client or tool step's output may be held to.
const goldens = "goldens"

// MaxGolden is the most bytes of one golden, and so of the output a step may be held to one of.
const MaxGolden = 4 << 20

// The limits on goldens: the bytes of one, how many a roost holds, and the bytes of them all.
var maxGolden, maxGoldens, maxGoldenTotal = MaxGolden, 256, 64 << 20

// The refusals of a golden, after the yamlread kinds, each naming where in the layout and quoting nothing.
var (
	ErrNoGolden   = errors.New("names a golden the roost does not have")
	ErrGoldenSize = errors.New("is a golden over the bytes allowed")
)

// Golden is the bytes of the golden name, which is refused when the roost has none of that name, or when it is no regular
// file of one link, or is over the bytes one may hold. It never waits on a FIFO.
func (r *Roost) Golden(name string) ([]byte, error) {
	if !id.MatchString(name) {
		return nil, refused(goldens, ErrNoGolden)
	}
	label := goldens + "/" + name
	b, err := atrest.ReadRegular(r.root, label, int64(maxGolden))
	switch {
	case err == nil:
		return b, nil
	case errors.Is(err, atrest.ErrLimit):
		return nil, refused(label, ErrGoldenSize)
	case errors.Is(err, atrest.ErrNotRegular), errors.Is(err, fs.ErrNotExist):
		return nil, refused(label, ErrNoGolden)
	}
	return nil, refused(label, yamlread.ErrRead)
}

// checkGoldens lists the roost's goldens by name, reading none: each is a regular file of one link and a name of the
// layout within the bytes one may hold, and all of them are within the count and the bytes allowed. A roost with no goldens
// directory has none.
func (r *Roost) checkGoldens() ([]string, error) {
	if ok, err := kind(r.root, goldens, goldens); err != nil || !ok {
		return nil, err
	}
	d, err := r.root.Open(goldens)
	if err != nil {
		return nil, refused(goldens, yamlread.ErrRead)
	}
	defer d.Close()
	es, err := d.ReadDir(maxGoldens + 1)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, refused(goldens, yamlread.ErrRead)
	}
	if len(es) > maxGoldens {
		return nil, refused(goldens, ErrTooMany)
	}
	var names []string
	total := 0
	for _, e := range es {
		if strings.HasPrefix(e.Name(), ".") {
			continue
		}
		fi, err := e.Info()
		switch {
		case err != nil:
			return nil, refused(goldens, yamlread.ErrRead)
		case !id.MatchString(e.Name()) || !fi.Mode().IsRegular() || atrest.Linked(fi):
			return nil, refused(goldens, fmt.Errorf("%w: an entry outside the layout", ErrLayout))
		case fi.Size() > int64(maxGolden):
			return nil, refused(goldens+"/"+e.Name(), ErrGoldenSize)
		}
		if total += int(fi.Size()); total > maxGoldenTotal {
			return nil, refused(goldens, ErrBytes)
		}
		names = append(names, e.Name())
	}
	slices.Sort(names)
	return names, nil
}

// checkGolden holds each client step of the scenario that names a golden to the goldens of the roost.
func checkGolden(file string, s *Scenario, held []string) error {
	for _, st := range s.Steps {
		if c := st.Client; c != nil && c.Expect != nil && c.Expect.Golden != "" && !slices.Contains(held, c.Expect.Golden) {
			return refused(file, ErrNoGolden)
		}
	}
	return nil
}
