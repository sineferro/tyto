// SPDX-License-Identifier: BSD-3-Clause

package main

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sineferro/roost/format/naming"
)

// maxRoostScenarios is the most scenario files of a roost a survey reads.
const maxRoostScenarios = 4096

// roostScenarios are the names of the scenarios a roost holds, sorted: the files of its scenarios directory. A roost
// without one holds none, so each case it is surveyed for is pending.
func roostScenarios(roost string) ([]string, error) {
	d, err := os.Open(filepath.Join(roost, "scenarios"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer d.Close()
	es, err := d.ReadDir(maxRoostScenarios + 1)
	if err != nil && !errors.Is(err, io.EOF) || len(es) > maxRoostScenarios {
		return nil, errors.New("a scenarios directory that cannot be read or holds too many files")
	}
	var out []string
	for _, e := range es {
		if name, ok := strings.CutSuffix(e.Name(), ".yaml"); ok && !e.IsDir() && naming.Valid(name) {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out, nil
}

// survey says what a run on a roost found of it: the scenarios of the roost that passed, for each case that names a
// scenario the roost lacks which it lacks, and the roost's scenarios that no gates file names, so no case judges.
func survey(roost string, run ScenarioRun, files []string, stdout io.Writer) (int, string, error) {
	held, err := roostScenarios(roost)
	if err != nil {
		return 2, usageSummary, err
	}
	named := map[string]bool{}
	type lack struct {
		id      string
		missing []string
	}
	var lacks []lack
	for _, f := range files {
		g, err := loadGates(f, nil)
		if err != nil {
			return 2, usageSummary, err
		}
		for _, s := range g.suites {
			for _, id := range s.IDs {
				var missing []string
				for _, name := range s.Cases[id] {
					named[name] = true
					if foldScenario(run[name]) == ScenarioAbsent {
						missing = append(missing, name)
					}
				}
				if len(missing) > 0 {
					lacks = append(lacks, lack{id, missing})
				}
			}
		}
	}
	slices.SortFunc(lacks, func(a, b lack) int { return strings.Compare(a.id, b.id) })
	passed, unnamed := 0, 0
	for _, name := range held {
		if foldScenario(run[name]) == ScenarioPass {
			fmt.Fprintln(stdout, "passed\t"+name)
			passed++
		}
	}
	for _, l := range lacks {
		fmt.Fprintln(stdout, "lacks\t"+l.id+"\t"+strings.Join(l.missing, " "))
	}
	for _, name := range held {
		if !named[name] {
			fmt.Fprintln(stdout, "unnamed\t"+name)
			unnamed++
		}
	}
	return 0, fmt.Sprintf("survey: %d scenarios passed, %d cases lacking scenarios, %d scenarios no gates file names",
		passed, len(lacks), unnamed), nil
}
