// SPDX-License-Identifier: BSD-3-Clause

package fixtures

import (
	"encoding/base64"
	"strconv"
	"strings"

	"github.com/sineferro/tyto/internal/identity"
)

// The trace plant's secrets. Each holds a '"', '/', '+' and '@', so its raw, JSON-escaped, percent-encoded and
// base64 notations all differ.
const (
	TracePassword = `pw@planted/0001+"x`
	TraceToken    = `tok@planted/0002+"x`
	TraceBearer   = `bearer@planted/0003+"x`
	TraceCookie   = `cookie@planted/0004+"x`
	TraceVendor   = `vendor@planted/0005+"x`
	TraceSessionH = `sid@planted/0006+"x`
	TraceAuthKey  = `akey@planted/0007+"x`
	// TraceBasic is the Basic credential whose base64 the Authorization header carries.
	TraceBasic = "planted-operator:" + TracePassword
)

// TraceAccount is the account the trace plant's client logs in and writes as: the default set's.
const TraceAccount = "planted-operator"

// TraceSession is the session ID the trace plant's creates answer with: the default set's.
const TraceSession = "PLANTEDSESSION01"

// TracePlant is the default set with the trace's secrets, and the requests that put each secret and identifier
// in every place a local trace holds one: header lists both ways, credential bodies, echoing error bodies, an
// absolute Location, the raw path and query. authority is the upstream as the trace's header and the capture's
// target give it.
func TracePlant(authority string) *Plant {
	const (
		serial   = "S-PLANTED-0001"
		mac      = "02:00:00:A1:B2:C3"
		host     = "plantedhost"
		system   = "/redfish/v1/Systems/" + serial
		sessions = "/redfish/v1/SessionService/Sessions"
		session  = sessions + "/" + TraceSession
		accounts = "/redfish/v1/AccountService/Accounts"
		jsonType = "application/json"
	)
	q := strconv.Quote
	pw, _ := identity.Notations(identity.Secret, TracePassword)
	escaped, percent, encoded := pw[1], pw[2], pw[3]
	basic := "Basic " + base64.StdEncoding.EncodeToString([]byte(TraceBasic))
	ct := func(t string) [2]string { return [2]string{"Content-Type", t} }
	p := Default()
	p.Target = authority
	// An error page echoes every secret in each of its notations, as a careless service might.
	var echoes strings.Builder
	for _, s := range []string{TracePassword, TraceToken, TraceBearer, TraceCookie, TraceVendor, TraceSessionH,
		TraceAuthKey, TraceBasic} {
		p.Values = append(p.Values, Value{Class: identity.Secret, Value: s})
		notations, _ := identity.Notations(identity.Secret, s)
		for _, n := range notations {
			echoes.WriteString("echo " + n + "\n")
		}
	}
	login := `{"UserName": ` + q(TraceAccount) + `, "Password": "` + escaped + `"}`
	created := `{"@odata.id": ` + q(session) + `, "Id": ` + q(TraceSession) + `, "UserName": ` + q(TraceAccount) + `}`
	refusedPassword := `{"error": {"code": "Base.1.12.PropertyValueFormatError", "message": "The value '` + escaped +
		`' for Password is not valid.", "@Message.ExtendedInfo": [{"MessageId": "Base.1.12.PropertyValueFormatError", ` +
		`"Message": ` + q("Rejected "+escaped+" ("+encoded+").") + `, "MessageArgs": ["` + escaped + `", "Password"]}]}}`
	done := `{"@Message.ExtendedInfo": [{"MessageId": "Base.1.12.Success"}]}`
	echoed := `{"error": {"code": "Base.1.12.PropertyValueNotInList", "message": "The value ` + serial + ` for ` +
		`AssetTag on ` + host + ` is not allowed.", "@Message.ExtendedInfo": [{"MessageArgs": [` + q(serial) + `, ` +
		q(mac) + `]}]}}`
	p.Exchanges = []Exchange{
		// A second login, answered with an absolute Location and every secret header.
		{Method: "POST", Target: sessions, Headers: [][2]string{ct(jsonType)}, Body: login, Status: 201,
			RespHeaders: [][2]string{ct(jsonType), {"Location", "https://" + authority + session}, {"X-Auth-Token", TraceToken},
				{"Set-Cookie", "SESSION=" + TraceCookie + "; Path=/; Max-Age=3600; SameSite=Strict; Secure; HttpOnly"},
				{"X-Vendor-Token", TraceVendor},
				{"X-Session-Id", TraceSessionH}, {"X-Auth-Key", TraceAuthKey}},
			RespBody: created},
		{Method: "GET", Target: session, Headers: [][2]string{{"X-Auth-Token", TraceToken},
			{"Cookie", "SESSION=" + TraceCookie}, {"X-Vendor-Token", TraceVendor}, {"X-Session-Id", TraceSessionH},
			{"X-Auth-Key", TraceAuthKey}, {"Proxy-Authorization", "Bearer " + TraceBearer}},
			Status: 200, RespHeaders: [][2]string{ct(jsonType), {"X-Request-Note", "issued " + TraceToken}}, RespBody: created},
		{Method: "GET", Target: "/redfish/v1/Systems?$filter=SerialNumber%20eq%20%27" + serial + "%27&site=" + serial +
			"&sig=" + percent, Headers: [][2]string{{"Authorization", "Bearer " + TraceBearer}},
			Status: 200, RespHeaders: [][2]string{ct(jsonType)},
			RespBody: `{"Members": [{"@odata.id": ` + q(system) + `}], "Members@odata.count": 1}`},
		{Method: "POST", Target: accounts, Headers: [][2]string{{"Authorization", basic}, ct(jsonType)},
			Body:   `{"UserName": ` + q(TraceAccount) + `, "Password": "` + escaped + `", "RoleId": "Operator", "Enabled": true}`,
			Status: 400, RespHeaders: [][2]string{ct(jsonType)}, RespBody: refusedPassword},
		{Method: "PATCH", Target: accounts + "/1", Headers: [][2]string{{"X-Auth-Token", TraceToken}, ct(jsonType)},
			Body: `{"Password": "` + escaped + `"}`, Status: 200, RespHeaders: [][2]string{ct(jsonType)}, RespBody: done},
		{Method: "PATCH", Target: "/redfish/v1/AccountService", Headers: [][2]string{{"X-Auth-Token", TraceToken}, ct(jsonType)},
			Body: `{"AccountLockoutThreshold": 5, "LDAP": {"Authentication": {"Username": ` + q(TraceAccount) +
				`, "Password": "` + escaped + `"}}}`, Status: 200, RespHeaders: [][2]string{ct(jsonType)}, RespBody: done},
		{Method: "PATCH", Target: "/redfish/v1/AccountService", Headers: [][2]string{{"X-Auth-Token", TraceToken},
			ct("application/x-www-form-urlencoded")},
			Body: "UserName=" + TraceAccount + "&Password=" + percent, Status: 415,
			RespHeaders: [][2]string{ct("text/plain")}, RespBody: "unsupported media type"},
		{Method: "POST", Target: "/redfish/v1/UpdateService/Actions/UpdateService.SimpleUpdate",
			Headers: [][2]string{{"X-Auth-Token", TraceToken}, ct(jsonType)},
			Body: `{"ImageURI": "https://203.0.113.17/fw.bin", "Username": ` + q(TraceAccount) + `, "Password": "` +
				escaped + `"}`, Status: 400, RespHeaders: [][2]string{ct("text/plain")},
			RespBody: "image fetch refused for " + TraceAccount + " with password " + TracePassword + "\n"},
		{Method: "POST", Target: system + "/VirtualMedia/CD1/Actions/VirtualMedia.InsertMedia",
			Headers: [][2]string{{"X-Auth-Token", TraceToken}, ct(jsonType)},
			Body: `{"Image": "http://203.0.113.17/boot.iso", "UserName": ` + q(TraceAccount) + `, "Password": "` +
				escaped + `", "Inserted": true}`, Status: 200, RespHeaders: [][2]string{ct(jsonType)}, RespBody: done},
		{Method: "PATCH", Target: system, Headers: [][2]string{{"X-Auth-Token", TraceToken}, ct(jsonType)},
			Body:   `{"AssetTag": ` + q(serial) + `, "HostName": ` + q(host) + `}`,
			Status: 400, RespHeaders: [][2]string{ct(jsonType)}, RespBody: echoed},
		{Method: "GET", Target: system + "/Oem/Missing", Headers: [][2]string{{"X-Auth-Token", TraceToken}},
			Status: 404, RespHeaders: [][2]string{ct("text/html")},
			RespBody: "<html><body><p>No settings for " + serial + " (" + mac + ") behind " + authority +
				"</p></body></html>\n"},
		{Method: "GET", Target: "/redfish/v1/Oem/Echoes", Headers: [][2]string{{"X-Auth-Token", TraceToken}},
			Status: 400, RespHeaders: [][2]string{ct("text/plain")}, RespBody: echoes.String()},
		{Method: "GET", Target: system + "/Oem/Busy", Headers: [][2]string{{"X-Auth-Token", TraceToken}},
			Status: 503, RespHeaders: [][2]string{ct("text/plain")},
			RespBody: "upstream " + authority + " busy; retry " + host + "\n"},
	}
	return p
}
