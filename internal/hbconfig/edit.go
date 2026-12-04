package hbconfig

// Editing helpers for config writes (roadmap phase 5): putting secrets back
// into a config a client sent with Marker placeholders, merge patches,
// semantic comparison, and diffs for previews and the change history.
//
// All of them work on the value model of Parse (*Object, []any,
// json.Number, string, bool, nil) and never modify their arguments.

import (
	"bytes"
	"encoding/json"
	"math/big"
	"math/bits"
	"strconv"
	"strings"
)

// Op is the kind of a Change.
type Op string

// Change operations.
const (
	OpAdd    Op = "add"
	OpRemove Op = "remove"
	OpChange Op = "change"
)

// Change is one difference between two configs.
type Change struct {
	// Path names the value: object keys joined with ".", array indexes in
	// brackets, as in "platforms[2].username" or "bridge.port". A key that
	// is not a plain identifier ([A-Za-z_$][A-Za-z0-9_$]*) is written
	// quoted in brackets: `platforms[0]["my key"]`. The root is "".
	Path string `json:"path"`
	Op   Op     `json:"op"`
	// Before is the old value (absent for OpAdd), After the new one (absent
	// for OpRemove), in the value model of Parse.
	Before any `json:"before,omitempty"`
	After  any `json:"after,omitempty"`
}

// RestoreError reports Marker placeholders that have no stored value to
// stand for.
type RestoreError struct {
	// Paths of the placeholders, in document order.
	Paths []string
}

func (e *RestoreError) Error() string {
	return restoreErrorText(e.Paths)
}

// idFields are the members that identify an object in an array, in order of
// preference.
var idFields = [...]string{"platform", "accessory", "name", "id", "username"}

// Restore returns a copy of proposed in which every Marker that stands for a
// secret is replaced by the matching value of current, so a client can send
// back a redacted config and keep the stored secrets (docs/security.md,
// Secrets).
//
// Matching: object members by key. Array elements that are objects with
// identifying fields ("platform", "accessory", "name", "id", "username")
// match a current element when they share at least one of those fields and
// every identifying field present on both sides has equal values (a field
// whose value is Marker is ignored). When several current elements match,
// the one at the same index wins if it matches, else the first one not
// already matched by another element. Other elements match by index, and
// only a current element that has no identifying fields either, so an entry
// is never matched by position alone. A Marker whose counterpart is
// missing, or whose counterpart is not itself redacted by Redact at that
// place (so the client could not have received a Marker there), is an
// error: a *RestoreError listing every such path. A Marker that is the
// stored value itself (current holds the literal Marker text) is kept.
func Restore(proposed, current any) (any, error) {
	var r restorer
	out := r.value(proposed, current, true, modeNormal, "")
	if len(r.bad) > 0 {
		return nil, &RestoreError{Paths: r.bad}
	}
	return out, nil
}

// restoreMode says how Redact treats the place being restored.
type restoreMode int

const (
	modeNormal restoreMode = iota // searched by Redact
	modeSecret                    // the value of a secret-named member, replaced whole
	modeOpaque                    // inside such a value, never searched
)

type restorer struct {
	bad []string
}

func (r *restorer) value(p, c any, hasC bool, mode restoreMode, path string) any {
	p = normalize(p)
	if hasC {
		c = normalize(c)
	}
	switch t := p.(type) {
	case string:
		if t != Marker {
			return t
		}
		if hasC {
			cs, isString := c.(string)
			if isString && cs == Marker {
				return Marker
			}
			switch mode {
			case modeNormal:
				if isString && HasInlineSecret(cs) {
					return cs
				}
			case modeSecret:
				if hasContent(c) {
					return Clone(c)
				}
			}
		}
		r.bad = append(r.bad, path)
		return t
	case *Object:
		co, _ := c.(*Object)
		out := &Object{Members: make([]Member, len(t.Members))}
		for i, m := range t.Members {
			child := modeOpaque
			if mode == modeNormal {
				child = modeNormal
				if IsSecretKey(m.Key) {
					child = modeSecret
				}
			}
			cv, ok := co.Get(m.Key)
			out.Members[i] = Member{Key: m.Key, Value: r.value(m.Value, cv, ok, child, keyPath(path, m.Key))}
		}
		return out
	case []any:
		child := modeOpaque
		if mode == modeNormal {
			child = modeNormal
		}
		ca, _ := c.([]any)
		match := matchElements(t, ca)
		out := make([]any, len(t))
		for i, e := range t {
			var cv any
			if match[i] >= 0 {
				cv = ca[match[i]]
			}
			out[i] = r.value(e, cv, match[i] >= 0, child, indexPath(path, i))
		}
		return out
	}
	return Clone(p)
}

