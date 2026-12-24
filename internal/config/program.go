// SPDX-License-Identifier: BSD-3-Clause

package config

import "strings"

// Program is the command line program a command runs in: its name, and what begins the variables that it reads. The
// commands of a table name neither: their words say {program}, and {env} where a variable's name begins.
type Program struct{ Name, Env string }

// Words is text with the program's own in place of {program} and {env}.
func (p Program) Words(text string) string {
	return strings.NewReplacer("{program}", p.Name, "{env}", p.Env).Replace(text)
}

// Flags are flags as the program has them, their variables and their help named.
func (p Program) Flags(flags []Flag) []Flag {
	out := make([]Flag, len(flags))
	for i, f := range flags {
		f.Env, f.Help = p.Words(f.Env), p.Words(f.Help)
		out[i] = f
	}
	return out
}
