// SPDX-License-Identifier: BSD-3-Clause

//go:build linux

// Espiflash reaches the flash of the host's chipset from a BMC's Linux, by the ioctls of its driver's device. The live test
// builds it for the controller and runs it there, as the public image has no tool for that device.
//
//	espiflash read AT LENGTH    writes what the flash holds to the standard output
//	espiflash erase AT LENGTH   erases it, 4 KiB at a time
//	espiflash write AT          writes the standard input to it
package main

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
	"strconv"
	"syscall"
	"time"
	"unsafe"
)

const (
	device = "/dev/aspeed-espi-flash"
	// The driver's requests, each of a length and a pointer, which are 8 bytes on the 32-bit controller.
	getPacket = 0x8008b830
	putPacket = 0x4008b831

	cycleRead, cycleWrite, cycleErase = 0, 1, 2
	block, codeOfBlock                = 4 << 10, 1
	perRead, perWrite                 = 4 << 10, 256
	patience                          = 20 * time.Second
)

// completions is whether a cycle type that completes a request ends it.
var completions = map[byte]bool{0x06: true, 0x09: false, 0x0b: false, 0x0d: true, 0x0f: true}

var errRefused = errors.New("the chipset completed the request as failed")

func ioctl(f *os.File, request uintptr, packet []byte) error {
	arg := struct {
		n  uint32
		at *byte
	}{uint32(len(packet)), &packet[0]}
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), request, uintptr(unsafe.Pointer(&arg)))
	runtime.KeepAlive(packet)
	if errno != 0 {
		return errno
	}
	return nil
}

// tried does an ioctl until the driver neither is busy nor has nothing to give.
func tried(f *os.File, request uintptr, packet []byte) error {
	for deadline := time.Now().Add(patience); ; time.Sleep(time.Millisecond) {
		err := ioctl(f, request, packet)
		waits := errors.Is(err, syscall.EBUSY) || errors.Is(err, syscall.EAGAIN) || errors.Is(err, syscall.ENODATA)
		if !waits || time.Now().After(deadline) {
			return err
		}
	}
}

// access has one request carried out, and gives the data that came with its completion.
func access(f *os.File, cycle byte, at uint32, length int, data []byte) ([]byte, error) {
	packet := binary.BigEndian.AppendUint32([]byte{cycle, byte(length >> 8 & 0xf), byte(length)}, at)
	if err := tried(f, putPacket, append(packet, data...)); err != nil {
		return nil, fmt.Errorf("the request: %w", err)
	}
	var out []byte
	for {
		answer := make([]byte, 3+perRead)
		if err := tried(f, getPacket, answer); err != nil {
			return nil, fmt.Errorf("the completion: %w", err)
		}
		last, known := completions[answer[0]]
		if !known {
			return nil, errRefused
		}
		if answer[0] != 0x06 {
			n := int(answer[1]&0xf)<<8 | int(answer[2])
			if n == 0 {
				n = perRead
			}
			out = append(out, answer[3:3+n]...)
		}
		if last {
			return out, nil
		}
	}
}

func run(args []string) error {
	if len(args) < 2 {
		return errors.New("usage: espiflash read|erase|write AT [LENGTH]")
	}
	from, err := strconv.ParseUint(args[1], 0, 32)
	if err != nil {
		return err
	}
	at, length := uint32(from), 0
	if len(args) > 2 {
		if length, err = strconv.Atoi(args[2]); err != nil {
			return err
		}
	}
	fd, err := syscall.Open(device, syscall.O_RDWR|syscall.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	f := os.NewFile(uintptr(fd), device)
	defer f.Close()
	switch args[0] {
	case "read":
		for done := 0; done < length; done += perRead {
			n := min(perRead, length-done)
			data, err := access(f, cycleRead, at+uint32(done), n, nil)
			if err != nil {
				return err
			}
			if len(data) != n {
				return fmt.Errorf("a read of %d bytes had %d", n, len(data))
			}
			if _, err := os.Stdout.Write(data); err != nil {
				return err
			}
		}
	case "erase":
		for done := 0; done < length; done += block {
			if _, err := access(f, cycleErase, at+uint32(done), codeOfBlock, nil); err != nil {
				return err
			}
		}
	case "write":
		data, err := io.ReadAll(os.Stdin)
		if err != nil {
			return err
		}
		for done := 0; done < len(data); done += perWrite {
			part := data[done:min(done+perWrite, len(data))]
			if _, err := access(f, cycleWrite, at+uint32(done), len(part), part); err != nil {
				return err
			}
		}
	default:
		return errors.New("no such command")
	}
	return nil
}

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Println("espiflash:", err) // the standard output, which is what the test's shell keeps
		os.Exit(1)
	}
}
