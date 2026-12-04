// Package hbconfig reads, redacts and writes Homebridge's config.json.
//
// config.json is edited by hand, so this package never reorders it. Values
// are held in an ordered form:
//
//   - JSON objects are *Object, whose members keep the order of the file
//     (duplicate keys are kept too, as written);
//   - arrays are []any;
//   - numbers are json.Number, holding the exact text of the file, so 1e3
//     stays 1e3 and integers beyond 2^53 lose no digits;
//   - strings are string, booleans bool, and null is nil.
//
// Marshal writes the same layout JavaScript's JSON.stringify does, so a file
// written by the Homebridge UI (4-space indentation) and read with Parse
// comes back byte for byte from MarshalIndent with four spaces.
package hbconfig

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"unicode/utf8"
)

// maxDepth bounds how deeply objects and arrays may nest.
const maxDepth = 512

// Member is one key and value of an Object.
type Member struct {
	Key   string
	Value any
}

// Object is a JSON object that keeps its members in order. The zero value
// is an empty object.
type Object struct {
	Members []Member
}

// Len is the number of members.
func (o *Object) Len() int {
	if o == nil {
		return 0
	}
	return len(o.Members)
}

// Get returns the value of key. When the key appears more than once the
// last one wins, as in JavaScript's JSON.parse.
func (o *Object) Get(key string) (any, bool) {
	if o == nil {
		return nil, false
	}
	for i := len(o.Members) - 1; i >= 0; i-- {
		if o.Members[i].Key == key {
			return o.Members[i].Value, true
		}
	}
	return nil, false
}

// Set replaces the value of key in place (its last occurrence), or appends
// the key at the end when it is new.
func (o *Object) Set(key string, v any) {
	for i := len(o.Members) - 1; i >= 0; i-- {
		if o.Members[i].Key == key {
			o.Members[i].Value = v
			return
		}
	}
	o.Members = append(o.Members, Member{Key: key, Value: v})
}

// Keys returns the keys in order.
func (o *Object) Keys() []string {
	if o == nil {
		return nil
	}
	keys := make([]string, len(o.Members))
	for i, m := range o.Members {
		keys[i] = m.Key
	}
	return keys
}

// MarshalJSON writes o compactly with its order kept, so an Object can be
// embedded in values marshalled by encoding/json.
func (o *Object) MarshalJSON() ([]byte, error) {
	if o == nil {
		return []byte("null"), nil
	}
	return MarshalCompact(o)
}

// UnmarshalJSON reads a JSON object with its order kept.
func (o *Object) UnmarshalJSON(data []byte) error {
	obj, err := ParseObject(data)
	if err != nil {
		return err
	}
	*o = *obj
	return nil
}

// Parse decodes one JSON value. Anything after it other than white space is
// an error.
func Parse(data []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	tok, err := dec.Token()
	if err != nil {
		return nil, parseError(err)
	}
	v, err := parseValue(dec, tok, 0)
	if err != nil {
		return nil, err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		if err == nil {
			err = errors.New("unexpected data after the top-level value")
		}
		return nil, parseError(err)
	}
	return v, nil
}

// ParseObject is Parse for a document that must be a JSON object, as
// config.json is.
func ParseObject(data []byte) (*Object, error) {
	v, err := Parse(data)
	if err != nil {
		return nil, err
	}
	obj, ok := v.(*Object)
	if !ok {
		return nil, fmt.Errorf("hbconfig: expected a JSON object, got %s", kind(v))
	}
	return obj, nil
}

func parseError(err error) error {
	if errors.Is(err, io.EOF) {
		err = io.ErrUnexpectedEOF
	}
	return fmt.Errorf("hbconfig: invalid JSON: %w", err)
}

func parseValue(dec *json.Decoder, tok json.Token, depth int) (any, error) {
	switch t := tok.(type) {
	case json.Delim:
		if depth >= maxDepth {
			return nil, fmt.Errorf("hbconfig: JSON nested more than %d levels deep", maxDepth)
		}
		switch t {
		case '{':
			obj := &Object{}
			for {
				tok, err := dec.Token()
				if err != nil {
					return nil, parseError(err)
				}
				if tok == json.Delim('}') {
					return obj, nil
				}
				key, ok := tok.(string)
				if !ok {
					return nil, parseError(fmt.Errorf("object key is %v", tok))
				}
				tok, err = dec.Token()
				if err != nil {
					return nil, parseError(err)
				}
				v, err := parseValue(dec, tok, depth+1)
				if err != nil {
					return nil, err
				}
				obj.Members = append(obj.Members, Member{Key: key, Value: v})
			}
		case '[':
			arr := []any{}
			for {
				tok, err := dec.Token()
				if err != nil {
					return nil, parseError(err)
				}
				if tok == json.Delim(']') {
					return arr, nil
				}
				v, err := parseValue(dec, tok, depth+1)
				if err != nil {
					return nil, err
				}
				arr = append(arr, v)
			}
		}
		return nil, parseError(fmt.Errorf("unexpected %v", t))
	case nil, bool, string, json.Number:
		return t, nil
	}
	return nil, parseError(fmt.Errorf("unexpected token %v", tok))
}

// Marshal writes v as JSON indented by two spaces.
func Marshal(v any) ([]byte, error) {
	return MarshalIndent(v, "  ")
}

// MarshalCompact writes v as JSON without any white space.
func MarshalCompact(v any) ([]byte, error) {
	return MarshalIndent(v, "")
}

