// SPDX-License-Identifier: BSD-3-Clause

package roost

import (
	"math/rand/v2"
	"strconv"
	"testing"

	"go.yaml.in/yaml/v3"

	"github.com/sineferro/tyto/internal/yamlread"
)

// grown is a tree of random shape, some of its mappings wide enough to cost key work.
func grown(r *rand.Rand, depth int) *yaml.Node {
	n := &yaml.Node{Kind: yaml.ScalarNode}
	if depth == 0 || r.IntN(4) == 0 {
		return n
	}
	wide := r.IntN(5)
	if r.IntN(20) == 0 {
		wide, depth = 300, 1
	}
	if n.Kind = yaml.SequenceNode; r.IntN(2) == 0 {
		n.Kind = yaml.MappingNode
	}
	for i := range wide {
		if n.Kind == yaml.MappingNode {
			n.Content = append(n.Content, &yaml.Node{Kind: yaml.ScalarNode, Value: strconv.Itoa(i)})
		}
		n.Content = append(n.Content, grown(r, depth-1))
	}
	return n
}

// A shape charges a budget as the document it was taken of does: refused by the same limit, with as many nodes left.
func TestShapeCharges(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	refused := map[error]int{}
	for range 3000 {
		doc := &yaml.Node{Kind: yaml.DocumentNode, Content: []*yaml.Node{grown(r, 6)}}
		lim := yamlread.Limits{Nodes: 1 + r.IntN(1500), Width: 2 + r.IntN(400), Depth: 3 + r.IntN(6), KeyWork: r.IntN(400000)}
		walked, charged := yamlread.New(lim), yamlread.New(lim)
		want, got := walked.Walk(doc), shapeOf(doc).charge(charged)
		if got != want || charged.NodesLeft() != walked.NodesLeft() {
			t.Fatalf("under %+v the shape is charged %v, %d nodes left; the document %v, %d", lim, got, charged.NodesLeft(),
				want, walked.NodesLeft())
		}
		refused[want]++
	}
	for _, err := range []error{nil, yamlread.ErrNodes, yamlread.ErrWidth, yamlread.ErrDepth, yamlread.ErrKeyWork} {
		if refused[err] == 0 {
			t.Errorf("no document ended as %v: the comparison above does not cover it", err)
		}
	}
}

// Charging a shape makes no node of the document again.
func TestShapeChargesInPlace(t *testing.T) {
	doc := &yaml.Node{Kind: yaml.SequenceNode}
	for range 20000 {
		doc.Content = append(doc.Content, &yaml.Node{Kind: yaml.SequenceNode, Content: []*yaml.Node{{Kind: yaml.ScalarNode}}})
	}
	s := shapeOf(doc)
	if n := testing.AllocsPerRun(5, func() {
		if err := s.charge(yamlread.New(yamlread.Limits{Nodes: 1 << 20, Width: 1 << 20, Depth: 8, KeyWork: 1})); err != nil {
			t.Fatal(err)
		}
	}); n > 100 {
		t.Errorf("charging %d nodes allocates %v times", len(s), n)
	}
}