// matchElements returns, for each element of p, the index of its
// counterpart in c, or -1.
func matchElements(p, c []any) []int {
	match := make([]int, len(p))
	used := make([]bool, len(c))
	pid := make([]*Object, len(p))
	cid := make([]*Object, len(c))
	for i, e := range p {
		match[i] = -1
		pid[i] = identifiable(e)
	}
	for j, e := range c {
		cid[j] = identifiable(e)
	}
	for i := range p {
		if i >= len(c) {
			break
		}
		if pid[i] != nil {
			if cid[i] != nil && sameIdentity(pid[i], cid[i]) {
				match[i], used[i] = i, true
			}
		} else if cid[i] == nil {
			match[i], used[i] = i, true
		}
	}
	for i := range p {
		if match[i] >= 0 || pid[i] == nil {
			continue
		}
		for j := range c {
			if !used[j] && cid[j] != nil && sameIdentity(pid[i], cid[j]) {
				match[i], used[j] = j, true
				break
			}
		}
	}
	return match
}

// identifiable returns v as an object when it is one with at least one
// identifying field (other than Marker), else nil.
func identifiable(v any) *Object {
	o, ok := normalize(v).(*Object)
	if !ok {
		return nil
	}
	for _, f := range idFields {
		if fv, ok := o.Get(f); ok && !isMarker(fv) {
			return o
		}
	}
	return nil
}

// sameIdentity reports whether a and b share an identifying field and agree
// on every identifying field both have.
func sameIdentity(a, b *Object) bool {
	shared := false
	for _, f := range idFields {
		av, aok := a.Get(f)
		bv, bok := b.Get(f)
		if !aok || !bok || isMarker(av) || isMarker(bv) {
			continue
		}
		if !Equal(av, bv) {
			return false
		}
		shared = true
	}
	return shared
}

// sameKind reports whether the first identifying field a and b share has
// equal values: for platforms, the same "platform". It pairs up renamed
// entries in Diff.
func sameKind(a, b *Object) bool {
	for _, f := range idFields {
		av, aok := a.Get(f)
		bv, bok := b.Get(f)
		if !aok || !bok || isMarker(av) || isMarker(bv) {
			continue
		}
		return Equal(av, bv)
	}
	return false
}

func isMarker(v any) bool {
	s, ok := v.(string)
	return ok && s == Marker
}

// normalize turns the other spellings of the value model into the main
// one: a nil *Object or map is null, a map is an *Object with sorted keys.
// Values are shared, not copied.
func normalize(v any) any {
	switch t := v.(type) {
	case *Object:
		if t == nil {
			return nil
		}
	case map[string]any:
		if t == nil {
			return nil
		}
		return &Object{Members: sortedMembers(t)}
	}
	return v
}

// MergePatch applies patch to target as a JSON merge patch (RFC 7396) and
// returns the result: objects merge recursively, a null member deletes the
// key, anything else (arrays included) replaces. New keys are appended
// after the existing ones; existing keys keep their place. A patch that is
// not an object replaces target whole.
func MergePatch(target, patch any) any {
	return mergeInto(Clone(normalize(target)), patch)
}

// mergeInto applies patch to target, which it owns and may change.
func mergeInto(target, patch any) any {
	po, ok := normalize(patch).(*Object)
	if !ok {
		return Clone(normalize(patch))
	}
	to, ok := target.(*Object)
	if !ok {
		to = &Object{}
	}
	for _, m := range po.Members {
		if normalize(m.Value) == nil {
			to.Members = deleteKey(to.Members, m.Key)
			continue
		}
		old, _ := to.Get(m.Key)
		to.Set(m.Key, mergeInto(old, m.Value))
	}
	return to
}

