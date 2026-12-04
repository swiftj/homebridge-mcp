package configcheck

// A small validator for the subset of JSON Schema that Homebridge plugin
// config schemas use (see the doc comment of Validate for the keywords).
// Schemas are compiled once per plugin; a keyword of the wrong JSON type
// makes the whole schema unusable (errMalformed), unknown keywords are
// ignored.

import (
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/netip"
	"net/url"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/swiftj/homebridge-mcp/internal/hbconfig"
)

// maxSchemaDepth bounds how deeply a schema may nest.
const maxSchemaDepth = 64

// schemaNode is one compiled (sub)schema.
type schemaNode struct {
	never bool // the boolean schema false: nothing matches

	types []string // allowed JSON types; empty: any

	props     []propSchema // in schema order
	propIndex map[string]*schemaNode
	required  []string // required array plus properties with required: true
	addl      *schemaNode
	reqFlag   bool // `required: true` on this node (older Homebridge form)

	hasEnum bool
	enum    []any
	oneOf   []*schemaNode
	anyOf   []*schemaNode

	minimum, maximum *big.Rat
	exclMin, exclMax *big.Rat

	minLength, maxLength int // -1: none
	pattern              *regexp.Regexp
	format               string

	items              *schemaNode
	minItems, maxItems int // -1: none
	uniqueItems        bool
}

type propSchema struct {
	key    string
	schema *schemaNode
}

var errMalformed = errors.New("malformed schema")

func malformed(format string, args ...any) error {
	return fmt.Errorf("%w: %s", errMalformed, fmt.Sprintf(format, args...))
}

// compileSchema compiles v, a schema in the value model of hbconfig.Parse.
func compileSchema(v any) (*schemaNode, error) {
	return compileNode(v, "schema", 0)
}

func compileNode(v any, where string, depth int) (*schemaNode, error) {
	if depth > maxSchemaDepth {
		return nil, malformed("nested more than %d levels deep", maxSchemaDepth)
	}
	n := &schemaNode{minLength: -1, maxLength: -1, minItems: -1, maxItems: -1}
	if b, ok := v.(bool); ok {
		n.never = !b
		return n, nil
	}
	obj, ok := v.(*hbconfig.Object)
	if !ok {
		return nil, malformed("%s is not an object", where)
	}
	get := func(k string) (any, bool) { return obj.Get(k) }

	if t, ok := get("type"); ok {
		switch tv := t.(type) {
		case string:
			n.types = addType(n.types, tv)
		case []any:
			for _, e := range tv {
				s, ok := e.(string)
				if !ok {
					return nil, malformed("%s.type must hold strings", where)
				}
				n.types = addType(n.types, s)
			}
		default:
			return nil, malformed("%s.type must be a string or an array", where)
		}
	}

	if p, ok := get("properties"); ok {
		po, ok := p.(*hbconfig.Object)
		if !ok {
			return nil, malformed("%s.properties must be an object", where)
		}
		n.propIndex = map[string]*schemaNode{}
		for i, m := range po.Members {
			if !isLast(po, i) {
				continue
			}
			sub, err := compileNode(m.Value, where+".properties."+m.Key, depth+1)
			if err != nil {
				return nil, err
			}
			n.props = append(n.props, propSchema{key: m.Key, schema: sub})
			n.propIndex[m.Key] = sub
		}
	}

	if r, ok := get("required"); ok {
		switch rv := r.(type) {
		case bool:
			n.reqFlag = rv
		case []any:
			for _, e := range rv {
				s, ok := e.(string)
				if !ok {
					return nil, malformed("%s.required must hold strings", where)
				}
				n.required = appendUnique(n.required, s)
			}
		default:
			return nil, malformed("%s.required must be an array or a boolean", where)
		}
	}
	for _, p := range n.props {
		if p.schema.reqFlag {
			n.required = appendUnique(n.required, p.key)
		}
	}

	if a, ok := get("additionalProperties"); ok {
		sub, err := compileNode(a, where+".additionalProperties", depth+1)
		if err != nil {
			return nil, err
		}
		n.addl = sub
	}

	if e, ok := get("enum"); ok {
		ev, ok := e.([]any)
		if !ok {
			return nil, malformed("%s.enum must be an array", where)
		}
		n.hasEnum, n.enum = true, ev
	}

	for _, kw := range []string{"oneOf", "anyOf"} {
		x, ok := get(kw)
		if !ok {
			continue
		}
		xv, ok := x.([]any)
		if !ok {
			return nil, malformed("%s.%s must be an array", where, kw)
		}
		var alts []*schemaNode
		for i, e := range xv {
			sub, err := compileNode(e, fmt.Sprintf("%s.%s[%d]", where, kw, i), depth+1)
			if err != nil {
				return nil, err
			}
			alts = append(alts, sub)
		}
		if kw == "oneOf" {
			n.oneOf = alts
		} else {
			n.anyOf = alts
		}
	}

	var err error
	if n.minimum, err = numberKeyword(obj, "minimum", where); err != nil {
		return nil, err
	}
	if n.maximum, err = numberKeyword(obj, "maximum", where); err != nil {
		return nil, err
	}
	for _, kw := range []string{"exclusiveMinimum", "exclusiveMaximum"} {
		x, ok := get(kw)
		if !ok {
			continue
		}
		var r *big.Rat
		switch xv := x.(type) {
		case bool: // draft 4: makes minimum/maximum exclusive
			if xv {
				if kw == "exclusiveMinimum" {
					r, n.minimum = n.minimum, nil
				} else {
					r, n.maximum = n.maximum, nil
				}
			}
		case json.Number:
			r, ok = ratOf(xv)
			if !ok {
				return nil, malformed("%s.%s is not a number", where, kw)
			}
		default:
			return nil, malformed("%s.%s must be a number", where, kw)
		}
		if kw == "exclusiveMinimum" {
			n.exclMin = r
		} else {
			n.exclMax = r
		}
	}

	for _, k := range []struct {
		name string
		dst  *int
	}{
		{"minLength", &n.minLength}, {"maxLength", &n.maxLength},
		{"minItems", &n.minItems}, {"maxItems", &n.maxItems},
	} {
		if *k.dst, err = countKeyword(obj, k.name, where); err != nil {
			return nil, err
		}
	}

	if p, ok := get("pattern"); ok {
		ps, ok := p.(string)
		if !ok {
			return nil, malformed("%s.pattern must be a string", where)
		}
		// A pattern Go's regexp cannot compile (lookaheads, for example)
		// is skipped rather than failing the whole schema.
		if re, err := regexp.Compile(ps); err == nil {
			n.pattern = re
		}
	}
	if f, ok := get("format"); ok {
		fs, ok := f.(string)
		if !ok {
			return nil, malformed("%s.format must be a string", where)
		}
		n.format = fs
	}

	if it, ok := get("items"); ok {
		// The tuple form (an array of schemas) is not checked.
		if _, tuple := it.([]any); !tuple {
			sub, err := compileNode(it, where+".items", depth+1)
			if err != nil {
				return nil, err
			}
			n.items = sub
		}
	}
	if u, ok := get("uniqueItems"); ok {
		ub, ok := u.(bool)
		if !ok {
			return nil, malformed("%s.uniqueItems must be a boolean", where)
		}
		n.uniqueItems = ub
	}
	return n, nil
}

