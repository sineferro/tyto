// SPDX-License-Identifier: BSD-3-Clause

// Command toolprobe is the fixture tool of the executor's tests: it reports how it was run, or misbehaves as it is told.
// The first word it does not know as an option is its mode; -d and the word after it are an option.
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"time"
)

type file struct {
	Flag    string `json:"flag"`
	Path    string `json:"path"`
	Mode    string `json:"mode"`
	Content string `json:"content"`
}

type report struct {
	Argv    []string `json:"argv"`
	Env     []string `json:"env"`
	Cwd     string   `json:"cwd"`
	CwdMode string   `json:"cwdMode"`
	Entries []string `json:"entries"`
	Files   []file   `json:"files"`
	Cmdline string   `json:"cmdline"`
}

func main() {
	args := os.Args[1:]
	var rest []string
	var files []file
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "-d":
			i++
		case "--login-file", "--token-file":
			if i+1 < len(args) {
				f := file{Flag: args[i], Path: args[i+1]}
				if fi, err := os.Stat(f.Path); err == nil {
					f.Mode = fi.Mode().String()
				}
				b, _ := os.ReadFile(f.Path)
				f.Content = string(b)
				files = append(files, f)
				i++
			}
		default:
			rest = append(rest, args[i])
		}
	}
	if len(rest) == 0 {
		return
	}
	switch rest[0] {
	case "dump":
		cwd, _ := os.Getwd()
		r := report{Argv: args, Env: os.Environ(), Cwd: cwd, Files: files}
		if fi, err := os.Stat(cwd); err == nil {
			r.CwdMode = fi.Mode().String()
		}
		es, _ := os.ReadDir(cwd)
		for _, e := range es {
			r.Entries = append(r.Entries, e.Name())
		}
		b, _ := os.ReadFile("/proc/self/cmdline")
		r.Cmdline = string(b)
		_ = json.NewEncoder(os.Stdout).Encode(r)
	case "exit":
		n, _ := strconv.Atoi(rest[1])
		fmt.Fprint(os.Stderr, "stderr-marker")
		os.Exit(n)
	case "sleep":
		time.Sleep(time.Hour)
	case "nap":
		n, _ := strconv.Atoi(rest[1])
		time.Sleep(time.Duration(n) * time.Millisecond)
	case "flood":
		n, _ := strconv.Atoi(rest[1])
		out := os.Stdout
		if len(rest) > 2 && rest[2] == "err" {
			out = os.Stderr
		}
		buf := make([]byte, 64<<10)
		for n > 0 {
			k := min(n, len(buf))
			if _, err := out.Write(buf[:k]); err != nil {
				return
			}
			n -= k
		}
	case "grandchild", "leave":
		w, err := os.OpenFile(rest[1], os.O_WRONLY, 0)
		if err != nil {
			os.Exit(9)
		}
		ready, told, err := os.Pipe()
		if err != nil {
			os.Exit(9)
		}
		child := exec.Command(os.Args[0], "hold")
		child.Stdout, child.Stderr, child.ExtraFiles = os.Stdout, os.Stderr, []*os.File{w, told}
		if err := child.Start(); err != nil {
			os.Exit(9)
		}
		w.Close()
		told.Close()
		// the tool ends only once its child holds what it is to hold
		_, _ = ready.Read(make([]byte, 1))
		if rest[0] == "grandchild" {
			time.Sleep(time.Hour)
		}
	case "hold":
		// the FIFO's reader learns from this byte that the child holds the FIFO and the outputs
		if _, err := os.NewFile(3, "fifo").Write([]byte{1}); err != nil {
			os.Exit(9)
		}
		told := os.NewFile(4, "told")
		_, _ = told.Write([]byte{1})
		told.Close()
		time.Sleep(time.Hour)
	case "lock":
		// takes away what removing the run's directory needs: of its home, of a directory in it, or of the one above
		cwd, _ := os.Getwd()
		switch rest[1] {
		case "home":
			_ = os.Chmod(cwd, 0o500)
		case "tree":
			_ = os.MkdirAll(cwd+"/ro/deeper", 0o700)
			_ = os.WriteFile(cwd+"/ro/deeper/f", nil, 0o600)
			_ = os.Chmod(cwd+"/ro/deeper", 0o500)
			_ = os.Chmod(cwd+"/ro", 0)
		case "parent":
			_ = os.Chmod(cwd+"/..", 0o500)
		}
	}
}
