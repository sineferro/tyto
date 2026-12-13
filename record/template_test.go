// SPDX-License-Identifier: BSD-3-Clause

package record_test

import (
	"strconv"
	"strings"
	"testing"

	"github.com/sineferro/tyto/record"
	"github.com/sineferro/tyto/testing/testkit"
)

func TestTemplating(t *testing.T) {
	t.Run("T-REC-026", func(t *testing.T) {
		const uuid = "92384634-2938-2342-8820-489239905423"
		t.Run("identifying segments become tokens numbered within the trace, the same value the same token", func(t *testing.T) {
			tm, err := record.NewTemplater([]string{`^SN-[0-9]+$`})
			testkit.Must(t, err)
			for _, c := range []struct{ raw, want string }{
				{"/redfish/v1/Systems/" + uuid, "/redfish/v1/Systems/{id1}"},
				{"/redfish/v1/Managers/aa:bb:cc:dd:ee:ff/EthernetInterfaces", "/redfish/v1/Managers/{id2}/EthernetInterfaces"},
				{"/redfish/v1/Managers/AA-BB-CC-DD-EE-01", "/redfish/v1/Managers/{id3}"},
				{"/redfish/v1/Managers/aabbccddee02", "/redfish/v1/Managers/{id4}"},
				{"/redfish/v1/Chassis/123456", "/redfish/v1/Chassis/{id5}"},
				{"/redfish/v1/Chassis/0123456789abcd/Power", "/redfish/v1/Chassis/{id6}/Power"},
				{"/redfish/v1/Chassis/SN-42", "/redfish/v1/Chassis/{id7}"},
				{"/redfish/v1/Systems/" + uuid + "/Bios", "/redfish/v1/Systems/{id1}/Bios"},
				{"/redfish/v1/Chassis/SN-42/Thermal/123456", "/redfish/v1/Chassis/{id7}/Thermal/{id5}"},
			} {
				if got := tm.Path(c.raw); got != c.want {
					t.Errorf("Path(%s) = %s, want %s", c.raw, got, c.want)
				}
			}
		})
		t.Run("a 5-digit run, an 11-hex run and other segments are kept", func(t *testing.T) {
			tm, err := record.NewTemplater([]string{`^SN-[0-9]+$`})
			testkit.Must(t, err)
			for _, raw := range []string{
				"/redfish/v1/Chassis/12345", "/redfish/v1/Chassis/0123456789a", "/redfish/v1/Systems/437XR1138R2",
				"/redfish/v1/Managers/aa:bb:cc:dd:ee", "/redfish/v1/Chassis/XSN-42", "/redfish/v1/", "/redfish/v1/Systems",
			} {
				if got := tm.Path(raw); got != raw {
					t.Errorf("Path(%s) = %s, want it kept", raw, got)
				}
			}
			if got := tm.Path("/redfish/v1/Chassis/123456"); got != "/redfish/v1/Chassis/{id1}" {
				t.Errorf("the first token after kept segments is %s, want {id1}", got)
			}
		})
		t.Run("members of Sessions, Accounts, Certificates and Tasks are tokens whatever their form; the collections kept",
			func(t *testing.T) {
				tm, err := record.NewTemplater(nil)
				testkit.Must(t, err)
				for _, c := range []struct{ raw, want string }{
					{"/redfish/v1/SessionService/Sessions/abc", "/redfish/v1/SessionService/Sessions/{id1}"},
					{"/redfish/v1/AccountService/Accounts/admin", "/redfish/v1/AccountService/Accounts/{id2}"},
					{"/redfish/v1/Managers/BMC/NetworkProtocol/HTTPS/Certificates/1",
						"/redfish/v1/Managers/BMC/NetworkProtocol/HTTPS/Certificates/{id3}"},
					{"/redfish/v1/TaskService/Tasks/JID_123/SubTasks", "/redfish/v1/TaskService/Tasks/{id4}/SubTasks"},
					{"/redfish/v1/SessionService/Sessions", "/redfish/v1/SessionService/Sessions"},
				} {
					if got := tm.Path(c.raw); got != c.want {
						t.Errorf("Path(%s) = %s, want %s", c.raw, got, c.want)
					}
				}
			})
		t.Run("a percent-encoded identifier is the same token as its plain form", func(t *testing.T) {
			tm, err := record.NewTemplater(nil)
			testkit.Must(t, err)
			encoded := "92384634%2D2938-2342-8820-489239905423"
			for _, c := range []struct{ raw, want string }{
				{"/redfish/v1/Systems/" + uuid, "/redfish/v1/Systems/{id1}"},
				{"/redfish/v1/Systems/" + encoded, "/redfish/v1/Systems/{id1}"},
			} {
				if got := tm.Path(c.raw); got != c.want {
					t.Errorf("Path(%s) = %s, want %s", c.raw, got, c.want)
				}
			}
		})
		t.Run("a rule that does not compile is refused without quoting it", func(t *testing.T) {
			const planted = "QUOTED-BY-THE-RULE"
			for _, rule := range []string{"(" + planted, "[" + planted, planted + `\`} {
				tm, err := record.NewTemplater([]string{`^ok$`, rule})
				if err == nil || tm != nil {
					t.Errorf("rule %q taken", rule)
					continue
				}
				if strings.Contains(err.Error(), planted) {
					t.Errorf("the refusal quotes the rule: %v", err)
				}
			}
			if _, err := record.NewTemplater([]string{`^ok$`}); err != nil {
				t.Errorf("a good rule alone: %v", err)
			}
		})
		t.Run("past MaxTokens identifiers each further one is an unnumbered token", func(t *testing.T) {
			tm, err := record.NewTemplater(nil)
			testkit.Must(t, err)
			for i := range record.MaxTokens {
				if got, want := tm.Path("/x/"+strconv.Itoa(100000+i)), "/x/{id"+strconv.Itoa(i+1)+"}"; got != want {
					t.Fatalf("Path = %s, want %s", got, want)
				}
			}
			if got := tm.Path("/x/" + strconv.Itoa(100000+record.MaxTokens)); got != "/x/{id}" {
				t.Errorf("one past the cap: %s, want /x/{id}", got)
			}
			if got := tm.Path("/x/100000"); got != "/x/{id1}" {
				t.Errorf("a value seen before the cap: %s, want its token", got)
			}
		})
	})
}
