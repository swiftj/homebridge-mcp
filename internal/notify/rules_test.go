package notify

import (
	"testing"
	"time"
)

func TestDefaultRulesValid(t *testing.T) {
	rules := DefaultRules()
	if len(rules) != len(RuleNames) {
		t.Fatalf("%d rules", len(rules))
	}
	for i, r := range rules {
		if r.Name != RuleNames[i] {
			t.Errorf("rule %d = %s", i, r.Name)
		}
		if err := ValidateRule(r); err != nil {
			t.Errorf("%s: %v", r.Name, err)
		}
		if r.Enabled != (r.Name != RuleNewError) {
			t.Errorf("%s enabled = %v", r.Name, r.Enabled)
		}
	}
}

func TestValidateRule(t *testing.T) {
	bad := []Rule{
		{Name: "nope"},
		{Name: RuleChildBridgeCrashLoop, Threshold: 1, ForMinutes: 10},
		{Name: RuleChildBridgeCrashLoop, Threshold: 2.5, ForMinutes: 10},
		{Name: RuleChildBridgeCrashLoop, Threshold: 3},
		{Name: RuleLowDisk, Threshold: 100},
		{Name: RuleLowDisk, Threshold: 10, ForMinutes: 5},
		{Name: RuleHomebridgeDown, Threshold: 3},
		{Name: RuleHomebridgeDown, ForMinutes: 1441},
		{Name: RuleHomebridgeDown, CooldownMinutes: -1},
		{Name: RuleHomebridgeDown, QuietHours: &QuietHours{Start: "22:00", End: "22:00"}},
		{Name: RuleHomebridgeDown, QuietHours: &QuietHours{Start: "7:00", End: "22:00"}},
		{Name: RuleHomebridgeDown, QuietHours: &QuietHours{Start: "24:00", End: "07:00"}},
	}
	for _, r := range bad {
		if ValidateRule(r) == nil {
			t.Errorf("%+v accepted", r)
		}
	}
	if err := ValidateRule(Rule{Name: RuleHighMemory, Threshold: 85.5, ForMinutes: 0, QuietHours: &QuietHours{Start: "22:00", End: "07:00"}}); err != nil {
		t.Error(err)
	}
}

func TestInQuiet(t *testing.T) {
	at := func(h, m int) time.Time { return time.Date(2026, 12, 4, h, m, 0, 0, time.UTC) }
	wrap := &QuietHours{Start: "22:00", End: "07:00"}
	day := &QuietHours{Start: "09:30", End: "17:00"}
	cases := []struct {
		q    *QuietHours
		t    time.Time
		want bool
	}{
		{nil, at(23, 0), false},
		{wrap, at(22, 0), true}, {wrap, at(3, 0), true}, {wrap, at(6, 59), true}, {wrap, at(7, 0), false}, {wrap, at(12, 0), false},
		{day, at(9, 29), false}, {day, at(9, 30), true}, {day, at(16, 59), true}, {day, at(17, 0), false},
	}
	for _, c := range cases {
		if got := InQuiet(c.q, c.t); got != c.want {
			t.Errorf("InQuiet(%v, %s) = %v", c.q, c.t.Format("15:04"), got)
		}
	}
}
