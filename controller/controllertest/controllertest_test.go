// SPDX-License-Identifier: BSD-3-Clause

package controllertest_test

import (
	"context"
	"reflect"
	"sync"
	"testing"

	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/controller/controllertest"
	"github.com/sineferro/tyto/internal/wire"
)

type key struct{}

func TestScripted(t *testing.T) {
	var gotCtx []any
	var mu sync.Mutex
	c := controllertest.New(func(ctx context.Context, s controllertest.Seen) controller.Answer {
		mu.Lock()
		gotCtx = append(gotCtx, ctx.Value(key{}))
		mu.Unlock()
		if s.Method == "PATCH" {
			return controller.Answer{Status: 400, Body: append([]byte("refused "), s.Body...)}
		}
		return controller.Answer{Status: 200, Header: []wire.Header{{Name: "ETag", Value: `"7"`}}, Body: []byte(s.Path)}
	})
	ctx := context.WithValue(context.Background(), key{}, "the caller's")
	get := c.Do(ctx, &controller.Request{Method: "GET", Path: "/redfish/v1/Systems/1", RawQuery: "$expand=.",
		Header: []wire.Header{{Name: "X-Auth-Token", Value: "t"}}})
	patch := c.Do(ctx, &controller.Request{Method: "PATCH", Path: "/redfish/v1/Systems/1",
		Body: []byte(`{"Boot":{}}`)})
	t.Run("each request gets the script's answer", func(t *testing.T) {
		if get.Status != 200 || string(get.Body) != "/redfish/v1/Systems/1" || len(get.Header) != 1 {
			t.Errorf("GET answered %d %v %q", get.Status, get.Header, get.Body)
		}
		if patch.Status != 400 || string(patch.Body) != `refused {"Boot":{}}` {
			t.Errorf("PATCH answered %d %q, want the script to have seen its body", patch.Status, patch.Body)
		}
		if !reflect.DeepEqual(gotCtx, []any{"the caller's", "the caller's"}) {
			t.Errorf("the script saw contexts %v, want the caller's each time", gotCtx)
		}
	})
	t.Run("every request is recorded in order, body read whole", func(t *testing.T) {
		want := []controllertest.Seen{
			{Method: "GET", Path: "/redfish/v1/Systems/1", RawQuery: "$expand=.", Header: []wire.Header{{Name: "X-Auth-Token",
				Value: "t"}}},
			{Method: "PATCH", Path: "/redfish/v1/Systems/1", Body: []byte(`{"Boot":{}}`)},
		}
		if got := c.Seen(); !reflect.DeepEqual(got, want) {
			t.Errorf("Seen = %+v, want %+v", got, want)
		}
	})
	t.Run("the record is the caller's to keep", func(t *testing.T) {
		seen := c.Seen()
		if len(seen) < 2 {
			t.Fatal("nothing recorded")
		}
		seen[0].Path, seen[0].Header[0].Value, seen[1].Body[0] = "changed", "changed", 'x'
		if again := c.Seen(); again[0].Path != "/redfish/v1/Systems/1" || again[0].Header[0].Value != "t" ||
			again[1].Body[0] != '{' {
			t.Error("changing what Seen returned changed the record")
		}
	})
}