var knownTypes = map[string]bool{
	"string": true, "number": true, "integer": true, "boolean": true,
	"object": true, "array": true, "null": true,
}

// addType adds a known type name; unknown names are ignored.
func addType(types []string, t string) []string {
	if !knownTypes[t] {
		return types
	}
	return appendUnique(types, t)
}

func appendUnique(list []string, s string) []string {
	for _, e := range list {
		if e == s {
			return list
		}
	}
	return append(list, s)
}

func numberKeyword(obj *hbconfig.Object, kw, where string) (*big.Rat, error) {
	x, ok := obj.Get(kw)
	if !ok {
		return nil, nil
	}
	num, ok := x.(json.Number)
	if !ok {
		return nil, malformed("%s.%s must be a number", where, kw)
	}
	r, ok := ratOf(num)
	if !ok {
		return nil, malformed("%s.%s is not a number", where, kw)
	}
	return r, nil
}

func countKeyword(obj *hbconfig.Object, kw, where string) (int, error) {
	x, ok := obj.Get(kw)
	if !ok {
		return -1, nil
	}
	num, ok := x.(json.Number)
	if !ok {
		return 0, malformed("%s.%s must be a number", where, kw)
	}
	r, ok := ratOf(num)
	if !ok || !r.IsInt() || r.Sign() < 0 || !r.Num().IsInt64() || r.Num().Int64() > 1<<31 {
		return 0, malformed("%s.%s must be a non-negative integer", where, kw)
	}
	return int(r.Num().Int64()), nil
}

// ratOf parses a JSON number exactly.
func ratOf(n json.Number) (*big.Rat, bool) {
	return new(big.Rat).SetString(string(n))
}

// isLast reports whether member i is the last occurrence of its key, the
// one JSON.parse keeps.
func isLast(o *hbconfig.Object, i int) bool {
	k := o.Members[i].Key
	for j := i + 1; j < len(o.Members); j++ {
		if o.Members[j].Key == k {
			return false
		}
	}
	return true
}

