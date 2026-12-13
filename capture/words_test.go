// SPDX-License-Identifier: BSD-3-Clause

package capture

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"syscall"
	"testing"

	"github.com/sineferro/tyto/internal/wire"
)

func TestDescribe(t *testing.T) {
	const quoted = "QUOTED-BY-THE-LIBRARY"
	library := errors.New("x509: cannot parse URI " + quoted)
	_, malformed := wire.ReadRequest(bufio.NewReader(strings.NewReader("NOT A REQUEST LINE " + quoted + "\r\n\r\n")))
	for _, c := range []struct {
		err  error
		want string
	}{
		{errRefused, "refused by policy"},
		{errRedacted, "its target holds a redaction"},
		{fmt.Errorf("%w: %w", wire.ErrHandshake, errPin), "pin"},
		{wire.ErrTimeout, "timeout"},
		{wire.ErrBodyOver, "body over 1024 bytes"},
		{malformed, malformed.Error()},
		{fmt.Errorf("%w: %w", wire.ErrHandshake, library), "tls handshake failed"},
		{fmt.Errorf("%w: %w", wire.ErrHandshake, tls.AlertError(40)), "tls handshake failed"},
		{&net.OpError{Op: "read", Net: "tcp", Err: os.NewSyscallError("read", syscall.ECONNRESET)}, "reset"},
		{&net.OpError{Op: "write", Net: "tcp", Err: os.NewSyscallError("write", syscall.EPIPE)}, "reset"},
		{&net.OpError{Op: "dial", Net: "tcp", Err: os.NewSyscallError("connect", syscall.ECONNREFUSED)}, "refused"},
		{io.ErrUnexpectedEOF, "EOF"},
		{io.EOF, "EOF"},
		{context.Canceled, "cancelled"},
		{errors.Join(errors.New("dial 10.0.0.1: "+quoted), errors.New("dial 10.0.0.2: "+quoted)), "connection failed"},
		{library, "connection failed"},
	} {
		if got := describe(c.err, 1024); got != c.want || strings.Contains(got, quoted) {
			t.Errorf("describe(%v) = %q, want %q", c.err, got, c.want)
		}
	}
}

// TestWordsReadBack pins that a resume reads back, from a line's words, each error the run's decisions tell apart,
// and no other.
func TestWordsReadBack(t *testing.T) {
	for _, err := range []error{errRefused, errEventStream, errPin, wire.ErrTimeout, errCoding, errRedacted,
		wire.ErrBodyOver} {
		if back := errorOf(describe(err, 1024), 1024); back != err {
			t.Errorf("%v read back as %v", err, back)
		}
	}
	if back := errorOf("connection failed", 1024); errors.Is(back, errRedacted) || errors.Is(back, errRefused) {
		t.Errorf("other words read back as %v", back)
	}
}

func TestLoggerRedacts(t *testing.T) {
	var out bytes.Buffer
	const secret = "a-secret-value"
	log := logger(Env{Stderr: &out})
	for _, key := range []string{"X-Auth-Token", "Authorization", "Set-Cookie", "Cookie", "Proxy-Authorization", "X-CSRF-Token",
		"WWW-Authenticate", "Proxy-Authenticate", "Password"} {
		out.Reset()
		log.Info("line", key, secret, "target", "kept")
		if strings.Contains(out.String(), secret) || !strings.Contains(out.String(), "kept") {
			t.Errorf("logging %s: %q; want its value redacted and the others kept", key, out.String())
		}
	}
}
