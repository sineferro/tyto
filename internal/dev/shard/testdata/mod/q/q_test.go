// SPDX-License-Identifier: BSD-3-Clause

package q

import (
	"testing"
	"time"
)

func TestIt(t *testing.T) { time.AfterFunc(time.Hour, func() {}).Stop() }
