// Package configcheck validates a Homebridge config.json before it is
// written (docs/services.md, Config validation): structure, each plugin
// block against its plugin's config schema, uniqueness of bridge usernames
// and ports, and references to installed plugins.
//
// It is pure: everything it needs about the host (installed plugins, their
// schemas, ports in use) comes in through Env, so it is tested without
// Homebridge.
package configcheck

import (
	"encoding/json"
	"sort"
)

// Severity of a Problem.
type Severity string

// Severities. An error refuses the write; a warning is reported and the
// write proceeds.
const (
	SeverityError   Severity = "error"
	SeverityWarning Severity = "warning"
)

// Problem is one finding.
type Problem struct {
	// Path in the config, in hbconfig.Change path syntax
	// ("platforms[2].username", "bridge.port", "" for the root).
	Path string `json:"path"`
	// Rule is a stable machine-readable name, one of the Rule* constants.
	Rule     string   `json:"rule"`
	Message  string   `json:"message"`
	Severity Severity `json:"-"`
}

// Rules.
const (
	RuleStructure      = "structure"       // not an object, missing or mistyped required parts
	RuleBridge         = "bridge"          // bridge name, username, port or pin missing or malformed
	RuleSchema         = "schema"          // a block fails its plugin's config schema
	RuleUniqueUsername = "unique-username" // two bridges share a username
	RuleUniquePort     = "unique-port"     // two bridges share a port, or one uses a reserved port
	RulePortRange      = "port-range"      // a port outside 1025-65535
	RuleUnknownPlugin  = "unknown-plugin"  // a block names no installed plugin
	RuleChildBridge    = "child-bridge"    // an incomplete or malformed _bridge
	RuleDisabledPlugin = "disabled-plugin" // a block of a plugin listed in disabledPlugins (warning)
)

// Plugin is what validation needs to know about one installed plugin.
type Plugin struct {
	// Name is the npm package name, such as "homebridge-hue" or
	// "@scope/homebridge-x".
	Name string
	// Alias is the platform or accessory name the plugin registers
	// (config.schema.json's pluginAlias, or the Homebridge UI's alias
	// route). Empty when unknown: blocks can then match the plugin only in
	// the "<Name>.<alias>" form.
	Alias string
	// Type is "platform" or "accessory", or empty when unknown.
	Type string
	// Schema is the plugin's config.schema.json as the Homebridge UI serves
	// it ({pluginAlias, pluginType, singular?, schema: {...}, layout?}), or
	// nil when the plugin has none.
	Schema json.RawMessage
}

// Env is the host state validation checks against.
type Env struct {
	// Plugins installed. When nil, plugin references and schemas are not
	// checked at all and Result.Unchecked says so with the entry "*".
	Plugins []Plugin
	// ReservedPorts are ports bridges must not use: the Homebridge UI's
	// own port and this server's HTTP port, for example.
	ReservedPorts []int
}

// Result of a validation.
type Result struct {
	Valid    bool      `json:"valid"` // no errors (warnings allowed)
	Errors   []Problem `json:"errors"`
	Warnings []Problem `json:"warnings"`
	// Unchecked lists plugins (npm names) with blocks in the config but no
	// config schema, so their blocks were checked for structure only.
	Unchecked []string `json:"unchecked"`
}

// Validate checks cfg, a config in the value model of hbconfig.Parse
// (*hbconfig.Object at the top). It never fails: problems are findings.
// Errors, Warnings and Unchecked are never nil, so they encode as [].
//
// Checks (docs/services.md, Config validation):
//
//   - Structure: cfg is an object; bridge is an object with name (string),
//     username (AA:BB:CC:DD:EE:FF, hex), port (integer) and pin
//     (DDD-DD-DDD); platforms and accessories, when present, are arrays of
//     objects each with a non-empty string platform or accessory.
//   - Schemas: each block of a plugin with a schema is checked against
//     schema.schema with the subset of JSON Schema Homebridge plugins use:
//     type (incl. arrays of types and "integer"), properties, required as
//     an array (draft 4+) or as `required: true` on a property (Homebridge's
//     older form), enum, oneOf/anyOf (a value must match at least one),
//     minimum/maximum, exclusiveMinimum/exclusiveMaximum (number form),
//     minLength/maxLength, pattern (Go regexp; a pattern Go cannot compile
//     is skipped), format "email"/"uri"/"hostname"/"ipv4" loosely, items
//     (one schema), minItems/maxItems, uniqueItems,
//     additionalProperties: false. Unknown keywords are ignored. The keys
//     "platform", "accessory", "name" and "_bridge" are always allowed.
//     Schema problems are errors; a schema that cannot be parsed is a
//     warning on the block and the block is treated as unchecked.
//     Details: the boolean (draft 4) form of exclusiveMinimum/Maximum is
//     honoured too; the tuple form of items is not checked; format is not
//     checked on empty strings; a schema document with no "schema" member
//     counts as no schema. A block that names its plugin as
//     "<Name>.<alias>" with an alias other than the schema's pluginAlias is
//     not checked against that schema (it counts as unchecked).
//   - A plugin whose schema says singular: true with more than one block
//     is an error.
//   - Uniqueness: the main bridge and every _bridge share no username
//     (compared ignoring case and colons) and no port; no bridge port is in
//     ReservedPorts; ports are integers 1025-65535. _bridge.port may be
//     absent (Homebridge picks one).
//   - Child bridges: _bridge must be an object with username in the
//     AA:BB:CC:DD:EE:FF form; name, port, pin when present are well typed.
//   - References: a block's platform or accessory value matches an
//     installed plugin's Alias (case-insensitive), or is "<Name>.<alias>"
//     with Name installed. The platform "config" belongs to the Homebridge
//     UI itself and always matches. No match is an error.
//   - A block of a plugin listed in disabledPlugins is a warning. When
//     Env.Plugins is nil only the "<Name>.<alias>" form can be attributed.
//
// Problems are reported in document order, at most 200 errors and 200
// warnings. Within a block, problems of the block as a whole (structure,
// reference, disabled, singular) come first, then missing required
// properties, then its members in order.
func Validate(cfg any, env Env) Result {
	v := &validator{
		res:       Result{Errors: []Problem{}, Warnings: []Problem{}, Unchecked: []string{}},
		env:       env,
		reserved:  map[int]bool{},
		disabled:  map[string]bool{},
		singular:  map[string]int{},
		unchecked: map[string]bool{},
	}
	for _, p := range env.ReservedPorts {
		v.reserved[p] = true
	}
	if env.Plugins != nil {
		v.plugins = preparePlugins(env.Plugins)
	}
	v.run(cfg)
	if env.Plugins == nil {
		v.res.Unchecked = []string{"*"}
	} else {
		for name := range v.unchecked {
			v.res.Unchecked = append(v.res.Unchecked, name)
		}
		sort.Strings(v.res.Unchecked)
	}
	v.res.Valid = len(v.res.Errors) == 0
	return v.res
}