// emitFunc receives one schema problem: the path of the value and a message
// that already names it.
type emitFunc func(path, msg string)

// memberHook lets the caller take over one member of the top-level object
// (a block's _bridge). It returns true when it handled the member.
type memberHook func(path, key string, v any) bool

// rootExempt are the keys always allowed in a block, whatever
// additionalProperties says.
var rootExempt = map[string]bool{"platform": true, "accessory": true, "name": true, "_bridge": true}

// validateBlock checks a plugin block against its schema.
func validateBlock(path string, block *hbconfig.Object, s *schemaNode, hook memberHook, emit emitFunc) {
	validateNode(path, block, s, emit, hook, true)
}

// validateValue checks v against s.
func validateValue(path string, v any, s *schemaNode, emit emitFunc) {
	validateNode(path, v, s, emit, nil, false)
}

func validateNode(path string, v any, s *schemaNode, emit emitFunc, hook memberHook, root bool) {
	if s == nil {
		return
	}
	name := label(path)
	if s.never {
		emit(path, name+" is not allowed")
		return
	}
	if len(s.types) > 0 && !hasType(v, s.types) {
		emit(path, name+" must be "+typeList(s.types))
		return
	}
	if s.hasEnum && !inEnum(v, s.enum) {
		emit(path, name+" must be one of "+enumList(s.enum))
	}
	if len(s.oneOf) > 0 && !matchesAny(path, v, s.oneOf) {
		emit(path, name+" does not match any of the allowed forms")
	}
	if len(s.anyOf) > 0 && !matchesAny(path, v, s.anyOf) {
		emit(path, name+" does not match any of the allowed forms")
	}

	switch t := v.(type) {
	case json.Number:
		checkNumber(path, t, s, emit)
	case string:
		checkString(path, t, s, emit)
	case []any:
		checkArray(path, t, s, emit)
	case *hbconfig.Object:
		checkObject(path, t, s, emit, hook, root)
	}
}

func matchesAny(path string, v any, alts []*schemaNode) bool {
	for _, a := range alts {
		ok := true
		validateValue(path, v, a, func(string, string) { ok = false })
		if ok {
			return true
		}
	}
	return false
}

func checkNumber(path string, num json.Number, s *schemaNode, emit emitFunc) {
	r, ok := ratOf(num)
	if !ok {
		return
	}
	name := label(path)
	if s.minimum != nil && r.Cmp(s.minimum) < 0 {
		emit(path, name+" must be at least "+ratString(s.minimum))
	}
	if s.maximum != nil && r.Cmp(s.maximum) > 0 {
		emit(path, name+" must be at most "+ratString(s.maximum))
	}
	if s.exclMin != nil && r.Cmp(s.exclMin) <= 0 {
		emit(path, name+" must be greater than "+ratString(s.exclMin))
	}
	if s.exclMax != nil && r.Cmp(s.exclMax) >= 0 {
		emit(path, name+" must be less than "+ratString(s.exclMax))
	}
}

func checkString(path, str string, s *schemaNode, emit emitFunc) {
	name := label(path)
	n := utf8.RuneCountInString(str)
	if s.minLength >= 0 && n < s.minLength {
		emit(path, fmt.Sprintf("%s must be at least %d characters long", name, s.minLength))
	}
	if s.maxLength >= 0 && n > s.maxLength {
		emit(path, fmt.Sprintf("%s must be at most %d characters long", name, s.maxLength))
	}
	if s.pattern != nil && !s.pattern.MatchString(str) {
		emit(path, name+" does not match the pattern "+s.pattern.String())
	}
	if s.format != "" && str != "" && !formatOK(s.format, str) {
		emit(path, name+" must be a valid "+s.format)
	}
}

func checkArray(path string, arr []any, s *schemaNode, emit emitFunc) {
	name := label(path)
	if s.minItems >= 0 && len(arr) < s.minItems {
		emit(path, fmt.Sprintf("%s must have at least %d items", name, s.minItems))
	}
	if s.maxItems >= 0 && len(arr) > s.maxItems {
		emit(path, fmt.Sprintf("%s must have at most %d items", name, s.maxItems))
	}
	if s.uniqueItems {
	outer:
		for i := 1; i < len(arr); i++ {
			for j := 0; j < i; j++ {
				if jsonEqual(arr[i], arr[j]) {
					emit(indexPath(path, i), fmt.Sprintf("%s repeats %s", label(indexPath(path, i)), label(indexPath(path, j))))
					continue outer
				}
			}
		}
	}
	if s.items != nil {
		for i, e := range arr {
			validateValue(indexPath(path, i), e, s.items, emit)
		}
	}
}

