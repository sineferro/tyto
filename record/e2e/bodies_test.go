// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/sineferro/tyto/internal/format/trace"
	"github.com/sineferro/tyto/internal/wire"
	"github.com/sineferro/tyto/record"
	"github.com/sineferro/tyto/testing/stubbmc"
	"github.com/sineferro/tyto/testing/testkit"
)

// headLines are the header fields of an answer as the client got it.
func headLines(answer []byte) []trace.Field {
	head, _, _ := strings.Cut(string(answer), "\r\n\r\n")
	var out []trace.Field
	for _, l := range strings.Split(head, "\r\n")[1:] {
		name, value, _ := strings.Cut(l, ":")
		out = append(out, trace.Field{Name: trace.Text(name), Value: trace.Text(strings.Trim(value, " \t"))})
	}
	return out
}

func TestBodies(t *testing.T) {
	t.Run("T-REC-051", func(t *testing.T) {
		const push = "/redfish/v1/UpdateService/push"
		image := strings.Repeat("FIRMWARE-IMAGE-", 200<<10)
		r := newRig(t, script(answer("GET", "/redfish/v1/UpdateService", 200, `{"HttpPushUri":"`+push+`"}`, jsonType),
			answer("POST", push, 202, `{"@odata.id":"/redfish/v1/TaskService/Tasks/1"}`, jsonType)), nil)
		okExchange(t, r, get("/redfish/v1/UpdateService", r.run.Addr()))
		got := okExchange(t, r, request("POST", push, r.run.Addr(), image, "Content-Type: application/octet-stream"))
		if _, body, _ := strings.Cut(string(got), "\r\n\r\n"); statusOf(t, got) != 202 ||
			body != `{"@odata.id":"/redfish/v1/TaskService/Tasks/1"}` {
			t.Errorf("the client got %q, want the stub's 202 unchanged", firstLine(string(got)))
		}
		tr := r.finish()
		var at *stubbmc.Entry
		for _, e := range r.bmc.Log() {
			if e.Method == "POST" && e.Target == push {
				at = &e
			}
		}
		if at == nil || at.BodyLen != len(image) || at.BodySHA256 != sum([]byte(image)) {
			t.Fatalf("the stub got %+v, want the image whole", at)
		}
		b := lineFor(t, tr, "POST", push).ReqBody
		if b == nil || b.Reason != trace.ReasonUpload || b.File != "" || b.Len != int64(len(image)) ||
			b.SHA256 != sum([]byte(image)) {
			t.Errorf("the upload recorded as %+v, want its length and hash, not stored", b)
		}
		nowhere(t, r.out, "FIRMWARE-IMAGE-FIRMWARE-IMAGE-")
	})

	t.Run("T-REC-052", func(t *testing.T) {
		html := `<html><body>Not Found</body></html>`
		cases := []struct {
			status  int
			body    string
			headers []wire.Header
		}{
			{200, `{"Name":"ok"}`, []wire.Header{jsonType, {Name: "Set-Cookie", Value: "sid=cookie-v9; Secure"}}},
			{204, "", nil},
			{302, `{"Moved":true}`, []wire.Header{jsonType, {Name: "Location", Value: "/redfish/v1/Moved"}}},
			{400, `{"error":{"code":"Base.1.0.PropertyValueTypeError"}}`, []wire.Header{jsonType}},
			{401, "", []wire.Header{{Name: "WWW-Authenticate", Value: `Basic realm="bmc"`}}},
			{404, html, []wire.Header{{Name: "Content-Type", Value: "text/html"}}},
			{405, `{"error":{"code":"Base.1.0.OperationNotAllowed"}}`, []wire.Header{jsonType}},
			{412, `{"error":{"code":"Base.1.0.PreconditionFailed"}}`, []wire.Header{jsonType}},
			{503, "busy", []wire.Header{{Name: "Content-Type", Value: "text/plain"}, {Name: "Retry-After", Value: "5"}}},
		}
		var rules []stubbmc.Rule
		for _, c := range cases {
			rules = append(rules, answer("GET", "/redfish/v1/S"+strconv.Itoa(c.status), c.status, c.body, c.headers...))
		}
		r := newRig(t, script(rules...), nil)
		answers := map[int][]byte{}
		for _, c := range cases {
			answers[c.status] = okExchange(t, r, get("/redfish/v1/S"+strconv.Itoa(c.status), r.run.Addr()))
		}
		tr := r.finish()
		for _, c := range cases {
			l := lineFor(t, tr, "GET", "/redfish/v1/S"+strconv.Itoa(c.status))
			b := l.RespBody
			if !reflect.DeepEqual(l.RespHeaderList, headLines(answers[c.status])) {
				t.Errorf("%d: the header list %v, want %v verbatim", c.status, l.RespHeaderList, headLines(answers[c.status]))
			}
			if b == nil || b.Len != int64(len(c.body)) || b.SHA256 != sum([]byte(c.body)) || b.Stored != int64(len(c.body)) {
				t.Errorf("%d: the body recorded as %+v, want %d bytes stored with their hash", c.status, b, len(c.body))
				continue
			}
			if c.body == "" {
				continue
			}
			if got := sidecar(t, r.out, b); string(got) != c.body || b.File != "bodies/"+strconv.Itoa(l.Seq)+".resp" {
				t.Errorf("%d: the sidecar %s holds %q, want %q", c.status, b.File, got, c.body)
			}
			want := "application/json"
			for _, h := range c.headers {
				if h.Name == "Content-Type" {
					want = h.Value
				}
			}
			if string(b.Type) != want {
				t.Errorf("%d: type %q, want %q", c.status, b.Type, want)
			}
		}
	})

	t.Run("T-REC-053", func(t *testing.T) {
		const password = "Sent-pw-0053!x"
		refusal := `{"error":{"code":"Base.1.0.GeneralError"}}`
		r := newRig(t, script(answer("PATCH", system, 400, refusal, jsonType),
			answer("POST", "/redfish/v1/Systems/437XR1138R2/Actions/ComputerSystem.Reset", 400, refusal, jsonType),
			answer("POST", sessionsPath, 400, refusal, jsonType)), nil)
		sent := map[string]string{
			"PATCH": `{"AssetTag":"tag-53"}`, "POST": `{"ResetType":"Bogus"}`, "CREATE": createBody(acctUser, password),
		}
		answered(t, r, request("PATCH", system, r.run.Addr(), sent["PATCH"], "Content-Type: application/json"), 400)
		answered(t, r, request("POST", system+"/Actions/ComputerSystem.Reset", r.run.Addr(), sent["POST"],
			"Content-Type: application/json"), 400)
		answered(t, r, request("POST", sessionsPath, r.run.Addr(), sent["CREATE"], "Content-Type: application/json"), 400)
		tr := r.finish()
		for key, l := range map[string]trace.Line{"PATCH": lineFor(t, tr, "PATCH", system),
			"POST":   lineFor(t, tr, "POST", system+"/Actions/ComputerSystem.Reset"),
			"CREATE": lineFor(t, tr, "POST", sessionsPath)} {
			b := l.ReqBody
			if b == nil || b.Len != int64(len(sent[key])) || b.SHA256 != sum([]byte(sent[key])) || b.Truncated {
				t.Errorf("%s: the request body recorded as %+v", key, b)
				continue
			}
			if got := sidecar(t, r.out, b); string(got) != sent[key] {
				t.Errorf("%s: the sidecar holds %q, want %q", key, got, sent[key])
			}
		}
	})

	t.Run("T-REC-054", func(t *testing.T) {
		big := strings.Repeat("e", 1<<20+1)
		plainType := wire.Header{Name: "Content-Type", Value: "text/plain"}
		r := newRig(t, script(answer("GET", "/redfish/v1/Big", 500, big, plainType)), nil)
		okExchange(t, r, get("/redfish/v1/Big", r.run.Addr()))
		tr := r.finish()
		b := lineFor(t, tr, "GET", "/redfish/v1/Big").RespBody
		if b == nil || b.Len != int64(len(big)) || b.Stored != b.Len || b.Truncated || b.SHA256 != sum([]byte(big)) {
			t.Fatalf("the error body recorded as %+v, want it whole", b)
		}
		if got := sidecar(t, r.out, b); string(got) != big {
			t.Errorf("the sidecar holds %d bytes, want the %d of the body", len(got), len(big))
		}
	})

	t.Run("T-REC-237", func(t *testing.T) {
		names := []string{"abc", "admin", "1", "JID_123"}
		collections := []string{"/redfish/v1/SessionService/Sessions", "/redfish/v1/AccountService/Accounts",
			"/redfish/v1/Managers/BMC/NetworkProtocol/HTTPS/Certificates", "/redfish/v1/TaskService/Tasks"}
		t.Run("every member is a token, the same name the same token", func(t *testing.T) {
			tm, err := record.NewTemplater(nil)
			testkit.Must(t, err)
			for _, c := range collections {
				for i, n := range names {
					if got, want := tm.Path(c+"/"+n), c+"/{id"+strconv.Itoa(i+1)+"}"; got != want {
						t.Errorf("Path(%s/%s) = %s, want %s", c, n, got, want)
					}
				}
			}
			if got := tm.Path("/redfish/v1/Systems/admin"); got != "/redfish/v1/Systems/admin" {
				t.Errorf("a segment of another collection became %s", got)
			}
		})
		t.Run("in local mode the raw path is kept beside the template", func(t *testing.T) {
			r := newRig(t, script(), nil)
			for _, c := range collections {
				okExchange(t, r, get(c+"/JID_123", r.run.Addr()))
			}
			tr := r.finish()
			for _, c := range collections {
				l := lineFor(t, tr, "GET", c+"/JID_123")
				if strings.Contains(string(l.Path), "JID_123") || !strings.HasPrefix(string(l.Path), c+"/{id") {
					t.Errorf("path %s, want the member templated", l.Path)
				}
			}
		})
	})

	t.Run("T-REC-238", func(t *testing.T) {
		const password = "Echo-pw-0238!x"
		echo := `{"error":{"code":"Base.1.0.GeneralError","@Message.ExtendedInfo":[` +
			`{"MessageId":"Base.1.0.PropertyValueFormatError","MessageArgs":["` + password + `","Password"]}]}}`
		r := newRig(t, script(answer("PATCH", accountsPath+"/2", 400, echo, jsonType),
			answer("POST", sessionsPath, 400, echo, jsonType)), nil)
		answered(t, r, request("PATCH", accountsPath+"/2", r.run.Addr(), `{"Password":"`+password+`"}`,
			"Content-Type: application/json"), 400)
		answered(t, r, request("POST", sessionsPath, r.run.Addr(), createBody(acctUser, password),
			"Content-Type: application/json"), 400)
		tr := r.finish()
		for _, l := range []trace.Line{lineFor(t, tr, "PATCH", accountsPath+"/2"), lineFor(t, tr, "POST", sessionsPath)} {
			if got := sidecar(t, r.out, l.RespBody); string(got) != echo {
				t.Errorf("%s %s: the answer stored as %q, want it verbatim", l.Method, l.RawPath, got)
			}
		}
		out, _ := scrubbed(t, r.out)
		nowhere(t, out, password)
	})

	t.Run("an echoed key is gone after sanitize as a password is", func(t *testing.T) {
		const key = "Echo-key-0238!k"
		echo := `{"error":{"code":"Base.1.0.GeneralError","@Message.ExtendedInfo":[` +
			`{"MessageId":"Base.1.0.PropertyValueFormatError","MessageArgs":["` + key + `","AuthKey"]}]}}`
		r := newRig(t, script(answer("PATCH", "/redfish/v1/UpdateService", 400, echo, jsonType)), nil)
		answered(t, r, request("PATCH", "/redfish/v1/UpdateService", r.run.Addr(), `{"AuthKey":"`+key+`"}`,
			"Content-Type: application/json"), 400)
		tr := r.finish()
		if got := sidecar(t, r.out, lineFor(t, tr, "PATCH", "/redfish/v1/UpdateService").RespBody); string(got) != echo {
			t.Errorf("the answer stored as %q, want it verbatim", got)
		}
		out, _ := scrubbed(t, r.out)
		nowhere(t, out, key)
	})
}
