// SPDX-License-Identifier: BSD-3-Clause

package author

import (
	"bytes"
	"encoding/json"
	"slices"
	"strconv"
	"strings"

	"github.com/sineferro/tyto/internal/credential"
	"github.com/sineferro/tyto/internal/wire"
)

// headsOf is the headers hs, each formed, of a body of the length given.
func headsOf(hs []wire.Header, length int) []headShape {
	var out []headShape
	for _, h := range hs {
		if !headerToken.MatchString(h.Name) {
			out = append(out, headShape{redacted: -1})
			continue
		}
		v, whole := formedValue(h.Name, h.Value, length)
		redacted := -1
		if n, ok := credential.Redacted(h.Value); ok {
			redacted = n
		}
		out = append(out, headShape{name: h.Name, value: v, whole: whole, redacted: redacted})
	}
	return out
}

// stating is the headers hs as an answer the family states writes them: each a form, its value as captured where it is a
// form tyto knows the shape of, the length of a body of the length given, else blank; and a judgement naming the headers
// left blank or cut. Where over, the value the family states of a header, in stated, stands over the captured one;
// else only over one left blank or cut, and a judgement names those kept, which it counts.
func stating(hs []headShape, stated [][]string, over bool, length int) (List, []string, int) {
	var out List
	var blank, kept []string
	seen := map[string]int{}
	for _, h := range hs {
		if h.name == "" {
			blank = append(blank, "?")
			continue
		}
		v, ok := h.value, h.whole
		if strings.EqualFold(h.name, "Content-Length") {
			v = strconv.Itoa(length)
		}
		i := headerAt(stated, h.name, seen[strings.ToLower(h.name)])
		seen[strings.ToLower(h.name)]++
		switch {
		case i >= 0 && over:
			v, ok = stated[i][1], true
		case i >= 0 && !ok:
			v, ok = stated[i][1], true
			kept = append(kept, h.name)
		}
		if !ok {
			blank = append(blank, h.name)
		}
		out = append(out, List{h.name, v})
	}
	var notes []string
	if len(blank) > 0 {
		notes = append(notes, "no form tyto knows the shape of, so blank or cut: "+strings.Join(blank, ", "))
	}
	if len(kept) > 0 {
		notes = append(notes, "no form tyto knows the shape of, so kept as the family states them: "+strings.Join(kept, ", "))
	}
	return out, notes, len(kept)
}

// headerAt is the index in stated of the nth time it states the header name, or of the last where it states it fewer
// times, -1 where it states it none.
func headerAt(stated [][]string, name string, n int) int {
	i := -1
	for j, s := range stated {
		if len(s) == 2 && strings.EqualFold(s[0], name) {
			if i = j; n == 0 {
				break
			}
			n--
		}
	}
	return i
}

// formedValue is a header's value as proposed, and whether it is the value whole: a length is the proposed body's; a
// content type and the others tyto knows the shape of are kept where they have it; an authentication challenge keeps
// its scheme alone; any other value, a date's among them, is blank.
func formedValue(name, v string, length int) (string, bool) {
	switch n := strings.ToLower(name); {
	case n == "content-length":
		return strconv.Itoa(length), true
	case n == "www-authenticate":
		s := authScheme.FindString(v)
		return s, s == v && s != ""
	case headerForms[n] != nil && headerForms[n].MatchString(v):
		return v, true
	}
	return "", false
}

// formedBody is a body as proposed, and judgements: a JSON object of at most 4 KiB with each text that is no form left
// blank, or none.
func formedBody(b []byte) (string, []string) {
	switch m, ok := object(b); {
	case len(b) == 0:
		return "", nil
	case len(b) > maxAnswerBody:
		return "", []string{"the body is over 4 KiB: write it by hand"}
	case !ok:
		return "", []string{"the body is no JSON object: write it by hand"}
	case longName(m):
		return "", []string{"a member's name is over 64 characters: write the body by hand"}
	default:
		return string(jsonOf(formed(m))), nil
	}
}

// longName says whether v names a member, at any depth, by more than a name a form has.
func longName(v any) bool {
	switch v := v.(type) {
	case Map:
		return slices.ContainsFunc(v, func(m Member) bool { return len(m.Key) > maxRegistry || longName(m.Val) })
	case List:
		return slices.ContainsFunc(v, longName)
	}
	return false
}

// formed is v with each value that is no form blank: a registry's message id or code, a type and a severity are forms;
// a number is a value, made 0, and null and a truth are forms.
func formed(v any) any {
	switch v := v.(type) {
	case Map:
		out := make(Map, len(v))
		for i, m := range v {
			out[i] = Member{m.Key, formed(m.Val)}
		}
		return out
	case List:
		out := make(List, len(v))
		for i, e := range v {
			out[i] = formed(e)
		}
		return out
	case string:
		if len(v) <= maxRegistry && (registryID.MatchString(v) || odataType.MatchString(v) || severities[v]) {
			return v
		}
		return ""
	case Raw:
		if v != "null" {
			return Raw("0")
		}
	}
	return v
}

// jsonOf is v, as object reads it, written as compact JSON in the order read.
func jsonOf(v any) []byte {
	var b bytes.Buffer
	var write func(v any)
	str := func(s string) {
		enc := json.NewEncoder(&b)
		enc.SetEscapeHTML(false)
		_ = enc.Encode(s)
		b.Truncate(b.Len() - 1)
	}
	write = func(v any) {
		switch v := v.(type) {
		case Map:
			b.WriteByte('{')
			for i, m := range v {
				if i > 0 {
					b.WriteByte(',')
				}
				str(m.Key)
				b.WriteByte(':')
				write(m.Val)
			}
			b.WriteByte('}')
		case List:
			b.WriteByte('[')
			for i, e := range v {
				if i > 0 {
					b.WriteByte(',')
				}
				write(e)
			}
			b.WriteByte(']')
		case string:
			str(v)
		case Raw:
			b.WriteString(string(v))
		case bool:
			b.WriteString(strconv.FormatBool(v))
		}
	}
	write(v)
	return b.Bytes()
}
