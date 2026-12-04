package configcheck

import (
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/swiftj/homebridge-mcp/internal/hbconfig"
)

// maxProblems caps Errors and Warnings each.
const maxProblems = 200

var (
	usernameRE = regexp.MustCompile(`^[0-9A-Fa-f]{2}(:[0-9A-Fa-f]{2}){5}$`)
	pinRE      = regexp.MustCompile(`^\d{3}-\d{2}-\d{3}$`)
	identRE    = regexp.MustCompile(`^[A-Za-z_$][A-Za-z0-9_$]*$`)
)

// uiPlatform is the platform block the Homebridge UI keeps its own settings in.
const uiPlatform = "config"

// pluginInfo is a Plugin prepared for matching and schema checks.
type pluginInfo struct {
	name     string
	alias    string // Alias, or the schema's pluginAlias
	typ      string // Type, or the schema's pluginType
	singular bool
	// schema is nil when the plugin has none (or it is malformed).
	schema *schemaNode
	// bad is why the schema cannot be used, "" when it can (or is absent).
	bad string
}

func preparePlugins(plugins []Plugin) []*pluginInfo {
	out := make([]*pluginInfo, 0, len(plugins))
	for _, p := range plugins {
		pi := &pluginInfo{name: p.Name, alias: p.Alias, typ: p.Type}
		raw := strings.TrimSpace(string(p.Schema))
		if raw != "" && raw != "null" {
			pi.loadSchema([]byte(raw))
		}
		out = append(out, pi)
	}
	return out
}

func (pi *pluginInfo) loadSchema(raw []byte) {
	doc, err := hbconfig.Parse(raw)
	if err != nil {
		pi.bad = "it is not valid JSON"
		return
	}
	obj, ok := doc.(*hbconfig.Object)
	if !ok {
		pi.bad = "it is not a JSON object"
		return
	}
	if pi.alias == "" {
		if a, ok := obj.Get("pluginAlias"); ok {
			if s, ok := a.(string); ok {
				pi.alias = s
			}
		}
	}
	if pi.typ == "" {
		if t, ok := obj.Get("pluginType"); ok {
			if s, ok := t.(string); ok {
				pi.typ = s
			}
		}
	}
	if sg, ok := obj.Get("singular"); ok {
		if b, ok := sg.(bool); ok {
			pi.singular = b
		}
	}
	sch, ok := obj.Get("schema")
	if !ok {
		return // no schema: structure checks only
	}
	node, err := compileSchema(sch)
	if err != nil {
		pi.bad = err.Error()
		return
	}
	pi.schema = node
}

// bridgeRef is a bridge seen so far, for the uniqueness checks.
type bridgeRef struct {
	name     string // label of the bridge, such as "bridge" or "platforms[1]._bridge"
	username string // normalised: lower case, no colons; "" when absent or malformed
	port     int    // 0 when absent or invalid
}

type validator struct {
	res       Result
	env       Env
	plugins   []*pluginInfo
	reserved  map[int]bool
	disabled  map[string]bool
	bridges   []bridgeRef
	singular  map[string]int // blocks seen per singular plugin
	unchecked map[string]bool
}

func (v *validator) add(sev Severity, path, rule, msg string) {
	p := Problem{Path: path, Rule: rule, Message: msg, Severity: sev}
	if sev == SeverityError {
		if len(v.res.Errors) < maxProblems {
			v.res.Errors = append(v.res.Errors, p)
		}
		return
	}
	if len(v.res.Warnings) < maxProblems {
		v.res.Warnings = append(v.res.Warnings, p)
	}
}

func (v *validator) errorf(path, rule, format string, args ...any) {
	v.add(SeverityError, path, rule, fmt.Sprintf(format, args...))
}

func (v *validator) warnf(path, rule, format string, args ...any) {
	v.add(SeverityWarning, path, rule, fmt.Sprintf(format, args...))
}

func (v *validator) run(cfg any) {
	root, ok := cfg.(*hbconfig.Object)
	if !ok || root == nil {
		v.errorf("", RuleStructure, "config must be a JSON object")
		return
	}
	// disabledPlugins is needed by every block, wherever it stands.
	if dp, ok := root.Get("disabledPlugins"); ok {
		if arr, ok := dp.([]any); ok {
			for _, e := range arr {
				if s, ok := e.(string); ok {
					v.disabled[s] = true
				}
			}
		}
	}
	_, hasBridge := root.Get("bridge")
	if !hasBridge {
		v.errorf("bridge", RuleStructure, "bridge is required")
	}
	for i, m := range root.Members {
		if !isLast(root, i) {
			continue
		}
		switch m.Key {
		case "bridge":
			v.mainBridge(m.Value)
		case "platforms":
			v.blocks("platforms", "platform", m.Value)
		case "accessories":
			v.blocks("accessories", "accessory", m.Value)
		case "disabledPlugins":
			v.disabledList(m.Value)
		}
	}
}

