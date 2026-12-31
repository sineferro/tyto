// SPDX-License-Identifier: BSD-3-Clause

package controller

import "testing"

func TestNamesOfAList(t *testing.T) {
	for name, c := range map[string]struct {
		tags, tag string
		want      bool
	}{
		"the one tag":                  {`"a"`, `"a"`, true},
		"another tag":                  {`"b"`, `"a"`, false},
		"the second of a list":         {`"b" , W/"a"`, `"a"`, true},
		"any":                          {`*`, `"a"`, true},
		"a comma within the tag":       {`"a,b"`, `"a,b"`, true},
		"a comma within a weak one":    {`"c", W/"a,b"`, `"a,b"`, true},
		"a part of a tag with a comma": {`"x,*,y"`, `"a"`, false},
		"a tag after one with a comma": {`"a,b","c"`, `"c"`, true},
		"tags with no marks":           {`b, a`, `a`, true},
		"a mark that is not closed":    {`"b, a`, `a`, true},
		"empty members":                {`, ,"a",`, `"a"`, true},
		"nothing":                      {``, `"a"`, false},
		"a resource that has no tag":   {`"b"`, ``, true},
	} {
		if got := names(c.tags, c.tag); got != c.want {
			t.Errorf("%s: names(%s, %s) = %v, want %v", name, c.tags, c.tag, got, c.want)
		}
	}
}