func checkObject(path string, obj *hbconfig.Object, s *schemaNode, emit emitFunc, hook memberHook, root bool) {
	for _, k := range s.required {
		if _, ok := obj.Get(k); !ok {
			p := keyPath(path, k)
			emit(p, label(p)+" is required")
		}
	}
	for i, m := range obj.Members {
		if !isLast(obj, i) {
			continue
		}
		p := keyPath(path, m.Key)
		if hook != nil && hook(p, m.Key, m.Value) {
			continue
		}
		if sub, ok := s.propIndex[m.Key]; ok {
			validateValue(p, m.Value, sub, emit)
			continue
		}
		if s.addl == nil || (root && rootExempt[m.Key]) {
			continue
		}
		if s.addl.never {
			emit(p, label(p)+" is not allowed")
			continue
		}
		validateValue(p, m.Value, s.addl, emit)
	}
}

func hasType(v any, types []string) bool {
	for _, t := range types {
		switch t {
		case "string":
			if _, ok := v.(string); ok {
				return true
			}
		case "number":
			if _, ok := v.(json.Number); ok {
				return true
			}
		case "integer":
			if n, ok := v.(json.Number); ok {
				if r, ok := ratOf(n); ok && r.IsInt() {
					return true
				}
			}
		case "boolean":
			if _, ok := v.(bool); ok {
				return true
			}
		case "object":
			if _, ok := v.(*hbconfig.Object); ok {
				return true
			}
		case "array":
			if _, ok := v.([]any); ok {
				return true
			}
		case "null":
			if v == nil {
				return true
			}
		}
	}
	return false
}

func typeList(types []string) string {
	words := make([]string, len(types))
	for i, t := range types {
		switch t {
		case "integer", "object", "array":
			words[i] = "an " + t
		case "null":
			words[i] = "null"
		default:
			words[i] = "a " + t
		}
	}
	return strings.Join(words, " or ")
}

func inEnum(v any, enum []any) bool {
	for _, e := range enum {
		if jsonEqual(v, e) {
			return true
		}
	}
	return false
}

func enumList(enum []any) string {
	const max = 10
	parts := make([]string, 0, min(len(enum), max))
	for i, e := range enum {
		if i == max {
			parts = append(parts, "...")
			break
		}
		b, err := hbconfig.MarshalCompact(e)
		if err != nil {
			b = []byte("?")
		}
		parts = append(parts, string(b))
	}
	return strings.Join(parts, ", ")
}

// ratString writes r as a short decimal.
func ratString(r *big.Rat) string {
	if r.IsInt() {
		return r.Num().String()
	}
	if prec, exact := r.FloatPrec(); exact {
		return r.FloatString(prec)
	}
	return strings.TrimRight(strings.TrimRight(r.FloatString(6), "0"), ".")
}

// jsonEqual compares two values of the hbconfig model: numbers by value,
// objects by key regardless of order (the last of duplicate keys wins).
func jsonEqual(a, b any) bool {
	switch x := a.(type) {
	case nil:
		return b == nil
	case bool:
		y, ok := b.(bool)
		return ok && x == y
	case string:
		y, ok := b.(string)
		return ok && x == y
	case json.Number:
		y, ok := b.(json.Number)
		if !ok {
			return false
		}
		rx, ok1 := ratOf(x)
		ry, ok2 := ratOf(y)
		return ok1 && ok2 && rx.Cmp(ry) == 0
	case []any:
		y, ok := b.([]any)
		if !ok || len(x) != len(y) {
			return false
		}
		for i := range x {
			if !jsonEqual(x[i], y[i]) {
				return false
			}
		}
		return true
	case *hbconfig.Object:
		y, ok := b.(*hbconfig.Object)
		if !ok {
			return false
		}
		n := 0
		for i, m := range x.Members {
			if !isLast(x, i) {
				continue
			}
			n++
			yv, ok := y.Get(m.Key)
			if !ok || !jsonEqual(m.Value, yv) {
				return false
			}
		}
		ny := 0
		for i := range y.Members {
			if isLast(y, i) {
				ny++
			}
		}
		return n == ny
	}
	return false
}

var hostnameRE = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?(\.[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?)*\.?$`)

// formatOK checks the formats Homebridge schemas use, loosely. Unknown
// formats pass.
func formatOK(format, s string) bool {
	switch format {
	case "email":
		at := strings.LastIndexByte(s, '@')
		return at > 0 && at < len(s)-1 && !strings.ContainsAny(s, " \t\r\n")
	case "uri":
		u, err := url.Parse(s)
		return err == nil && u.Scheme != ""
	case "hostname":
		return len(s) <= 253 && hostnameRE.MatchString(s)
	case "ipv4":
		a, err := netip.ParseAddr(s)
		return err == nil && a.Is4()
	}
	return true
}
