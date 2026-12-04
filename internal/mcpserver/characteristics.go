package mcpserver

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/swiftj/homebridge-mcp/internal/hbui"
)

// Characteristic checks shared by the accessory control tools: which writes
// count as security writes, finding a characteristic by name, and checking a
// value against the characteristic's metadata before anything is sent
// (docs/security.md#accessory-safety).

// securityCharacteristics can be written only by set_security_accessory.
var securityCharacteristics = []string{
	"LockTargetState", "LockCurrentState", "LockControlPoint",
	"TargetDoorState", "CurrentDoorState",
	"SecuritySystemTargetState", "SecuritySystemCurrentState",
}

// securityServices are services whose every characteristic counts as a
// security characteristic.
var securityServices = []string{"LockMechanism", "LockManagement", "GarageDoorOpener", "SecuritySystem"}

func containsFold(list []string, s string) bool {
	return slices.ContainsFunc(list, func(x string) bool { return strings.EqualFold(x, s) })
}

// isSecurityCharacteristic reports whether characteristicType is one of the
// security characteristics, whatever service it is on.
func isSecurityCharacteristic(characteristicType string) bool {
	return containsFold(securityCharacteristics, characteristicType)
}

// isSecurityService reports whether a is a lock, garage door or security
// system service.
func isSecurityService(a hbui.Accessory) bool {
	return containsFold(securityServices, a.Type)
}

// isSecurityWrite reports whether writing characteristicType on a needs
// set_security_accessory.
func isSecurityWrite(a hbui.Accessory, characteristicType string) bool {
	return isSecurityCharacteristic(characteristicType) || isSecurityService(a)
}

// findCharacteristic returns a's characteristic named t, ignoring case.
func findCharacteristic(a hbui.Accessory, t string) (hbui.CharacteristicInfo, bool) {
	for _, c := range a.ServiceCharacteristics {
		if strings.EqualFold(c.Type, t) {
			return c, true
		}
	}
	return hbui.CharacteristicInfo{}, false
}

// writable reports whether c may be written. Metadata without canWrite is
// treated as read-only.
func writable(c hbui.CharacteristicInfo) bool {
	return c.CanWrite != nil && *c.CanWrite
}

// writableTypes lists a's writable characteristics, for error messages.
func writableTypes(a hbui.Accessory) []string {
	var out []string
	for _, c := range a.ServiceCharacteristics {
		if writable(c) {
			out = append(out, c.Type)
		}
	}
	return out
}

// unknownCharacteristicError says that a has no writable characteristic t
// and lists the ones it has.
func unknownCharacteristicError(a hbui.Accessory, t string) error {
	types := writableTypes(a)
	if len(types) == 0 {
		return fmt.Errorf("%q has no writable characteristics", a.ServiceName)
	}
	return fmt.Errorf("%q has no writable characteristic %q; writable: %s", a.ServiceName, t, strings.Join(types, ", "))
}

// integerRanges are the limits of HAP's integer formats.
var integerRanges = map[string][2]float64{
	"int":    {math.MinInt32, math.MaxInt32},
	"uint8":  {0, math.MaxUint8},
	"uint16": {0, math.MaxUint16},
	"uint32": {0, math.MaxUint32},
	"uint64": {0, 1<<53 - 1}, // larger values do not survive JSON numbers
}

// defaultMaxLen is HAP's default maximum length of a string value.
const defaultMaxLen = 64

// checkValue checks v against c and returns it converted to the type the
// characteristic's format needs: bool, int64, float64 or string. The error
// says why a value is refused, and for a step error the nearest valid value.
func checkValue(c hbui.CharacteristicInfo, v any) (any, error) {
	if !writable(c) {
		return nil, fmt.Errorf("%s is read-only", c.Type)
	}
	if v == nil {
		return nil, errors.New("a value is required")
	}
	switch f := strings.ToLower(c.Format); f {
	case "bool":
		b, err := toBool(v)
		if err != nil {
			return nil, fmt.Errorf("%s %w", c.Type, err)
		}
		return b, nil
	case "int", "uint8", "uint16", "uint32", "uint64":
		n, err := toNumber(v)
		if err != nil {
			return nil, fmt.Errorf("%s %w", c.Type, err)
		}
		if n != math.Trunc(n) {
			return nil, fmt.Errorf("%s takes a whole number, not %s", c.Type, formatNumber(n))
		}
		r := integerRanges[f]
		if n < r[0] || n > r[1] {
			return nil, fmt.Errorf("%s takes a %s, from %s to %s", c.Type, f, formatNumber(r[0]), formatNumber(r[1]))
		}
		if err := checkNumber(c, n); err != nil {
			return nil, err
		}
		return int64(n), nil
	case "float":
		n, err := toNumber(v)
		if err != nil {
			return nil, fmt.Errorf("%s %w", c.Type, err)
		}
		if err := checkNumber(c, n); err != nil {
			return nil, err
		}
		return n, nil
	case "string":
		s, ok := v.(string)
		if !ok {
			return nil, fmt.Errorf("%s takes text", c.Type)
		}
		maxLen := defaultMaxLen
		if c.MaxLen != nil && *c.MaxLen > 0 {
			maxLen = *c.MaxLen
		}
		if n := len([]rune(s)); n > maxLen {
			return nil, fmt.Errorf("%s takes at most %d characters, got %d", c.Type, maxLen, n)
		}
		return s, nil
	case "":
		return nil, fmt.Errorf("the Homebridge UI does not report the format of %s, so the value cannot be checked", c.Type)
	default:
		return nil, fmt.Errorf("%s has format %s, which this server does not write", c.Type, c.Format)
	}
}

