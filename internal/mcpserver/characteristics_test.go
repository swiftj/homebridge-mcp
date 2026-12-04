package mcpserver

import (
	"strings"
	"testing"

	"github.com/swiftj/homebridge-mcp/internal/hbui"
)

func char(t, format string, opts ...func(*hbui.CharacteristicInfo)) hbui.CharacteristicInfo {
	c := hbui.CharacteristicInfo{Type: t, Format: format, CanWrite: ptr(true)}
	for _, o := range opts {
		o(&c)
	}
	return c
}

func withRange(lo, hi, step float64) func(*hbui.CharacteristicInfo) {
	return func(c *hbui.CharacteristicInfo) {
		c.MinValue, c.MaxValue = ptr(lo), ptr(hi)
		if step > 0 {
			c.MinStep = ptr(step)
		}
	}
}

func TestCheckValue(t *testing.T) {
	on := char("On", "bool")
	brightness := char("Brightness", "int", withRange(0, 100, 1))
	temp := char("TargetTemperature", "float", withRange(10, 38, 0.5))
	mode := char("TargetHeatingCoolingState", "uint8", withRange(0, 3, 1), func(c *hbui.CharacteristicInfo) {
		c.ValidValues = []float64{0, 1, 3}
	})
	name := char("ConfiguredName", "string", func(c *hbui.CharacteristicInfo) { c.MaxLen = ptr(5) })

	for _, tc := range []struct {
		c    hbui.CharacteristicInfo
		in   any
		want any
		err  string
	}{
		{on, true, true, ""},
		{on, "TRUE", true, ""},
		{on, float64(0), false, ""},
		{on, "off", false, ""},
		{on, float64(2), nil, "takes true or false"},
		{on, "yes", nil, "takes true or false"},
		{brightness, float64(50), int64(50), ""},
		{brightness, "75", int64(75), ""},
		{brightness, 50.5, nil, "whole number"},
		{brightness, float64(101), nil, "from 0 to 100"},
		{brightness, true, nil, "takes a number"},
		{brightness, "bright", nil, "takes a number"},
		{temp, 21.5, 21.5, ""},
		{temp, "22", float64(22), ""},
		{temp, 21.3, nil, "nearest valid value is 21.5"},
		{temp, 21.2, nil, "nearest valid value is 21"},
		{temp, float64(40), nil, "from 10 to 38"},
		{mode, float64(3), int64(3), ""},
		{mode, float64(2), nil, "one of 0, 1, 3"},
		{name, "Lamp", "Lamp", ""},
		{name, "Kitchen", nil, "at most 5 characters"},
		{name, float64(3), nil, "takes text"},
		{char("Volume", "uint8"), float64(-1), nil, "from 0 to 255"},
		{char("X", "tlv8"), "AQ==", nil, "does not write"},
		{char("X", ""), "1", nil, "does not report the format"},
		{hbui.CharacteristicInfo{Type: "CurrentTemperature", Format: "float"}, float64(1), nil, "read-only"},
		{on, nil, nil, "value is required"},
	} {
		got, err := checkValue(tc.c, tc.in)
		if tc.err != "" {
			if err == nil || !strings.Contains(err.Error(), tc.err) {
				t.Errorf("%s(%v): err = %v, want %q", tc.c.Type, tc.in, err, tc.err)
			}
			continue
		}
		if err != nil || got != tc.want {
			t.Errorf("%s(%v) = %#v, %v; want %#v", tc.c.Type, tc.in, got, err, tc.want)
		}
	}
}

func TestStepNearestStaysInRange(t *testing.T) {
	c := char("RotationSpeed", "float", withRange(0, 100, 30))
	_, err := checkValue(c, float64(99))
	if err == nil || !strings.Contains(err.Error(), "nearest valid value is 90") {
		t.Fatalf("err = %v", err)
	}
}

func TestIsSecurityWrite(t *testing.T) {
	lock := hbui.Accessory{Type: "LockMechanism"}
	light := hbui.Accessory{Type: "Lightbulb"}
	for _, tc := range []struct {
		a    hbui.Accessory
		c    string
		want bool
	}{
		{lock, "Name", true},
		{light, "On", false},
		{light, "locktargetstate", true},
		{hbui.Accessory{Type: "garagedooropener"}, "Obstruction", true},
	} {
		if got := isSecurityWrite(tc.a, tc.c); got != tc.want {
			t.Errorf("isSecurityWrite(%s, %s) = %v", tc.a.Type, tc.c, got)
		}
	}
}