func deleteKey(members []Member, key string) []Member {
	out := members[:0]
	for _, m := range members {
		if m.Key != key {
			out = append(out, m)
		}
	}
	return out
}

// Equal reports whether a and b hold the same JSON value: object members
// compared by key regardless of order (duplicate keys: the last wins, as
// JSON.parse does), arrays in order, numbers by numeric value (1, 1.0 and
// 1e0 are equal; integers compared exactly even beyond 2^53).
func Equal(a, b any) bool {
	a, b = normalize(a), normalize(b)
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
		return ok && numbersEqual(x, y)
	case []any:
		y, ok := b.([]any)
		if !ok || len(x) != len(y) {
			return false
		}
		for i := range x {
			if !Equal(x[i], y[i]) {
				return false
			}
		}
		return true
	case *Object:
		y, ok := b.(*Object)
		if !ok {
			return false
		}
		mx, my := lastValues(x), lastValues(y)
		if len(mx) != len(my) {
			return false
		}
		for k, v := range mx {
			w, ok := my[k]
			if !ok || !Equal(v, w) {
				return false
			}
		}
		return true
	}
	return false
}

// lastValues maps each key of o to its value, the last occurrence winning.
func lastValues(o *Object) map[string]any {
	m := make(map[string]any, len(o.Members))
	for _, mem := range o.Members {
		m[mem.Key] = mem.Value
	}
	return m
}

// decimal is a number as sign, significant digits (no leading or trailing
// zeros) and a power of ten: value = digits × 10^exp. Zero has no digits.
type decimal struct {
	neg    bool
	digits string
	exp    big.Int
}

func numbersEqual(x, y json.Number) bool {
	if x == y {
		return true
	}
	dx, okx := parseDecimal(string(x))
	dy, oky := parseDecimal(string(y))
	if !okx || !oky {
		return false
	}
	return dx.neg == dy.neg && dx.digits == dy.digits && dx.exp.Cmp(&dy.exp) == 0
}

// parseDecimal reads a JSON number exactly, without converting it to a
// float, so huge exponents cost nothing and no digit is lost.
func parseDecimal(s string) (*decimal, bool) {
	if !validNumber(s) {
		return nil, false
	}
	d := &decimal{}
	i := 0
	if s[i] == '-' {
		d.neg = true
		i++
	}
	start := i
	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		i++
	}
	intPart := s[start:i]
	frac := ""
	if i < len(s) && s[i] == '.' {
		i++
		start = i
		for i < len(s) && s[i] >= '0' && s[i] <= '9' {
			i++
		}
		frac = s[start:i]
	}
	if i < len(s) && (s[i] == 'e' || s[i] == 'E') {
		i++
		if _, ok := d.exp.SetString(strings.TrimPrefix(s[i:], "+"), 10); !ok {
			return nil, false
		}
	}
	digits := strings.TrimLeft(intPart+frac, "0")
	if digits == "" {
		return &decimal{}, true // zero, whatever its sign
	}
	trimmed := strings.TrimRight(digits, "0")
	shift := int64(len(digits)-len(trimmed)) - int64(len(frac))
	d.digits = trimmed
	d.exp.Add(&d.exp, big.NewInt(shift))
	return d, true
}

// Diff lists the differences from before to after, in document order of
// after (removed members where they stood in before). Objects are compared
// member by member; arrays element by element by index, except that arrays
// holding objects with identifying fields are aligned first (a longest
// common subsequence of elements with the same identity, as Restore matches
// them, or Equal for other elements), so that inserting a platform reports
// one add, not a change of every later element. Between aligned elements,
// an object is paired with a removed one whose first shared identifying
// field is equal (a renamed platform of the same type) and reported as
// changes inside it. Paths of added and changed elements use their index in
// after, removed ones their index in before. Values that are Equal produce
// nothing. Before and After of each Change are deep copies.
func Diff(before, after any) []Change {
	var d differ
	d.value("", before, after)
	return d.out
}

// maxAlignCells bounds the table used to align two arrays; larger arrays
// are compared by index.
const maxAlignCells = 1 << 22

type differ struct {
	out []Change
}

func (d *differ) add(path string, v any) {
	d.out = append(d.out, Change{Path: path, Op: OpAdd, After: Clone(v)})
}

