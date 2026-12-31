// SPDX-License-Identifier: BSD-3-Clause

package p

import "sync"

func Start() {
	var all sync.WaitGroup
	all.Go(func() {})
	all.Wait()
}
