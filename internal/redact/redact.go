// Package redact removes secrets from values before they are stored or shown,
// such as the arguments of a tool call written to the audit log.
//
// A value is secret when the name of the map key that holds it is secret (see
// IsSecretKey). Secret values are replaced by Marker. Every other string is
// passed through hblog.MaskSecrets, so a secret written inline ("token=abc")
// is masked too. Functions here never change their input; they return copies.
package redact

import (
	"encoding/json"
	"regexp"
	"strings"
	"unicode"

	"github.com/swiftj/homebridge-mcp/internal/hblog"
)

// Marker replaces a redacted value. It is the same placeholder the config
// tools and log masking use, so a client sees one placeholder everywhere.
const Marker = hblog.Redacted

// secretFragments mark a key as secret wherever they appear in its
// normalised form (lower case, separators removed).
var secretFragments = []string{
	"password", "passwd", "passphrase", "passcode",
	"secret", "token", "apikey", "credential", "cookie",
	"session", "signature", "private", "authorization", "authorisation",
	"oauth", "setupcode", "pincode",
}

// keySuffixes are run-together names (no separator or case change before
// "key") that still name a secret key.
var keySuffixes = []string{
	"accesskey", "secretkey", "signingkey", "encryptionkey", "masterkey",
	"clientkey", "authkey", "hmackey", "sharedkey",
}

// tokenCount matches normalised keys that count tokens rather than hold one,
// such as maxTokens or outputTokens.
var tokenCount = regexp.MustCompile(`^(?:max|min|context|input|output|total)\w*tokens?$`)

// IsSecretKey reports whether a value stored under the key name is secret.
//
// The name is split into words at '_', '-', '.', spaces and case changes
// ("clientSecret" is client+secret, "APIKey" is api+key), and is also
// normalised to lower case with those separators removed. It is secret when:
//
//   - the normalised name contains password, passwd, passphrase, passcode,
//     secret, token, apikey, credential, cookie, session, signature, private,
//     authorization, oauth, setupcode or pincode, unless it is a token count
//     such as maxTokens; or
//   - its last word is "key" ("key", "accessKey", "private_key", "X-Api-Key"),
//     or the normalised name ends in a well-known run-together key name such
//     as "accesskey" or "secretkey". Words that merely end in the letters
//     "key" ("monkey", "turkey") and names where key is not the last word
//     ("keyboard", "keyName", "keyId") are not secret; or
//   - a word is "auth" or starts with "auth" ("authHeader", "basicAuth"),
//     except author, authors and authored; or
//   - a word is "pin" ("pin", "bridge_pin"), but not words that only contain
//     those letters ("spinner", "mapping", "pinned").
func IsSecretKey(name string) bool {
	words := splitWords(name)
	if len(words) == 0 {
		return false
	}
	norm := strings.Join(words, "")
	for _, f := range secretFragments {
		if strings.Contains(norm, f) {
			if f == "token" && tokenCount.MatchString(norm) {
				continue
			}
			return true
		}
	}
	if words[len(words)-1] == "key" {
		return true
	}
	for _, s := range keySuffixes {
		if strings.HasSuffix(norm, s) {
			return true
		}
	}
	for _, w := range words {
		switch {
		case w == "pin":
			return true
		case strings.HasPrefix(w, "auth") && w != "author" && w != "authors" && w != "authored":
			return true
		}
	}
	return false
}

// splitWords splits a key name into lower-case words at separators and case
// changes: "clientSecret" → [client secret], "APIKey" → [api key],
// "bridge_pin" → [bridge pin].
func splitWords(name string) []string {
	var words []string
	var cur []rune
	flush := func() {
		if len(cur) > 0 {
			words = append(words, strings.ToLower(string(cur)))
			cur = cur[:0]
		}
	}
	rs := []rune(name)
	for i, r := range rs {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) {
			flush()
			continue
		}
		if unicode.IsUpper(r) && len(cur) > 0 {
			prev := rs[i-1]
			nextLower := i+1 < len(rs) && unicode.IsLower(rs[i+1])
			if unicode.IsLower(prev) || unicode.IsDigit(prev) || (unicode.IsUpper(prev) && nextLower) {
				flush()
			}
		}
		cur = append(cur, r)
	}
	flush()
	return words
}

// Args returns a deep copy of args with secrets redacted, as described in the
// package comment. A nil map gives nil.
func Args(args map[string]any) map[string]any {
	if args == nil {
		return nil
	}
	return redactMap(args)
}

// Value returns a deep copy of v with secrets redacted. Maps with string keys
// ([]any, map[string]any and typed ones such as map[string]string or structs,
// which are converted through their JSON form) are walked recursively; a
// value under a secret key becomes Marker, except booleans and nulls, which
// cannot hold a secret. Strings are masked with hblog.MaskSecrets. A value
// that cannot be represented as JSON becomes Marker.
func Value(v any) any {
	switch t := v.(type) {
	case nil, bool, float64, float32, int, int8, int16, int32, int64,
		uint, uint8, uint16, uint32, uint64, json.Number:
		return t
	case string:
		return hblog.MaskSecrets(t)
	case map[string]any:
		return redactMap(t)
	case []any:
		out := make([]any, len(t))
		for i, e := range t {
			out[i] = Value(e)
		}
		return out
	}
	// Any other type (typed maps and slices, structs, pointers,
	// json.RawMessage) is converted to its generic JSON form first, which
	// is also what the audit log stores.
	b, err := json.Marshal(v)
	if err != nil {
		return Marker
	}
	var generic any
	if err := json.Unmarshal(b, &generic); err != nil {
		return Marker
	}
	return Value(generic)
}

func redactMap(m map[string]any) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		if IsSecretKey(k) {
			switch v.(type) {
			case nil, bool:
				out[k] = v
			default:
				out[k] = Marker
			}
			continue
		}
		out[k] = Value(v)
	}
	return out
}
