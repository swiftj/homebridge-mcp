package hbconfig

// Editing helpers for config writes (roadmap phase 5): putting secrets back
// into a config a client sent with Marker placeholders, merge patches,
// semantic comparison, and diffs for previews and the change history.
//
// All of them work on the value model of Parse (*Object, []any,
// json.Number, string, bool, nil) and never modify their arguments.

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

// Restore returns a copy of proposed in which every Marker that stands for a
// secret is replaced by the matching value of current, so a client can send
// back a redacted config and keep the stored secrets (docs/security.md,
// Secrets).
//
// Matching: object members by key; array elements by their identifying
// fields when they are objects (the first of "platform", "accessory",
// "name", "id", "username" whose values, all of them present on both sides,
// are equal; when several current elements match, the one at the same index
// if it is among them, else the first unused), otherwise by index. A Marker
// whose counterpart is missing, or whose counterpart is not itself redacted
// by Redact at that place (so the client could not have received a Marker
// there), is an error: a *RestoreError listing every such path. A Marker
// that is the stored value itself (current holds the literal Marker text)
// is kept.
func Restore(proposed, current any) (any, error) {
	panic("hbconfig.Restore: not implemented")
}

// MergePatch applies patch to target as a JSON merge patch (RFC 7396) and
// returns the result: objects merge recursively, a null member deletes the
// key, anything else (arrays included) replaces. New keys are appended
// after the existing ones; existing keys keep their place. A patch that is
// not an object replaces target whole.
func MergePatch(target, patch any) any {
	panic("hbconfig.MergePatch: not implemented")
}

// Equal reports whether a and b hold the same JSON value: object members
// compared by key regardless of order (duplicate keys: the last wins, as
// JSON.parse does), arrays in order, numbers by numeric value (1, 1.0 and
// 1e0 are equal; integers compared exactly even beyond 2^53).
func Equal(a, b any) bool {
	panic("hbconfig.Equal: not implemented")
}

// Diff lists the differences from before to after, in document order of
// after (removed members where they stood in before). Objects are compared
// member by member; arrays element by element by index, except that arrays
// of objects are aligned by identifying field first (the same fields as
// Restore) so that inserting a platform reports one add, not a change of
// every later element. Values that are Equal produce nothing. Before and
// After of each Change are deep copies.
func Diff(before, after any) []Change {
	panic("hbconfig.Diff: not implemented")
}

// UnifiedDiff returns a unified diff (3 lines of context, "--- before" and
// "+++ after" headers, @@ hunk headers) of before and after written with
// MarshalIndent and 2-space indentation. It returns "" when they are
// Equal. Callers pass redacted values; UnifiedDiff does not redact.
func UnifiedDiff(before, after any) string {
	panic("hbconfig.UnifiedDiff: not implemented")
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
