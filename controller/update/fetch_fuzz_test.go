// SPDX-License-Identifier: BSD-3-Clause

package update

import (
	"encoding/json"
	"net/url"
	"slices"
	"strings"
	"testing"
)

// FuzzSimpleRequest holds the SimpleUpdate body reader to what it promises: a body it takes names an address with a host
// and no login, whose scheme is one it was given: the address as a standard decode of the same body reads it, or that
// behind the scheme of the protocol the body names, and one that reads the same again. One it refuses is refused by one
// of its three faults, whose value is never more than the body held and never holds a login
// nor a query.
func FuzzSimpleRequest(f *testing.F) {
	for _, s := range []string{
		`{"ImageURI":"https://192.0.2.1/fw.bin","TransferProtocol":"HTTPS"}`,
		`{"ImageURI":"http://192.0.2.1:8080/fw.bin"}`,
		`{"ImageURI":"http://192.0.2.1/fw.bin","TransferProtocol":"HTTPS","Username":"u","Password":"p","Oem":{}}`,
		`{"ImageURI":"https://192.0.2.1/fw.bin","Targets":["/redfish/v1/UpdateService/FirmwareInventory/BMC"]}`,
		`{"ImageURI":"https://192.0.2.1/fw.bin","@Redfish.OperationApplyTime":"OnReset"}`,
		`{"ImageURI":"https://192.0.2.1/fw.bin","@Redfish.OperationApplyTime":"Never"}`,
		`{"ImageURI":"https://user:pw@192.0.2.1/fw.bin"}`,
		`{"ImageURI":"https://192.0.2.1/x","TransferProtocol":"a@b"}`,
		`{"ImageURI":"https://192.0.2.1/fw.bin?sig=x","Targets":["u:pw@x"],"@Redfish.OperationApplyTime":"OnReset"}`,
		`{"ImageURI":"user:p/w@192.0.2.1/fw.bin","TransferProtocol":"HTTPS"}`,
		`{"ImageURI":"//192.0.2.1/fw.bin","TransferProtocol":"HTTPS"}`,
		`{"ImageURI":"http://192.0.2.1/fw.bin","TransferProtocol":"HTTPS"}`,
		`{"ImageURI":"192.0.2.1:8080//fw.bin","TransferProtocol":"HTTP"}`,
		`{"ImageURI":"fw.example:8080/fw.bin","TransferProtocol":"HTTPS"}`,
		`{"ImageURI":"http:/192.0.2.1/fw.bin","TransferProtocol":"HTTPS"}`,
		`{"ImageURI":"user:8/w@192.0.2.1/fw.bin","TransferProtocol":"HTTPS"}`,
		`{"ImageURI":"192.0.2.1/fw.bin"}`,
		`{"ImageURI":"https://192.0.2.1/a\u202eb"}`,
		`{"ImageURI":"ftp://192.0.2.1/fw.bin"}`,
		`{"ImageURI":"ftp://192.0.2.1/fw.bin?sig=x#y@z"}`,
		`{"ImageURI":"https:///fw.bin"}`,
		`{"ImageURI":"https://192.0.2.1/a b"}`,
		`{"ImageURI":"/fw.bin","TransferProtocol":"FTP"}`,
		`{"ImageURI":"https://[::1]:99999/x"}`,
		`{"ImageURI":"","TransferProtocol":"HTTP"}`,
		`{"ImageURI":7}`,
		`{"ImageURI":"https://192.0.2.1/x","ImageURI":"https://192.0.2.2/x"}`,
		`{"ImageURI":"https://192.0.2.1/x","Targets":["/redfish/v1/UpdateService/FirmwareInventory/GPU",""]}`,
		`{"ImageURI":"https://192.0.2.1/x","Targets":[]}`,
		`{"ImageURI":"https://192.0.2.1/x","Targets":"/redfish/v1/Managers/1"}`,
		`{"ImageURI":"https://192.0.2.1/x","Targets":[7]}`,
		`[]`, `null`, ``, `{`,
	} {
		f.Add(s)
	}
	protocols := []string{"HTTP", "HTTPS"}
	f.Fuzz(func(t *testing.T, body string) {
		u, targets, bad := SimpleRequest([]byte(body), protocols)
		if shown := SimpleShown([]byte(body)); bad == nil && strings.Contains(strings.Replace(shown, `"@Redfish.`, "", 1), "@") {
			t.Fatalf("%q is shown as %s, which may hold a login", body, shown)
		}
		if len(targets) > maxTargets || slices.ContainsFunc(targets, func(t string) bool { return len(t) > maxTargetLen }) {
			t.Fatalf("%q names %d targets, one past its bound", body, len(targets))
		}
		if bad != nil {
			ok := bad.Fault == NotSimple && bad.Property == "" && bad.Value == "" ||
				bad.Fault == NotListed && bad.Property == "TransferProtocol" ||
				bad.Fault == NotAddress && bad.Property == "ImageURI" && !strings.ContainsAny(bad.Value, "@?#")
			if u != nil || targets != nil || !ok || len(bad.Value) > len(body) {
				t.Fatalf("%q is refused as %+v with %v", body, bad, u)
			}
			return
		}
		// Members are matched by their exact names, where the standard decoder folds case.
		var members map[string]json.RawMessage
		var std struct{ ImageURI, TransferProtocol string }
		if err := json.Unmarshal([]byte(body), &members); err != nil {
			t.Fatalf("%q is taken, and the standard decoder refuses it: %v", body, err)
		}
		for name, v := range map[string]*string{"ImageURI": &std.ImageURI, "TransferProtocol": &std.TransferProtocol} {
			if raw, ok := members[name]; ok && string(raw) != "null" && json.Unmarshal(raw, v) != nil {
				t.Fatalf("%q is taken, and its %s is no text", body, name)
			}
		}
		sent, err := url.Parse(std.ImageURI)
		if err != nil || sent.Host == "" || sent.Scheme == "" {
			sent, err = url.Parse(fetchSchemes[std.TransferProtocol] + "://" + strings.TrimPrefix(std.ImageURI, "//"))
		}
		if err != nil || u == nil || *u != *sent || u.Scheme != "http" && u.Scheme != "https" || u.Hostname() == "" ||
			u.User != nil || len(std.ImageURI) > maxImageURI ||
			strings.ContainsFunc(std.ImageURI, func(r rune) bool { return r <= ' ' || r >= 0x7f && r <= 0x9f }) {
			t.Fatalf("%q is taken as %v (standard decode %+v)", body, u, std)
		}
		if again, err := url.Parse(u.String()); err != nil || again.Scheme != u.Scheme || again.Host != u.Host ||
			again.User != nil {
			t.Fatalf("%q is taken as %v, which reads again as %v: %v", body, u, again, err)
		}
	})
}
