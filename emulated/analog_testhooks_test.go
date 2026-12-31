// SPDX-License-Identifier: BSD-3-Clause

//go:build testhooks

package emulated

import (
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sineferro/roost/platform"
	"github.com/sineferro/tyto/internal/qemu/qemutest"
)

// analogs is a recipe with two rails on the first engine, one behind a divider, and one on the second.
func analogs() *platform.Recipe {
	rec := recipe(time.Hour)
	rec.ADC = []platform.RecipeADC{{Engine: 0, Reference: new(1.8), Channels: []platform.RecipeADCChannel{
		{Channel: 0, Signal: "a.p12v", Ratio: new(0.125)}, {Channel: 6, Signal: "a.p1v2"}}},
		{Engine: 1, Channels: []platform.RecipeADCChannel{{Channel: 2, Signal: "a.p1v0"}}}}
	return rec
}

// analogSets is each property of the converter that saw sets, in order, as engine:property=value.
func analogSets(t *testing.T, saw []string) []string {
	t.Helper()
	var sets []string
	for _, s := range saw {
		var a struct {
			Path, Property string
			Value          uint32
		}
		name, args, _ := strings.Cut(s, " ")
		if name != "qom-set" {
			continue
		}
		if err := json.Unmarshal([]byte(args), &a); err != nil {
			t.Fatal(err)
		}
		if engine, ok := strings.CutPrefix(a.Path, "/machine/soc/adc/engine"); ok {
			sets = append(sets, engine+":"+a.Property+"="+strconv.FormatUint(uint64(a.Value), 10))
		}
	}
	return sets
}

func TestAnalogInputs(t *testing.T) {
	t.Run("T-EMUC-207", func(t *testing.T) {
		volts := func(p12v float64) map[string]float64 {
			return map[string]float64{"a.p12v": p12v, "a.p1v2": 1.2, "a.p1v0": 1}
		}
		started := func(t *testing.T) (*rig, *Controller, *qemutest.Proc) {
			r := newRig(t)
			c := r.open(analogs())
			c.SetVolts(volts(12))
			c.Start()
			f := r.prog.Next()
			f.Await("cont")
			return r, c, f
		}
		t.Run("the references and the volts at the pins are set before the firmware runs", func(t *testing.T) {
			_, _, f := started(t)
			saw := f.SyncFull()
			cont := slices.Index(saw, "cont")
			want := []string{"[0]:vref=1800000", "[0]:adci[0]=1500000", "[0]:adci[6]=1200000", "[1]:adci[2]=1000000"}
			if cont < 0 || !slices.Equal(analogSets(t, saw[:cont]), want) {
				t.Errorf("the firmware ran after %v, want the sets %v first", saw, want)
			}
		})
		t.Run("a signal that moves sets its input alone, and one below 0 V is at 0", func(t *testing.T) {
			_, c, f := started(t)
			f.SyncFull()
			for v, want := range map[float64]string{13.6: "[0]:adci[0]=1700000", -1: "[0]:adci[0]=0"} {
				c.SetVolts(volts(v))
				f.AwaitN("qom-set", 1)
				if got := analogSets(t, f.SyncFull()); !slices.Equal(got, []string{want}) {
					t.Errorf("at %v V the inputs set are %v, want %s", v, got, want)
				}
			}
		})
		t.Run("an emulator without the inputs is refused where the recipe names one, and only there", func(t *testing.T) {
			r := newRig(t)
			r.prog.Configure(r.prog.Path, qemutest.Conf{NoADC: true})
			if c, err := Open(r.config(analogs())); !errors.Is(err, ErrNoADC) {
				if err == nil {
					c.Close()
				}
				t.Fatalf("Open = %v, want ErrNoADC", err)
			}
			r.prog.Next()
			r.open(recipe(time.Hour))
		})
	})
}
