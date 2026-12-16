// SPDX-License-Identifier: BSD-3-Clause

package author

import (
	"bytes"
	"cmp"
	"io"
	"io/fs"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"
)

// now is the file of the roost as it would be with what the run has proposed so far applied, nil where neither holds
// it: a run's proposals hold to what its other captures propose as a roost holds to what is applied.
func (p *proposer) now(file string) *yaml.Node {
	if n, ok := p.r().applied[file]; ok {
		return n
	}
	return p.doc(file)
}

// apply puts f in the file it goes in as the run holds it, as an applier would: a file made, a value put at its place,
// or a list's entries added to the list there.
func (p *proposer) apply(f Fragment) {
	rd := p.r()
	doc, ok := rd.applied[f.File]
	if !ok {
		doc = clone(p.doc(f.File))
	}
	rd.applied[f.File] = applied(doc, f)
	rd.forget(f)
}

// applied is doc with f applied; doc is changed in place where it is there.
func applied(doc *yaml.Node, f Fragment) *yaml.Node {
	if f.Create || doc == nil || len(doc.Content) == 0 || doc.Content[0].Kind != yaml.MappingNode {
		if f.Create {
			return nodeOf(f.Value)
		}
		doc = &yaml.Node{Kind: yaml.DocumentNode, Content: []*yaml.Node{{Kind: yaml.MappingNode, Tag: "!!map"}}}
	}
	cur := doc.Content[0]
	segs := strings.Split(f.At, "/")[1:]
	for i, seg := range segs {
		key := unescaped(seg)
		if n, err := strconv.Atoi(key); err == nil && cur.Kind == yaml.SequenceNode {
			// A gap's pointer names an entry of a list the file holds already.
			if n < 0 || n >= len(cur.Content) {
				break
			}
			if i < len(segs)-1 {
				cur = cur.Content[n]
				continue
			}
			cur.Content[n] = nodeOf(Map{{"v", f.Value}}).Content[0].Content[1]
			break
		}
		at := -1
		for j := 0; j+1 < len(cur.Content); j += 2 {
			if cur.Content[j].Value == key {
				at = j + 1
			}
		}
		if i < len(segs)-1 {
			if at < 0 || cur.Content[at].Kind != yaml.MappingNode && cur.Content[at].Kind != yaml.SequenceNode {
				next := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
				cur.Content, at = setKey(cur.Content, at, key, next)
			}
			cur = cur.Content[at]
			continue
		}
		v := nodeOf(Map{{key, f.Value}}).Content[0].Content[1]
		if _, list := f.Value.(List); list && !f.Replace && at >= 0 && cur.Content[at].Kind == yaml.SequenceNode {
			cur.Content[at].Content = append(cur.Content[at].Content, v.Content...)
			break
		}
		cur.Content, _ = setKey(cur.Content, at, key, v)
	}
	return doc
}

// setKey puts v as the value at index at of a mapping's content, or adds key with v where at is none, and gives the
// content and v's index.
func setKey(content []*yaml.Node, at int, key string, v *yaml.Node) ([]*yaml.Node, int) {
	if at >= 0 {
		content[at] = v
		return content, at
	}
	return append(content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key}, v), len(content) + 1
}

// nodeOf is the document of v as tyto writes it.
func nodeOf(v any) *yaml.Node {
	var doc yaml.Node
	if err := yaml.Unmarshal(Emit(v), &doc); err != nil || len(doc.Content) == 0 {
		return &yaml.Node{Kind: yaml.DocumentNode, Content: []*yaml.Node{{Kind: yaml.MappingNode, Tag: "!!map"}}}
	}
	return &doc
}

// clone is a copy of n that shares nothing with it.
func clone(n *yaml.Node) *yaml.Node {
	if n == nil {
		return nil
	}
	c := *n
	c.Content = make([]*yaml.Node, len(n.Content))
	for i, x := range n.Content {
		c.Content[i] = clone(x)
	}
	c.Alias = clone(n.Alias)
	return &c
}

