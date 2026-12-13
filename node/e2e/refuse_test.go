// SPDX-License-Identifier: BSD-3-Clause

package e2e_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/sineferro/tyto/controller"
	"github.com/sineferro/tyto/testing/machines"
)

// armedOf are the refusals the node's updates list as armed.
func armedOf(t *testing.T, r *replay) []controller.ArmedRefusal { return updatesOf(t, r).Armed }

// pushed is the status a push of the good image answers: 202 where it was taken, 400 where bad-image refused it.
func pushed(t *testing.T, r *replay) int { return pushImage(t, r, imageGood).Status }

func TestRefuseNode(t *testing.T) {
	t.Parallel()
	t.Run("T-MODEL-367", func(t *testing.T) {
		t.Run("a count of two refuses two updates and takes the third", func(t *testing.T) {
			machines.Each(t, []string{machines.Platform, "firmware-update"}, func(t *testing.T, m *machines.M) {
				r := firstModelled(t, m)
				adminWant(t, r.n, 200, "POST", "/admin/v1/update/refuse", `{"form":"bad-image","count":2}`)
				for i, want := range []int{400, 400, 202, 202} {
					if got := pushed(t, r); got != want {
						t.Errorf("update %d answered %d, want %d", i+1, got, want)
					}
				}
				if got := armedOf(t, r); len(got) != 1 || got[0].Applied != 2 || got[0].Count != 2 {
					t.Errorf("the armed list is %+v, want the entry applied twice", got)
				}
				if c := updateCounts(t, r); c == nil || c.Refused != 2 {
					t.Errorf("status counts %+v, want two refused", c)
				}
			})
		})
		t.Run("a refusal armed with no count refuses the next update alone", func(t *testing.T) {
			machines.Each(t, []string{machines.Platform, "firmware-update"}, func(t *testing.T, m *machines.M) {
				r := firstModelled(t, m)
				adminWant(t, r.n, 200, "POST", "/admin/v1/update/refuse", `{"form":"bad-image"}`)
				if a, b := pushed(t, r), pushed(t, r); a != 400 || b != 202 {
					t.Errorf("two updates answered %d and %d, want 400 and 202", a, b)
				}
			})
		})
		t.Run("a count of none refuses every update while its window is open, and none outside it", func(t *testing.T) {
			machines.Each(t, []string{machines.Platform, "firmware-update"}, func(t *testing.T, m *machines.M) {
				r := firstModelled(t, m)
				adminWant(t, r.n, 200, "POST", "/admin/v1/update/refuse",
					`{"form":"bad-image","count":0,"window":{"after":"1m","for":"1m"}}`)
				for _, c := range []struct {
					at   time.Duration
					want int
				}{{0, 202}, {time.Minute - time.Second, 202}, {time.Second, 400}, {30 * time.Second, 400},
					{29 * time.Second, 400}, {time.Second, 202}, {time.Hour, 202}} {
					r.clk.Advance(c.at)
					if got := pushed(t, r); got != c.want {
						t.Errorf("an update at +%v answered %d, want %d", c.at, got, c.want)
					}
				}
			})
		})
		t.Run("a clear of the entry lets the next update through", func(t *testing.T) {
			machines.Each(t, []string{machines.Platform, "firmware-update"}, func(t *testing.T, m *machines.M) {
				r := firstModelled(t, m)
				adminWant(t, r.n, 200, "POST", "/admin/v1/update/refuse", `{"form":"bad-image","count":0}`)
				if got := pushed(t, r); got != 400 {
					t.Fatalf("an update answered %d, want 400", got)
				}
				adminWant(t, r.n, 204, "POST", "/admin/v1/update/refuse/clear", `{"id":`+fmt.Sprint(armedOf(t, r)[0].ID)+`}`)
				if got := pushed(t, r); got != 202 {
					t.Errorf("an update after the clear answered %d, want 202", got)
				}
			})
		})
	})

	t.Run("T-MODEL-369", func(t *testing.T) {
		for _, steps := range []int{1, 30} {
			t.Run(fmt.Sprintf("the clock advanced in %d steps", steps), func(t *testing.T) {
				machines.Each(t, []string{machines.Platform, "firmware-update"}, func(t *testing.T, m *machines.M) {
					r := firstModelled(t, m)
					adminWant(t, r.n, 200, "POST", "/admin/v1/schedule/add",
						`{"after":"1m","act":"update-refuse","body":{"form":"bad-image"}}`)
					if got := pushed(t, r); got != 202 {
						t.Fatalf("an update before the entry fired answered %d, want 202", got)
					}
					for range steps {
						adminWant(t, r.n, 200, "POST", "/admin/v1/clock/advance",
							fmt.Sprintf(`{"by":%q}`, (time.Minute/time.Duration(steps)).String()))
					}
					if a, b := pushed(t, r), pushed(t, r); a != 400 || b != 202 {
						t.Errorf("two updates after it fired answered %d and %d, want 400 and 202", a, b)
					}
				})
			})
		}
	})

	t.Run("a scheduled refusal's window counts from the instant it fires, however the clock is advanced", func(t *testing.T) {
		// Armed at 1m, for 30s: open from 1m to 1m30s.
		for _, c := range []struct {
			by   string
			want int
		}{{"1h", 202}, {"1m10s", 400}, {"1m29s", 400}, {"1m30s", 202}} {
			machines.Each(t, []string{machines.Platform, "firmware-update"}, func(t *testing.T, m *machines.M) {
				r := firstModelled(t, m)
				adminWant(t, r.n, 200, "POST", "/admin/v1/schedule/add",
					`{"after":"1m","act":"update-refuse","body":{"form":"bad-image","count":0,"window":{"for":"30s"}}}`)
				adminWant(t, r.n, 200, "POST", "/admin/v1/clock/advance", `{"by":"`+c.by+`"}`)
				if got := pushed(t, r); got != c.want {
					t.Errorf("an update after an advance of %s answered %d, want %d", c.by, got, c.want)
				}
			})
		}
	})

	t.Run("the node refuses what it cannot arm", func(t *testing.T) {
		machines.Each(t, []string{machines.Platform}, func(t *testing.T, m *machines.M) {
			r := firstModelled(t, m)
			if !m.Has("firmware-update") {
				for _, c := range [][2]string{{"update/refuse", `{"form":"bad-image"}`}, {"update/refuse/clear", `{"id":1}`},
					{"update/refuse/clear", `{"all":true}`}} {
					if code, _ := adminSend(t, r.n, "POST", "/admin/v1/"+c[0], c[1]); code != 409 {
						t.Errorf("%s %s on a node that takes no update = %d, want 409", c[0], c[1], code)
					}
				}
				return
			}
			for name, c := range map[string][2]string{
				"a form no controller states":     {"update/refuse", `{"form":"no-such-form"}`},
				"a controller the node lacks":     {"update/refuse", `{"form":"bad-image","controller":"nowhere"}`},
				"a component the node lacks":      {"update/refuse", `{"form":"bad-image","component":"nowhere"}`},
				"a component nothing flashes":     {"update/refuse", `{"form":"bad-image","component":"board"}`},
				"a window that is not a window":   {"update/refuse", `{"form":"bad-image","window":{"after":"soon"}}`},
				"a count below none":              {"update/refuse", `{"form":"bad-image","count":-1}`},
				"a clear of an entry not held":    {"update/refuse/clear", `{"id":7}`},
				"a clear with neither id nor all": {"update/refuse/clear", `{}`},
			} {
				if code, _ := adminSend(t, r.n, "POST", "/admin/v1/"+c[0], c[1]); code != 400 {
					t.Errorf("%s = %d, want 400", name, code)
				}
			}
			if got := armedOf(t, r); len(got) != 0 {
				t.Errorf("a refused arming left %+v armed", got)
			}
			for i := range 64 {
				if code, _ := adminSend(t, r.n, "POST", "/admin/v1/update/refuse", `{"form":"bad-image"}`); code != 200 {
					t.Fatalf("arming %d = %d, want 200", i+1, code)
				}
			}
			if code, _ := adminSend(t, r.n, "POST", "/admin/v1/update/refuse", `{"form":"bad-image"}`); code != 409 {
				t.Errorf("a 65th arming = %d, want 409", code)
			}
			adminWant(t, r.n, 204, "POST", "/admin/v1/update/refuse/clear", `{"all":true}`)
			if got := armedOf(t, r); len(got) != 0 {
				t.Errorf("after a clear of all %+v is armed", got)
			}
		})
	})
	t.Run("an armed refusal outlives a reset of the controller", func(t *testing.T) {
		machines.Each(t, []string{machines.Platform, "firmware-update"}, func(t *testing.T, m *machines.M) {
			r := firstModelled(t, m)
			adminWant(t, r.n, 200, "POST", "/admin/v1/update/refuse", `{"form":"bad-image"}`)
			adminWant(t, r.n, 204, "POST", "/admin/v1/controller/reset", `{"controller":"bmc"}`)
			r.clk.Advance(5 * time.Minute)
			if got := armedOf(t, r); len(got) != 1 {
				t.Fatalf("after the reset %+v is armed, want the entry", got)
			}
			if got := pushed(t, r); got != 400 {
				t.Errorf("an update after the reset answered %d, want the armed refusal's 400", got)
			}
		})
	})
	t.Run("an armed refusal outlives a level move", func(t *testing.T) {
		r := levelledOf(t, machines.Named(t, "uplevels"), nil)
		adminWant(t, r.n, 200, "POST", "/admin/v1/update/refuse", `{"form":"bad-image","count":2}`)
		if got := pushed(t, r); got != 400 {
			t.Fatalf("an update before the move answered %d, want 400", got)
		}
		adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b2"}`)
		if got := armedOf(t, r); len(got) != 1 || got[0].Applied != 1 {
			t.Fatalf("after the move %+v is armed, want the entry once applied", got)
		}
		if a, b := pushed(t, r), pushed(t, r); a != 400 || b != 202 {
			t.Errorf("two updates after the move answered %d and %d, want 400 and 202", a, b)
		}
	})
	t.Run("an armed refusal lies inert at a level whose controllers take no update, and applies on the way back",
		func(t *testing.T) {
			r := levelledOf(t, machines.Named(t, "uplevels"), nil)
			adminWant(t, r.n, 200, "POST", "/admin/v1/update/refuse", `{"form":"bad-image"}`)
			adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b3"}`)
			if code, _ := adminSend(t, r.n, "POST", "/admin/v1/update/refuse", `{"form":"bad-image"}`); code != 409 {
				t.Errorf("an arming at a level that takes no update = %d, want 409", code)
			}
			pushed(t, r)
			if got := armedOf(t, r); len(got) != 1 || got[0].Applied != 0 {
				t.Fatalf("at the level that takes no update %+v is armed, want the entry unapplied", got)
			}
			adminWant(t, r.n, 204, "POST", "/admin/v1/level", `{"bundle":"b1"}`)
			if got := pushed(t, r); got != 400 {
				t.Errorf("an update back at the first level answered %d, want the armed refusal's 400", got)
			}
		})
	t.Run("the controller and component filters match the node's own ids", func(t *testing.T) {
		for _, c := range []struct {
			body string
			want int
		}{
			{`{"form":"bad-image","controller":"bmc"}`, 400},
			{`{"form":"bad-image","component":"bmc"}`, 400},
			{`{"form":"bad-image","component":"bios"}`, 400},
		} {
			machines.Each(t, []string{machines.Platform, "firmware-update"}, func(t *testing.T, m *machines.M) {
				r := firstModelled(t, m)
				adminWant(t, r.n, 200, "POST", "/admin/v1/update/refuse", c.body)
				if got := pushed(t, r); got != c.want {
					t.Errorf("an update under %s answered %d, want %d", c.body, got, c.want)
				}
			})
		}
	})
}