func (d *differ) remove(path string, v any) {
	d.out = append(d.out, Change{Path: path, Op: OpRemove, Before: Clone(v)})
}

func (d *differ) value(path string, a, b any) {
	if Equal(a, b) {
		return
	}
	switch x := normalize(a).(type) {
	case *Object:
		if y, ok := normalize(b).(*Object); ok {
			d.objects(path, x, y)
			return
		}
	case []any:
		if y, ok := normalize(b).([]any); ok {
			d.arrays(path, x, y)
			return
		}
	}
	d.out = append(d.out, Change{Path: path, Op: OpChange, Before: Clone(a), After: Clone(b)})
}

func (d *differ) objects(path string, x, y *Object) {
	xKeys, yKeys := uniqueKeys(x), uniqueKeys(y)
	xPos := make(map[string]int, len(xKeys))
	for i, k := range xKeys {
		xPos[k] = i
	}
	inY := make(map[string]bool, len(yKeys))
	for _, k := range yKeys {
		inY[k] = true
	}
	next := 0 // the next key of x that may still be reported removed
	flush := func(upTo int) {
		for ; next < upTo; next++ {
			if k := xKeys[next]; !inY[k] {
				v, _ := x.Get(k)
				d.remove(keyPath(path, k), v)
			}
		}
	}
	for _, k := range yKeys {
		bv, _ := y.Get(k)
		pos, ok := xPos[k]
		if !ok {
			d.add(keyPath(path, k), bv)
			continue
		}
		flush(pos)
		av, _ := x.Get(k)
		d.value(keyPath(path, k), av, bv)
	}
	flush(len(xKeys))
}

// uniqueKeys returns the keys of o in order of first appearance.
func uniqueKeys(o *Object) []string {
	seen := make(map[string]bool, len(o.Members))
	keys := make([]string, 0, len(o.Members))
	for _, m := range o.Members {
		if !seen[m.Key] {
			seen[m.Key] = true
			keys = append(keys, m.Key)
		}
	}
	return keys
}

func (d *differ) arrays(path string, a, b []any) {
	aid := make([]*Object, len(a))
	bid := make([]*Object, len(b))
	hasID := false
	for i, e := range a {
		aid[i] = identifiable(e)
		hasID = hasID || aid[i] != nil
	}
	for j, e := range b {
		bid[j] = identifiable(e)
		hasID = hasID || bid[j] != nil
	}
	if !hasID || len(a)*len(b) > maxAlignCells {
		n := min(len(a), len(b))
		for i := range n {
			d.value(indexPath(path, i), a[i], b[i])
		}
		for j := n; j < len(b); j++ {
			d.add(indexPath(path, j), b[j])
		}
		for i := n; i < len(a); i++ {
			d.remove(indexPath(path, i), a[i])
		}
		return
	}

	same := func(i, j int) bool {
		switch {
		case aid[i] != nil && bid[j] != nil:
			return sameIdentity(aid[i], bid[j])
		case aid[i] == nil && bid[j] == nil:
			return Equal(a[i], b[j])
		}
		return false
	}
	pairable := func(i, j int) bool {
		switch {
		case aid[i] != nil && bid[j] != nil:
			return sameKind(aid[i], bid[j])
		case aid[i] == nil && bid[j] == nil:
			return true
		}
		return false
	}

	// Longest common subsequence of same elements.
	n, m := len(a), len(b)
	w := m + 1
	table := make([]int32, (n+1)*w)
	for i := n - 1; i >= 0; i-- {
		for j := m - 1; j >= 0; j-- {
			switch {
			case same(i, j):
				table[i*w+j] = table[(i+1)*w+j+1] + 1
			case table[(i+1)*w+j] >= table[i*w+j+1]:
				table[i*w+j] = table[(i+1)*w+j]
			default:
				table[i*w+j] = table[i*w+j+1]
			}
		}
	}

	// gap reports a[a0:a1] against b[b0:b1], none of them aligned.
	gap := func(a0, a1, b0, b1 int) {
		next := a0
		for j := b0; j < b1; j++ {
			pair := -1
			for i := next; i < a1; i++ {
				if pairable(i, j) {
					pair = i
					break
				}
			}
			if pair < 0 {
				d.add(indexPath(path, j), b[j])
				continue
			}
			for ; next < pair; next++ {
				d.remove(indexPath(path, next), a[next])
			}
			next = pair + 1
			d.value(indexPath(path, j), a[pair], b[j])
		}
		for ; next < a1; next++ {
			d.remove(indexPath(path, next), a[next])
		}
	}

	i, j := 0, 0
	gi, gj := 0, 0
	for i < n && j < m {
		switch {
		case same(i, j) && table[i*w+j] == table[(i+1)*w+j+1]+1:
			gap(gi, i, gj, j)
			d.value(indexPath(path, j), a[i], b[j])
			i++
			j++
			gi, gj = i, j
		case table[(i+1)*w+j] >= table[i*w+j+1]:
			i++
		default:
			j++
		}
	}
	gap(gi, n, gj, m)
}

