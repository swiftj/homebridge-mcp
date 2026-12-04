package hbconfig

import (
	"regexp"
	"strings"

	"github.com/swiftj/homebridge-mcp/internal/hblog"
	"github.com/swiftj/homebridge-mcp/internal/redact"
)

// Marker replaces every redacted value. A config that comes back with Marker
// in place of a value means "keep the current value".
const Marker = redact.Marker

// pairingKeys are HomeKit and Matter pairing fields, compared after
// normalising (lower case, letters and digits only). Several are secret
// under redact.IsSecretKey already; the rest (setupID, setupURI, qrCode,
// manualPairingCode, discriminator) are listed here because together they
// let anyone pair with the bridge.
var pairingKeys = map[string]bool{
	"pin":               true,
	"pincode":           true,
	"passcode":          true,
	"setupcode":         true,
	"setupid":           true,
	"setupuri":          true,
	"qrcode":            true,
	"manualpairingcode": true,
	"pairingcode":       true,
	"matterpin":         true,
	"mattersetupuri":    true,
	"discriminator":     true,
}

// notSecretKeys are config keys that redact.IsSecretKey takes for secrets
// but that are known Homebridge UI settings holding nothing secret.
var notSecretKeys = map[string]bool{
	"sessionTimeout":                true, // ui setting, seconds
	"sessionTimeoutInactivityBased": true, // ui setting, boolean
}

// urlCredentials matches a URL with a password in its user info, such as
// mqtt://user:secret@host.
var urlCredentials = regexp.MustCompile(`[A-Za-z][A-Za-z0-9+.-]*://[^\s/@:]*:[^\s/@]+@`)

// IsSecretKey reports whether the value of a config key is redacted: keys
// redact.IsSecretKey calls secret (passwords, tokens, API keys, client
// secrets, private keys, credentials, the bridge pin, ...) and HomeKit and
// Matter pairing fields, except the few Homebridge UI settings in
// notSecretKeys.
func IsSecretKey(key string) bool {
	if notSecretKeys[key] {
		return false
	}
	return redact.IsSecretKey(key) || pairingKeys[normaliseKey(key)]
}

func normaliseKey(key string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(key) {
		if ('a' <= r && r <= 'z') || ('0' <= r && r <= '9') {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// Redact returns a deep copy of v with secrets replaced by Marker. v is left
// unchanged. The rule:
//
//   - A member whose key IsSecretKey has its value replaced whole by Marker,
//     whatever its type. An object or array under such a key ("credentials":
//     {...}) is replaced as a unit, not searched, because the fields inside a
//     secret often have innocent names (a JSON Web Key's "d", say).
//   - Values with nothing to hide stay as they are, even under a secret key:
//     null, booleans, the empty string, empty objects and arrays, and Marker
//     itself. This shows the model that, for example, no password is set.
//   - Any other string, wherever it is, is replaced whole by Marker when it
//     carries a credential inline: a URL with a password
//     (mqtt://user:pass@host), a Bearer or Basic credential, a JWT, a
//     well-known API key format, or a secret-named key=value pair. The whole
//     string is replaced, never a part of it, so a write that sends it back
//     can restore the stored value exactly.
//
// Redaction never adds, removes or reorders members, so a redacted config
// lines up member by member with the stored one.
func Redact(v any) any {
	switch t := v.(type) {
	case *Object:
		if t == nil {
			return t
		}
		out := &Object{Members: make([]Member, len(t.Members))}
		for i, m := range t.Members {
			val := m.Value
			if IsSecretKey(m.Key) {
				if hasContent(val) {
					val = Marker
				} else {
					val = Clone(val)
				}
			} else {
				val = Redact(val)
			}
			out.Members[i] = Member{Key: m.Key, Value: val}
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, e := range t {
			out[i] = Redact(e)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, e := range t {
			switch {
			case !IsSecretKey(k):
				out[k] = Redact(e)
			case hasContent(e):
				out[k] = Marker
			default:
				out[k] = Clone(e)
			}
		}
		return out
	case string:
		if HasInlineSecret(t) {
			return Marker
		}
		return t
	}
	return v
}

// hasContent reports whether v could hide anything.
func hasContent(v any) bool {
	switch t := v.(type) {
	case nil, bool:
		return false
	case string:
		return t != "" && t != Marker
	case []any:
		return len(t) > 0
	case *Object:
		return t.Len() > 0
	case map[string]any:
		return len(t) > 0
	}
	return true
}

// HasInlineSecret reports whether s carries a credential inside free text:
// a URL with a password, or anything hblog.MaskSecrets would mask.
func HasInlineSecret(s string) bool {
	if s == "" || s == Marker {
		return false
	}
	return urlCredentials.MatchString(s) || hblog.MaskSecrets(s) != s
}
