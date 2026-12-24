// SPDX-License-Identifier: BSD-3-Clause

package controller

import "slices"

// UnmodelledWrite is one write the model cannot carry out, refused and listed in the run's validity: its method,
// path and property, the last empty for an upload, and how often it came.
type UnmodelledWrite struct {
	Method   string `json:"method"`
	Path     string `json:"path"`
	Property string `json:"property"`
	Count    int    `json:"count"`
}

// Unmodelled lists the writes refused as unmodelled, in the order each first came.
func (s *Sim) Unmodelled() []UnmodelledWrite {
	s.wmu.Lock()
	defer s.wmu.Unlock()
	return slices.Clone(s.unmod)
}

// Unlisted is how many unmodelled writes the list had no room for.
func (s *Sim) Unlisted() int {
	s.wmu.Lock()
	defer s.wmu.Unlock()
	return s.unlisted
}

const (
	maxUnmodelled = 1024
	maxArg        = 256
	maxPerRequest = 64
)

// record lists the writes one request made that the model cannot carry out: its method and path, with each of
// props. A request adds at most maxPerRequest entries, the list at most maxUnmodelled; what finds no room is
// counted unlisted.
func (s *Sim) record(method, path string, props ...string) {
	path = capped(path)
	s.wmu.Lock()
	defer s.wmu.Unlock()
	added := 0
	for _, prop := range props {
		prop = capped(prop)
		i := slices.IndexFunc(s.unmod, func(u UnmodelledWrite) bool {
			return u.Method == method && u.Path == path && u.Property == prop
		})
		switch {
		case i >= 0:
			s.unmod[i].Count++
		case len(s.unmod) < maxUnmodelled && added < maxPerRequest:
			s.unmod = append(s.unmod, UnmodelledWrite{Method: method, Path: path, Property: prop, Count: 1})
			added++
		default:
			s.unlisted++
		}
	}
}
