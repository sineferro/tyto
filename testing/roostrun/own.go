// SPDX-License-Identifier: BSD-3-Clause

package roostrun

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"

	"github.com/sineferro/roost/format/roostdir"
)

// own is tyto's test roost, found beside this package.
type own string

func tytoOwn() own {
	_, file, _, _ := runtime.Caller(0)
	return own(filepath.Join(filepath.Dir(file), "..", "roost"))
}

// differs says whether the roost's file of the scenario is not tyto's own test roost's of that name: it is different
// bytes, or tyto's roost holds none.
func (o own) differs(r *roostdir.Roost, name string) bool {
	file := "scenarios/" + name + ".yaml"
	theirs, err := r.Dir().ReadFile(file)
	if err != nil {
		return true
	}
	ours, err := os.ReadFile(filepath.Join(string(o), filepath.FromSlash(file)))
	return err != nil || !bytes.Equal(theirs, ours)
}
