// SPDX-License-Identifier: BSD-3-Clause

package clients

// InstallPins is InstallRedfishtool with pins of the test's own.
var InstallPins = install

// ToolAt is the client installed at dir.
func ToolAt(dir string) Redfishtool { return Redfishtool{dir: dir} }

// BmclibAt is the driver binary at bin.
func BmclibAt(bin string) Bmclib { return Bmclib{bin: bin} }

// StatusOf is the status a driver's output reports.
var StatusOf = statusOf

// InstallBmclibPin is InstallBmclib with a pin of the test's own.
var InstallBmclibPin = installBmclib

// GofishWords is the verb and operands that a gofish client reads in args, and whether it read the data raw.
func GofishWords(raw string, args []string) (verb string, operands []string, data bool, err error) {
	d, verb, operands, err := words(raw, args)
	return verb, operands, d != nil, err
}

// GofishArity is what a verb of the gofish client takes, and whether it is one.
func GofishArity(verb string) (lo, hi int, data, ok bool) {
	a, ok := arity[verb]
	return a.min, a.max, a.data, ok
}

// SetupRun is the run of a setup command.
var SetupRun = run