// keyPath appends an object key to path.
func keyPath(path, key string) string {
	if isIdentifier(key) {
		if path == "" {
			return key
		}
		return path + "." + key
	}
	var b bytes.Buffer
	b.WriteString(path)
	b.WriteByte('[')
	writeString(&b, key)
	b.WriteByte(']')
	return b.String()
}

// indexPath appends an array index to path.
func indexPath(path string, i int) string {
	return path + "[" + strconv.Itoa(i) + "]"
}

func isIdentifier(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '_' || c == '$' || ('A' <= c && c <= 'Z') || ('a' <= c && c <= 'z'):
		case i > 0 && '0' <= c && c <= '9':
		default:
			return false
		}
	}
	return true
}

// UnifiedDiff returns a unified diff (3 lines of context, "--- before" and
// "+++ after" headers, @@ hunk headers) of before and after written with
// MarshalIndent and 2-space indentation. It returns "" when they are
// Equal. Callers pass redacted values; UnifiedDiff does not redact.
//
// Hunk headers follow GNU diff: a range of one line is written without its
// count ("@@ -3 +3,2 @@") and an empty range names the line before it.
// Neither side ends in a newline, and no "\ No newline at end of file"
// line is written.
func UnifiedDiff(before, after any) string {
	if Equal(before, after) {
		return ""
	}
	return unifiedLines(marshalLines(before), marshalLines(after))
}

func marshalLines(v any) []string {
	data, err := MarshalIndent(v, "  ")
	if err != nil {
		return []string{"(cannot write value: " + err.Error() + ")"}
	}
	return strings.Split(string(data), "\n")
}

// diffContext is the number of unchanged lines around each change.
const diffContext = 3

// lineOp is one line of an edit script: ' ' kept, '-' removed, '+' added.
// ai and bi are the positions in before and after where it stands.
type lineOp struct {
	kind   byte
	ai, bi int
}

// unifiedLines writes the unified diff of two line lists, or "" when they
// are the same.
func unifiedLines(a, b []string) string {
	ma, mb := matchLines(a, b)
	var ops []lineOp
	i, j := 0, 0
	for i < len(a) || j < len(b) {
		switch {
		case i < len(a) && !ma[i]:
			ops = append(ops, lineOp{'-', i, j})
			i++
		case j < len(b) && !mb[j]:
			ops = append(ops, lineOp{'+', i, j})
			j++
		default:
			ops = append(ops, lineOp{' ', i, j})
			i++
			j++
		}
	}

	var sb strings.Builder
	k := 0
	for {
		for k < len(ops) && ops[k].kind == ' ' {
			k++
		}
		if k == len(ops) {
			break
		}
		start := max(k-diffContext, 0)
		end := k
		for {
			for end < len(ops) && ops[end].kind != ' ' {
				end++
			}
			next := end
			for next < len(ops) && ops[next].kind == ' ' {
				next++
			}
			if next < len(ops) && next-end <= 2*diffContext {
				end = next
				continue
			}
			end = min(end+diffContext, len(ops))
			break
		}
		if sb.Len() == 0 {
			sb.WriteString("--- before\n+++ after\n")
		}
		aLen, bLen := 0, 0
		for _, op := range ops[start:end] {
			if op.kind != '+' {
				aLen++
			}
			if op.kind != '-' {
				bLen++
			}
		}
		sb.WriteString("@@ -")
		sb.WriteString(hunkRange(ops[start].ai, aLen))
		sb.WriteString(" +")
		sb.WriteString(hunkRange(ops[start].bi, bLen))
		sb.WriteString(" @@\n")
		for _, op := range ops[start:end] {
			sb.WriteByte(op.kind)
			if op.kind == '+' {
				sb.WriteString(b[op.bi])
			} else {
				sb.WriteString(a[op.ai])
			}
			sb.WriteByte('\n')
		}
		k = end
	}
	return sb.String()
}

