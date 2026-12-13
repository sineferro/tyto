// SPDX-License-Identifier: BSD-3-Clause

package record

import (
	"fmt"
	"runtime"
	"strings"
	"testing"
)

func TestTaskTable(t *testing.T) {
	t.Run("a monitor up to 2 KiB is linked, a longer one is not", func(t *testing.T) {
		var tt taskTable
		fits, long := "/"+strings.Repeat("t", 2<<10-1), "/"+strings.Repeat("t", 2<<10)
		tt.add(fits, 7)
		tt.add(long, 8)
		if got := tt.of(fits); got != 7 {
			t.Errorf("a monitor of 2 KiB links to %d, want 7", got)
		}
		if got := tt.of(long); got != 0 {
			t.Errorf("a monitor over 2 KiB links to %d, want none", got)
		}
	})
	t.Run("the table holds MaxTokens monitors; past them a new one links nothing, the old ones still do", func(t *testing.T) {
		var tt taskTable
		for i := 1; i <= MaxTokens; i++ {
			tt.add(fmt.Sprintf("/m/%d", i), i)
		}
		tt.add("/m/next", MaxTokens+1)
		if got := tt.of("/m/next"); got != 0 {
			t.Errorf("a monitor past the cap links to %d", got)
		}
		var spare taskTable
		for i := 1; i < MaxTokens; i++ {
			spare.add(fmt.Sprintf("/m/%d", i), i)
		}
		spare.add("/"+strings.Repeat("t", 2<<10), MaxTokens)
		if spare.add("/m/last", MaxTokens+1); spare.of("/m/last") != MaxTokens+1 {
			t.Error("a monitor too long to link took the table's last place")
		}
		if got := tt.of(fmt.Sprintf("/m/%d", MaxTokens)); got != MaxTokens {
			t.Errorf("the last monitor in the table links to %d, want %d", got, MaxTokens)
		}
	})
	t.Run("a monitor costs the table a hash, never its path", func(t *testing.T) {
		var tt taskTable
		const n = 8000
		var before, after runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&before)
		for i := range n {
			tt.add(fmt.Sprintf("/%06d%s", i, strings.Repeat("t", 2<<10-8)), i+1)
		}
		runtime.GC()
		runtime.ReadMemStats(&after)
		if kept := int64(after.HeapInuse) - int64(before.HeapInuse); kept > 4<<20 {
			t.Errorf("%d monitors of 2 KiB keep %d MiB in the table", n, kept>>20)
		}
	})
}