func (v *validator) disabledList(val any) {
	arr, ok := val.([]any)
	if !ok {
		v.errorf("disabledPlugins", RuleStructure, "disabledPlugins must be an array of plugin names")
		return
	}
	for i, e := range arr {
		if _, ok := e.(string); !ok {
			p := indexPath("disabledPlugins", i)
			v.errorf(p, RuleStructure, "%s must be a string", p)
		}
	}
}

func (v *validator) mainBridge(val any) {
	obj, ok := val.(*hbconfig.Object)
	if !ok {
		v.errorf("bridge", RuleStructure, "bridge must be an object")
		return
	}
	ref := bridgeRef{name: "bridge"}
	if n, ok := obj.Get("name"); !ok {
		v.errorf("bridge.name", RuleBridge, "bridge.name is required")
	} else if _, ok := n.(string); !ok {
		v.errorf("bridge.name", RuleBridge, "bridge.name must be a string")
	}
	for i, m := range obj.Members {
		if !isLast(obj, i) {
			continue
		}
		switch m.Key {
		case "username":
			ref.username = v.checkUsername("bridge.username", m.Value, RuleBridge)
		case "port":
			ref.port = v.checkPort("bridge.port", m.Value, RuleBridge)
		case "pin":
			v.checkPin("bridge.pin", m.Value, RuleBridge)
		}
	}
	for _, k := range []string{"username", "port", "pin"} {
		if _, ok := obj.Get(k); !ok {
			v.errorf("bridge."+k, RuleBridge, "bridge.%s is required", k)
		}
	}
	v.addBridge(ref, "bridge")
}

// checkUsername checks a bridge username and returns it normalised, or ""
// when it is malformed.
func (v *validator) checkUsername(path string, val any, rule string) string {
	s, ok := val.(string)
	if !ok {
		v.errorf(path, rule, "%s must be a string like 0E:12:34:56:78:9A", path)
		return ""
	}
	if !usernameRE.MatchString(s) {
		v.errorf(path, rule, "%s must be six hex pairs separated by colons, like 0E:12:34:56:78:9A", path)
		return ""
	}
	return strings.ToLower(strings.ReplaceAll(s, ":", ""))
}

// checkPort checks a bridge port and returns it, or 0 when it is not a
// usable port.
func (v *validator) checkPort(path string, val any, rule string) int {
	num, ok := val.(json.Number)
	r, okr := ratOf(num)
	if !ok || !okr || !r.IsInt() {
		v.errorf(path, rule, "%s must be an integer", path)
		return 0
	}
	if !r.Num().IsInt64() || r.Num().Int64() < 1025 || r.Num().Int64() > 65535 {
		v.errorf(path, RulePortRange, "%s must be between 1025 and 65535", path)
		return 0
	}
	port := int(r.Num().Int64())
	if v.reserved[port] {
		v.errorf(path, RuleUniquePort, "%s %d is reserved for another service on this host", path, port)
		return 0
	}
	return port
}

func (v *validator) checkPin(path string, val any, rule string) {
	s, ok := val.(string)
	if !ok || !pinRE.MatchString(s) {
		v.errorf(path, rule, "%s must be a string like 031-45-154", path)
	}
}

// addBridge records a bridge and reports a username or port an earlier
// bridge already uses.
func (v *validator) addBridge(ref bridgeRef, base string) {
	for _, b := range v.bridges {
		if ref.username != "" && b.username == ref.username {
			p := base + ".username"
			v.errorf(p, RuleUniqueUsername, "%s is already used by %s", p, b.name)
			ref.username = ""
		}
		if ref.port != 0 && b.port == ref.port {
			p := base + ".port"
			v.errorf(p, RuleUniquePort, "%s %d is already used by %s", p, ref.port, b.name)
			ref.port = 0
		}
	}
	v.bridges = append(v.bridges, ref)
}

func (v *validator) childBridge(path string, val any) {
	obj, ok := val.(*hbconfig.Object)
	if !ok {
		v.errorf(path, RuleChildBridge, "%s must be an object", path)
		return
	}
	ref := bridgeRef{name: path}
	if _, ok := obj.Get("username"); !ok {
		v.errorf(path+".username", RuleChildBridge, "%s.username is required", path)
	}
	for i, m := range obj.Members {
		if !isLast(obj, i) {
			continue
		}
		p := keyPath(path, m.Key)
		switch m.Key {
		case "username":
			ref.username = v.checkUsername(p, m.Value, RuleChildBridge)
		case "port":
			ref.port = v.checkPort(p, m.Value, RuleChildBridge)
		case "pin":
			v.checkPin(p, m.Value, RuleChildBridge)
		case "name":
			if _, ok := m.Value.(string); !ok {
				v.errorf(p, RuleChildBridge, "%s must be a string", p)
			}
		}
	}
	v.addBridge(ref, path)
}

