// SPDX-License-Identifier: BSD-3-Clause

package vm

import (
	"encoding/json"
	"fmt"
	"io"
	"os"

	"github.com/sineferro/tyto/clock"
	"github.com/sineferro/tyto/internal/atrest"
	"github.com/sineferro/tyto/machine"
	"github.com/sineferro/tyto/machine/backend"
)

// holderMain is a process that holds the lock of the directory it is given until its input ends.
func holderMain() {
	f, err := atrest.Lock(clock.Real(), os.Args[1], true)
	if err != nil {
		os.Exit(9)
	}
	defer f.Close()
	fmt.Println("locked")
	_, _ = io.Copy(io.Discard, os.Stdin)
}

// orphanMain is a process that runs a host and says the process's id, and does nothing else.
func orphanMain() {
	var c struct {
		Settings
		Directory string
	}
	b, err := os.ReadFile(os.Args[0] + ".json")
	if err == nil {
		err = json.Unmarshal(b, &c)
	}
	if err != nil {
		os.Exit(9)
	}
	v, err := Open(c.Settings, Config{Directory: c.Directory, Computer: "host", Clock: clock.Real(),
		Tell: func(machine.Act) machine.Result { return machine.Result{} }})
	if err != nil {
		os.Exit(9)
	}
	v.Do(order(backend.Start, 1))
	fmt.Println(v.cur.cmd.Process.Pid)
	select {}
}
