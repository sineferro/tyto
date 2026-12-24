// SPDX-License-Identifier: BSD-3-Clause

package serve

import (
	"encoding/json"
	"net"
	"testing"

	"github.com/sineferro/roost/testing/machines"
	"github.com/sineferro/tyto/node/nodetest"
)

// operatorAt is the node whose operator listener a serve printed.
type operatorAt struct{ nodetest.TCPAdmin }

func (operatorAt) RedfishAddr() net.Addr { return nil }

func TestServeTestCA(t *testing.T) {
	t.Setenv("TYTO_TEST_FAMILY", "")
	mo := modelledFrom(t, machines.Named(t, "integrity"))
	refusedWithCode(t, "", 2, "--test-ca", mo.alone("--bundle", mo.bundle, "--test-ca")...)
	// A node that attests no part has nothing for a test CA to sign, so the CA is a mistake in its command line.
	unattested := "attests none"
	refusedWithCode(t, "", 2, unattested, modelled(t).alone("--test-ca", "--deployment-id", "lab-a")...)
	refusedWithCode(t, rootDump(t), 2, unattested, "--replay", "x", "--addr", "127.0.0.1:0", "--admin-addr",
		"127.0.0.1:0", "--family", "dmtf", "--test-ca", "--deployment-id", "lab-a")
	root := func(args ...string) (int, string) {
		_, admin, _ := launched(t, "", mo.alone(append([]string{"--bundle", mo.bundle}, args...)...)...)
		code, body := nodetest.AdminSend(t, operatorAt{nodetest.TCPAdmin(admin)}, "GET", "/admin/v1/attestation/root", "")
		var got struct{ Root string }
		if code == 200 && json.Unmarshal([]byte(body), &got) != nil {
			t.Fatalf("the root answers %q", body)
		}
		return code, got.Root
	}
	codeA, a := root("--test-ca", "--deployment-id", "lab-a")
	_, again := root("--test-ca", "--deployment-id", "lab-a")
	_, b := root("--test-ca", "--deployment-id", "lab-b")
	if codeA != 200 || a == "" || a != again || a == b {
		t.Errorf("roots %d %.40q, %.40q and %.40q; want lab-a's twice and lab-b's apart", codeA, a, again, b)
	}
	if code, _ := root("--deployment-id", "lab-a"); code != 404 {
		t.Errorf("with no test CA the root answers %d, want 404", code)
	}
}
