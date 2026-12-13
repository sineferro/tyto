// SPDX-License-Identifier: BSD-3-Clause

package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/sineferro/tyto/internal/exit"
	"github.com/sineferro/tyto/internal/yamlread"
)

// Sources in precedence order: flags, TYTO_* environment, YAML file, defaults.
type Sources struct {
	Flags    map[string]string           // set flags only, by flag name, e.g. "max-auth-failures"
	Env      func(string) (string, bool) // os.LookupEnv; nil reads no environment
	File     []byte                      // YAML mapping keyed by flag name; nil if no --config
	Defaults map[string]string
}

// Key is one setting; a Secret key comes only from the environment. A key reads the environment only when it names
// its variable: no name is derived from the key's own.
type Key struct {
	Name   string
	Env    string
	Secret bool
}

// Value is a resolved setting and where it came from: "flag", "env", "file" or "default".
type Value struct {
	Val, From string
	Secret    bool
}

// String and MarshalJSON keep a secret out of any rendering, not only Dump.
func (v Value) String() string {
	if v.Secret {
		return "[redacted] (" + v.From + ")"
	}
	return v.Val + " (" + v.From + ")"
}

func (v Value) MarshalJSON() ([]byte, error) {
	val := v.Val
	if v.Secret {
		val = "[redacted]"
	}
	return json.Marshal(struct{ Val, From string }{val, v.From})
}

// Format covers %+v and %#v too, which bypass String.
func (v Value) Format(f fmt.State, _ rune) { fmt.Fprint(f, v.String()) }

// Effective is the resolved configuration. A key nothing sets is absent.
type Effective map[string]Value

func usagef(format string, a ...any) error {
	return &exit.Error{Kind: exit.Usage, Err: fmt.Errorf(format, a...)}
}

// Resolve returns exit.Usage errors for bad input and exit.Internal for a default given to a
// secret.
func Resolve(keys []Key, s Sources) (Effective, error) {
	known := make(map[string]Key, len(keys))
	for _, k := range keys {
		known[k.Name] = k
		if _, ok := s.Defaults[k.Name]; ok && k.Secret {
			return nil, &exit.Error{Kind: exit.Internal,
				Err: fmt.Errorf("%s is a credential and cannot have a default", k.Name)}
		}
	}
	for name := range s.Flags {
		k, ok := known[name]
		if !ok {
			return nil, usagef("unknown flag --%s", name)
		}
		if k.Secret {
			return nil, usagef("--%s is a credential: set %s in the environment", name, k.Env)
		}
	}
	file, err := parseFile(s.File, known)
	if err != nil {
		return nil, err
	}
	env := s.Env
	if env == nil {
		env = func(string) (string, bool) { return "", false }
	}

	eff := Effective{}
	for _, k := range keys {
		v := Value{Secret: k.Secret}
		var ok bool
		if v.Val, ok = s.Flags[k.Name]; ok {
			v.From = "flag"
		} else if v.Val, ok = fromEnv(env, k); ok {
			v.From = "env"
		} else if v.Val, ok = file[k.Name]; ok {
			v.From = "file"
		} else if v.Val, ok = s.Defaults[k.Name]; ok {
			v.From = "default"
		}
		if ok {
			eff[k.Name] = v
		}
	}
	return eff, nil
}

// fromEnv is the value of the variable k names, if it names one and it is set.
func fromEnv(env func(string) (string, bool), k Key) (string, bool) {
	if k.Env == "" {
		return "", false
	}
	return env(k.Env)
}

// fileLimits bound a config file.
var fileLimits = yamlread.Limits{Bytes: 1 << 20, Files: 1, Total: 1 << 20, Nodes: 64 << 10, Width: 4 << 10, Depth: 64,
	KeyWork: 2 * (4 << 10) * (4 << 10)}

// parseFile reads scalars as their YAML text, so "09" and 09 both stay 09 and on stays on.
func parseFile(data []byte, known map[string]Key) (map[string]string, error) {
	out := map[string]string{}
	doc, err := yamlread.New(fileLimits).Parse(data)
	switch {
	case errors.Is(err, yamlread.ErrEmpty):
		return out, nil
	case errors.Is(err, yamlread.ErrDocuments):
		return nil, usagef("config file: one YAML document only")
	case err != nil:
		return nil, usagef("config file %v", err)
	}
	root := doc.Content[0]
	if root.Kind != yaml.MappingNode {
		return nil, usagef("config file: line %d: want a mapping of flag names to values", root.Line)
	}
	for i := 0; i+1 < len(root.Content); i += 2 {
		key, val := root.Content[i], root.Content[i+1]
		k, ok := known[key.Value]
		if !ok {
			return nil, usagef("config file: line %d: an unknown key", key.Line)
		}
		if k.Secret {
			return nil, usagef("config file: line %d: %s is a credential: set %s in the environment", key.Line, k.Name,
				k.Env)
		}
		if val.Kind != yaml.ScalarNode {
			return nil, usagef("config file: line %d: %s must be a single value", val.Line, k.Name)
		}
		if _, dup := out[k.Name]; dup {
			return nil, usagef("config file: line %d: %s is set twice", key.Line, k.Name)
		}
		out[k.Name] = val.Value
	}
	return out, nil
}

// Dump lists the effective config sorted by key, secrets left out.
func (e Effective) Dump() string {
	names := make([]string, 0, len(e))
	for n, v := range e {
		if !v.Secret {
			names = append(names, n)
		}
	}
	sort.Strings(names)
	var b strings.Builder
	for _, n := range names {
		fmt.Fprintf(&b, "%s = %s (%s)\n", n, strconv.Quote(e[n].Val), e[n].From)
	}
	return b.String()
}
