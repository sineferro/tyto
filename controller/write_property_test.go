// SPDX-License-Identifier: BSD-3-Clause

package controller_test

import (
	"reflect"
	"testing"

	"github.com/sineferro/roost/redfish/rfbody"
	"github.com/sineferro/tyto/controller"
)

// A property a write sets is the view's parse of it, with no copy of it in between.
func TestPropertyIsTheViewsSet(t *testing.T) {
	if got, want := reflect.TypeOf(controller.Property{}), reflect.TypeOf(rfbody.Set{}); got != want {
		t.Errorf("a controller property is a %v, want the view's %v", got, want)
	}
}