// treeFS is the tree as the run holds it, with extra applied too: what a load of the tree reads once all is applied.
func (p *proposer) treeFS(tree string, extra ...Fragment) (fs.FS, error) {
	root := "platforms/" + tree + "/"
	base, err := fs.Sub(p.o.roost.Dir().FS(), strings.TrimSuffix(root, "/"))
	if err != nil {
		return nil, err
	}
	docs := map[string]*yaml.Node{}
	for file, doc := range p.r().applied {
		if name, ok := strings.CutPrefix(file, root); ok {
			docs[name] = doc
		}
	}
	for _, f := range extra {
		name, ok := strings.CutPrefix(f.File, root)
		if !ok || f.Value == nil {
			continue
		}
		doc, held := docs[name]
		if !held {
			doc = p.doc(f.File)
		}
		docs[name] = applied(clone(doc), f)
	}
	o := overlay{base: base, files: map[string][]byte{}}
	for name, doc := range docs {
		// Two spaces to a level, as sized counts a file.
		var b bytes.Buffer
		e := yaml.NewEncoder(&b)
		e.SetIndent(2)
		if err := cmp.Or(e.Encode(doc), e.Close()); err != nil {
			return nil, err
		}
		o.files[name] = b.Bytes()
	}
	return o, nil
}

// names are the names of the entries of the roost's directory dir as the run holds it: those on disk and the files the
// run makes in it, sorted; an error where it is neither.
func (p *proposer) names(dir string) ([]string, error) {
	es, err := fs.ReadDir(p.o.roost.Dir().FS(), dir)
	var out []string
	for _, e := range es {
		out = append(out, e.Name())
	}
	for file := range p.r().applied {
		if path.Dir(file) == dir && !slices.Contains(out, path.Base(file)) {
			out = append(out, path.Base(file))
		}
	}
	if err != nil && len(out) == 0 {
		return nil, err
	}
	slices.Sort(out)
	return out, nil
}

// overlay is a tree on disk with the files a run would write laid over it.
type overlay struct {
	base  fs.FS
	files map[string][]byte // by their path in the tree
}

func (o overlay) Open(name string) (fs.File, error) {
	if data, ok := o.files[name]; ok {
		return &memFile{info: info{name: path.Base(name), size: len(data)}, r: bytes.NewReader(data)}, nil
	}
	es, err := o.ReadDir(name)
	if err == nil {
		return &memDir{info: info{name: path.Base(name), dir: true}, entries: es}, nil
	}
	return o.base.Open(name)
}

func (o overlay) Stat(name string) (fs.FileInfo, error) {
	if data, ok := o.files[name]; ok {
		return info{name: path.Base(name), size: len(data)}, nil
	}
	return fs.Stat(o.base, name)
}

// ReadDir is the entries of the directory name, those the run writes among them, sorted; an error where name is no
// directory of either.
func (o overlay) ReadDir(name string) ([]fs.DirEntry, error) {
	es, err := fs.ReadDir(o.base, name)
	written := false
	for file, data := range o.files {
		if path.Dir(file) != name {
			continue
		}
		written = true
		i := slices.IndexFunc(es, func(e fs.DirEntry) bool { return e.Name() == path.Base(file) })
		e := fs.FileInfoToDirEntry(info{name: path.Base(file), size: len(data)})
		if i >= 0 {
			es[i] = e
		} else {
			es = append(es, e)
		}
	}
	if err != nil && !written {
		return nil, err
	}
	slices.SortFunc(es, func(a, b fs.DirEntry) int { return strings.Compare(a.Name(), b.Name()) })
	return es, nil
}

// info is what a file or directory of an overlay says of itself.
type info struct {
	name string
	size int
	dir  bool
}

func (i info) Name() string       { return i.name }
func (i info) Size() int64        { return int64(i.size) }
func (i info) ModTime() time.Time { return time.Time{} }
func (i info) IsDir() bool        { return i.dir }
func (i info) Sys() any           { return nil }

func (i info) Mode() fs.FileMode {
	if i.dir {
		return fs.ModeDir | 0o555
	}
	return 0o444
}

type memFile struct {
	info info
	r    *bytes.Reader
}

func (f *memFile) Stat() (fs.FileInfo, error) { return f.info, nil }
func (f *memFile) Read(b []byte) (int, error) { return f.r.Read(b) }
func (f *memFile) Close() error               { return nil }

type memDir struct {
	info    info
	entries []fs.DirEntry
}

func (d *memDir) Stat() (fs.FileInfo, error) { return d.info, nil }
func (d *memDir) Read([]byte) (int, error)   { return 0, fs.ErrInvalid }
func (d *memDir) Close() error               { return nil }

func (d *memDir) ReadDir(n int) ([]fs.DirEntry, error) {
	if n <= 0 {
		es := d.entries
		d.entries = nil
		return es, nil
	}
	if len(d.entries) == 0 {
		return nil, io.EOF
	}
	k := min(n, len(d.entries))
	es := d.entries[:k]
	d.entries = d.entries[k:]
	return es, nil
}