// hunkRange writes the range of a hunk that starts at 0-based line start
// and spans n lines.
func hunkRange(start, n int) string {
	switch n {
	case 0:
		return strconv.Itoa(start) + ",0"
	case 1:
		return strconv.Itoa(start + 1)
	}
	return strconv.Itoa(start+1) + "," + strconv.Itoa(n)
}

// maxLCSCells bounds the bit table of matchLines (8 MiB); past it the
// differing middle is reported as removed and added whole.
const maxLCSCells = 1 << 26

// matchLines marks the lines of a and b that belong to a longest common
// subsequence. Common prefix and suffix are taken first; the rest uses the
// bit-parallel LCS of Hyyrö (O(n·m/64) time), keeping every row for the
// trace back.
func matchLines(a, b []string) (ma, mb []bool) {
	ma, mb = make([]bool, len(a)), make([]bool, len(b))
	lo := 0
	for lo < len(a) && lo < len(b) && a[lo] == b[lo] {
		ma[lo], mb[lo] = true, true
		lo++
	}
	ah, bh := len(a), len(b)
	for ah > lo && bh > lo && a[ah-1] == b[bh-1] {
		ah--
		bh--
		ma[ah], mb[bh] = true, true
	}
	x, y := a[lo:ah], b[lo:bh]
	n, m := len(x), len(y)
	if n == 0 || m == 0 || n*m > maxLCSCells {
		return ma, mb
	}

	words := (m + 63) / 64
	// Match masks: bit j of masks[line] is set when y[j] == line.
	masks := make(map[string][]uint64)
	for j, line := range y {
		mask := masks[line]
		if mask == nil {
			mask = make([]uint64, words)
			masks[line] = mask
		}
		mask[j/64] |= 1 << (j % 64)
	}
	// rows[i] is the bit vector after x[:i]; a zero bit at j marks a
	// position where the LCS length of x[:i] and y[:j+1] grows.
	rows := make([]uint64, (n+1)*words)
	for w := range words {
		rows[w] = ^uint64(0)
	}
	for i, line := range x {
		prev := rows[i*words : (i+1)*words]
		cur := rows[(i+1)*words : (i+2)*words]
		mask := masks[line]
		if mask == nil {
			copy(cur, prev)
			continue
		}
		var carry uint64
		for w := range words {
			v := prev[w]
			u := v & mask[w]
			sum, c := bits.Add64(v, u, carry)
			carry = c
			cur[w] = sum | (v &^ mask[w])
		}
	}
	// lcs(i, j) is the LCS length of x[:i] and y[:j].
	lcs := func(i, j int) int {
		row := rows[i*words : (i+1)*words]
		count := 0
		for w := 0; w < j/64; w++ {
			count += 64 - bits.OnesCount64(row[w])
		}
		if r := j % 64; r > 0 {
			count += r - bits.OnesCount64(row[j/64]&(1<<r-1))
		}
		return count
	}
	i, j := n, m
	for i > 0 && j > 0 {
		switch {
		case x[i-1] == y[j-1]:
			i--
			j--
			ma[lo+i], mb[lo+j] = true, true
		case lcs(i-1, j) >= lcs(i, j-1):
			i--
		default:
			j--
		}
	}
	return ma, mb
}

func restoreErrorText(paths []string) string {
	const max = 10
	s := "secret placeholder " + Marker + " has no stored value at "
	if len(paths) > 1 {
		s = "secret placeholders " + Marker + " have no stored value at "
	}
	shown := paths
	if len(shown) > max {
		shown = shown[:max]
	}
	for i, p := range shown {
		if i > 0 {
			s += ", "
		}
		if p == "" {
			p = "(root)"
		}
		s += p
	}
	if len(paths) > max {
		s += " and others"
	}
	return s + "; send the real value or remove the member"
}