// toBool accepts true/false, 1/0 and their text forms.
func toBool(v any) (bool, error) {
	switch x := v.(type) {
	case bool:
		return x, nil
	case float64:
		switch x {
		case 1:
			return true, nil
		case 0:
			return false, nil
		}
	case string:
		switch strings.ToLower(strings.TrimSpace(x)) {
		case "true", "1", "on":
			return true, nil
		case "false", "0", "off":
			return false, nil
		}
	}
	return false, fmt.Errorf("takes true or false, not %v", describeValue(v))
}

// toNumber accepts a JSON number or a numeric string.
func toNumber(v any) (float64, error) {
	var n float64
	switch x := v.(type) {
	case float64:
		n = x
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(x), 64)
		if err != nil {
			return 0, fmt.Errorf("takes a number, not %v", describeValue(v))
		}
		n = f
	case bool:
		return 0, fmt.Errorf("takes a number, not %v", x)
	default:
		return 0, fmt.Errorf("takes a number, not %v", describeValue(v))
	}
	if math.IsNaN(n) || math.IsInf(n, 0) {
		return 0, errors.New("takes a finite number")
	}
	return n, nil
}

// stepTolerance absorbs floating-point error in step checks, relative to the
// step.
const stepTolerance = 1e-6

// checkNumber applies minimum, maximum, allowed values and step.
func checkNumber(c hbui.CharacteristicInfo, n float64) error {
	if len(c.ValidValues) > 0 && !slices.Contains(c.ValidValues, n) {
		vals := make([]string, len(c.ValidValues))
		for i, x := range c.ValidValues {
			vals[i] = formatNumber(x)
		}
		return fmt.Errorf("%s takes one of %s, not %s", c.Type, strings.Join(vals, ", "), formatNumber(n))
	}
	if c.MinValue != nil && n < *c.MinValue || c.MaxValue != nil && n > *c.MaxValue {
		return fmt.Errorf("%s takes %s, not %s", c.Type, rangeText(c), formatNumber(n))
	}
	if c.MinStep != nil && *c.MinStep > 0 {
		step := *c.MinStep
		base := 0.0
		if c.MinValue != nil {
			base = *c.MinValue
		}
		k := (n - base) / step
		if math.Abs(k-math.Round(k)) > stepTolerance {
			nearest := base + math.Round(k)*step
			if c.MaxValue != nil && nearest > *c.MaxValue {
				nearest -= step
			}
			if c.MinValue != nil && nearest < *c.MinValue {
				nearest += step
			}
			return fmt.Errorf("%s moves in steps of %s from %s; the nearest valid value is %s",
				c.Type, formatNumber(step), formatNumber(base), formatNumber(roundToStep(nearest, step)))
		}
	}
	return nil
}

func rangeText(c hbui.CharacteristicInfo) string {
	switch {
	case c.MinValue != nil && c.MaxValue != nil:
		return fmt.Sprintf("values from %s to %s", formatNumber(*c.MinValue), formatNumber(*c.MaxValue))
	case c.MinValue != nil:
		return "values of at least " + formatNumber(*c.MinValue)
	default:
		return "values of at most " + formatNumber(*c.MaxValue)
	}
}

// roundToStep removes floating-point noise from a multiple of step by
// rounding to the step's decimal places.
func roundToStep(x, step float64) float64 {
	decimals := 0
	for s := step; s != math.Trunc(s) && decimals < 10; s *= 10 {
		decimals++
	}
	return round(x, decimals)
}

func formatNumber(n float64) string {
	return strconv.FormatFloat(n, 'f', -1, 64)
}

func describeValue(v any) string {
	if s, ok := v.(string); ok {
		return strconv.Quote(s)
	}
	return fmt.Sprint(v)
}