// MarshalIndent writes v as JSON the way JSON.stringify(v, null, indent)
// does: each member and element on its own line, indented once per level,
// ": " between key and value, empty objects and arrays as {} and [], and no
// trailing newline. An empty indent gives compact output. Strings are
// escaped as JSON.stringify escapes them (no HTML escaping); numbers are
// written exactly as held.
//
// v may hold the types Parse returns, plus map[string]any (written with
// sorted keys, for convenience). Anything else is an error.
func MarshalIndent(v any, indent string) ([]byte, error) {
	var b bytes.Buffer
	if err := writeValue(&b, v, indent, 0); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

func writeValue(b *bytes.Buffer, v any, indent string, depth int) error {
	if depth > maxDepth {
		return fmt.Errorf("hbconfig: value nested more than %d levels deep", maxDepth)
	}
	switch t := v.(type) {
	case nil:
		b.WriteString("null")
	case bool:
		if t {
			b.WriteString("true")
		} else {
			b.WriteString("false")
		}
	case json.Number:
		if !validNumber(string(t)) {
			return fmt.Errorf("hbconfig: invalid number %q", string(t))
		}
		b.WriteString(string(t))
	case string:
		writeString(b, t)
	case []any:
		if len(t) == 0 {
			b.WriteString("[]")
			return nil
		}
		b.WriteByte('[')
		for i, e := range t {
			if i > 0 {
				b.WriteByte(',')
			}
			newline(b, indent, depth+1)
			if err := writeValue(b, e, indent, depth+1); err != nil {
				return err
			}
		}
		newline(b, indent, depth)
		b.WriteByte(']')
	case *Object:
		if t == nil {
			b.WriteString("null")
			return nil
		}
		return writeMembers(b, t.Members, indent, depth)
	case map[string]any:
		if t == nil {
			b.WriteString("null")
			return nil
		}
		return writeMembers(b, sortedMembers(t), indent, depth)
	default:
		return fmt.Errorf("hbconfig: cannot write a value of type %T", v)
	}
	return nil
}

func writeMembers(b *bytes.Buffer, members []Member, indent string, depth int) error {
	if len(members) == 0 {
		b.WriteString("{}")
		return nil
	}
	b.WriteByte('{')
	for i, m := range members {
		if i > 0 {
			b.WriteByte(',')
		}
		newline(b, indent, depth+1)
		writeString(b, m.Key)
		b.WriteByte(':')
		if indent != "" {
			b.WriteByte(' ')
		}
		if err := writeValue(b, m.Value, indent, depth+1); err != nil {
			return err
		}
	}
	newline(b, indent, depth)
	b.WriteByte('}')
	return nil
}

func newline(b *bytes.Buffer, indent string, depth int) {
	if indent == "" {
		return
	}
	b.WriteByte('\n')
	for range depth {
		b.WriteString(indent)
	}
}

// writeString quotes s as JSON.stringify does: '"' and '\' are escaped,
// control characters use \b \f \n \r \t or \u00xx (lower-case hex), and
// everything else, U+2028 and U+2029 included, is written as is. Bytes that
// are not valid UTF-8 become U+FFFD.
func writeString(b *bytes.Buffer, s string) {
	const hex = "0123456789abcdef"
	b.WriteByte('"')
	for i := 0; i < len(s); {
		c := s[i]
		if c < utf8.RuneSelf {
			switch c {
			case '"':
				b.WriteString(`\"`)
			case '\\':
				b.WriteString(`\\`)
			case '\b':
				b.WriteString(`\b`)
			case '\f':
				b.WriteString(`\f`)
			case '\n':
				b.WriteString(`\n`)
			case '\r':
				b.WriteString(`\r`)
			case '\t':
				b.WriteString(`\t`)
			default:
				if c < 0x20 {
					b.WriteString(`\u00`)
					b.WriteByte(hex[c>>4])
					b.WriteByte(hex[c&0xF])
				} else {
					b.WriteByte(c)
				}
			}
			i++
			continue
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		if r == utf8.RuneError && size == 1 {
			b.WriteRune(utf8.RuneError)
		} else {
			b.WriteString(s[i : i+size])
		}
		i += size
	}
	b.WriteByte('"')
}

// validNumber reports whether s is a JSON number.
func validNumber(s string) bool {
	if s == "" || (s[0] != '-' && (s[0] < '0' || s[0] > '9')) {
		return false
	}
	var n json.Number
	return json.Unmarshal([]byte(s), &n) == nil
}

func sortedMembers(m map[string]any) []Member {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	// Byte order, as encoding/json sorts map keys.
	slices.Sort(keys)
	out := make([]Member, len(keys))
	for i, k := range keys {
		out[i] = Member{Key: k, Value: m[k]}
	}
	return out
}

// Clone returns a deep copy of v. Values of types Parse does not return are
// shared, not copied.
func Clone(v any) any {
	switch t := v.(type) {
	case *Object:
		if t == nil {
			return t
		}
		out := &Object{Members: make([]Member, len(t.Members))}
		for i, m := range t.Members {
			out.Members[i] = Member{Key: m.Key, Value: Clone(m.Value)}
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, e := range t {
			out[i] = Clone(e)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, e := range t {
			out[k] = Clone(e)
		}
		return out
	}
	return v
}

// kind names the JSON type of v, for error messages.
func kind(v any) string {
	switch v.(type) {
	case nil:
		return "null"
	case bool:
		return "a boolean"
	case json.Number:
		return "a number"
	case string:
		return "a string"
	case []any:
		return "an array"
	case *Object, map[string]any:
		return "an object"
	}
	return fmt.Sprintf("%T", v)
}