// blocks checks the platforms or accessories array.
func (v *validator) blocks(key, kind string, val any) {
	arr, ok := val.([]any)
	if !ok {
		v.errorf(key, RuleStructure, "%s must be an array", key)
		return
	}
	for i, e := range arr {
		v.block(indexPath(key, i), kind, e)
	}
}

func (v *validator) block(path, kind string, val any) {
	obj, ok := val.(*hbconfig.Object)
	if !ok {
		v.errorf(path, RuleStructure, "%s must be an object", path)
		return
	}
	kindPath := path + "." + kind
	var ref string
	if kv, ok := obj.Get(kind); !ok {
		v.errorf(kindPath, RuleStructure, "%s is required", kindPath)
	} else if s, ok := kv.(string); !ok || strings.TrimSpace(s) == "" {
		v.errorf(kindPath, RuleStructure, "%s must be a non-empty string", kindPath)
	} else {
		ref = s
	}

	var schema *schemaNode
	if ref != "" {
		schema = v.reference(path, kindPath, kind, ref)
	}

	hook := func(p, key string, val any) bool {
		if key == "_bridge" {
			v.childBridge(p, val)
			return true
		}
		return false
	}
	if schema != nil {
		validateBlock(path, obj, schema, hook, func(p, msg string) {
			v.add(SeverityError, p, RuleSchema, msg)
		})
		return
	}
	for i, m := range obj.Members {
		if isLast(obj, i) {
			hook(keyPath(path, m.Key), m.Key, m.Value)
		}
	}
}

// reference resolves a block's plugin, reports what concerns the block as
// a whole, and returns the schema to check it against (nil for none).
func (v *validator) reference(path, kindPath, kind, ref string) *schemaNode {
	if kind == "platform" && strings.EqualFold(ref, uiPlatform) {
		return nil
	}
	if v.env.Plugins == nil {
		// Plugins unknown: only the "<name>.<alias>" form names a plugin.
		for _, name := range sortedKeys(v.disabled) {
			if strings.HasPrefix(ref, name+".") {
				v.warnf(path, RuleDisabledPlugin, "%s belongs to %s, which is disabled", path, name)
				break
			}
		}
		return nil
	}
	pi, alias := v.match(kind, ref)
	if pi == nil {
		v.errorf(kindPath, RuleUnknownPlugin, "%s %s names no installed %s plugin", kindPath, strconv.Quote(ref), kind)
		return nil
	}
	if v.disabled[pi.name] {
		v.warnf(path, RuleDisabledPlugin, "%s belongs to %s, which is disabled", path, pi.name)
	}
	// The schema describes the plugin's own alias; a block naming another
	// alias of the same plugin is not checked against it.
	sameAlias := pi.alias == "" || strings.EqualFold(alias, pi.alias)
	if pi.singular && sameAlias {
		v.singular[pi.name]++
		if v.singular[pi.name] > 1 {
			v.errorf(path, RuleSchema, "%s is another block of %s, which allows only one", path, pi.name)
		}
	}
	switch {
	case pi.bad != "":
		v.warnf(path, RuleSchema, "the config schema of %s cannot be used (%s), so %s was not checked against it", pi.name, pi.bad, path)
		v.unchecked[pi.name] = true
		return nil
	case pi.schema == nil || !sameAlias:
		v.unchecked[pi.name] = true
		return nil
	}
	return pi.schema
}

// match finds the plugin a block names, and the alias part of the name.
func (v *validator) match(kind, ref string) (*pluginInfo, string) {
	for _, pi := range v.plugins {
		if pi.alias != "" && strings.EqualFold(pi.alias, ref) && (pi.typ == "" || pi.typ == kind) {
			return pi, ref
		}
	}
	for _, pi := range v.plugins {
		if pi.name != "" && strings.HasPrefix(ref, pi.name+".") && len(ref) > len(pi.name)+1 {
			return pi, ref[len(pi.name)+1:]
		}
	}
	return nil, ""
}

func sortedKeys(m map[string]bool) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// keyPath appends an object key to path in hbconfig.Change path syntax.
func keyPath(path, key string) string {
	if identRE.MatchString(key) {
		if path == "" {
			return key
		}
		return path + "." + key
	}
	b, err := hbconfig.MarshalCompact(key)
	if err != nil {
		b = []byte(strconv.Quote(key))
	}
	return path + "[" + string(b) + "]"
}

// indexPath appends an array index to path.
func indexPath(path string, i int) string {
	return path + "[" + strconv.Itoa(i) + "]"
}

// label is path as messages show it.
func label(path string) string {
	if path == "" {
		return "config"
	}
	return path
}
