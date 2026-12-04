// Package hblog holds pure text helpers for the Homebridge log and other free
// text that comes from Homebridge: stripping terminal escape codes, masking
// credential-shaped text, splitting a log tail into lines, and parsing log
// lines into timestamped, levelled entries.
//
// It is a port of the log handling in the homebridge-ai-kit reference server
// (src/mcp/log-parse.ts, and redactText and stripAnsi from its ai-core
// package). Nothing here does I/O.
package hblog

import (
	"regexp"
	"strings"
)

// Redacted replaces a masked secret. It is the same sentinel the config tools
// use, so a client sees one placeholder everywhere.
const Redacted = "__REDACTED__"

// ansiPattern matches ANSI CSI escape sequences: colours (ESC[31m) and cursor
// or erase codes (ESC[2K, ESC[1G).
var ansiPattern = regexp.MustCompile(`\x1b\[[0-?]*[ -/]*[@-~]`)

// StripANSI returns s without ANSI CSI escape sequences.
func StripANSI(s string) string {
	return ansiPattern.ReplaceAllString(s, "")
}

// Lines splits a log tail into lines. Both "\n" and "\r\n" line endings are
// accepted. A trailing empty line (from a final newline) is dropped, and when
// truncated is true the first line is dropped too, because a read that starts
// mid-file begins with the tail end of an earlier line. Lines are returned as
// they are, ANSI codes included, so ParseLines can still read their colours.
func Lines(text string, truncated bool) []string {
	lines := strings.Split(text, "\n")
	for i, l := range lines {
		lines[i] = strings.TrimSuffix(l, "\r")
	}
	if lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	if truncated && len(lines) > 0 {
		lines = lines[1:]
	}
	return lines
}

// secretKey is the part of a key name that marks its value as a secret.
const secretKey = `[\w.-]*(?:password|passwd|passphrase|secret|token|api[-_]?key|private[-_]?key|credential)[\w-]*`

// secretValue is an unquoted secret value: up to whitespace, a quote, or a
// separator that ends a value in JSON, query strings and key=value lists.
const secretValue = `[^\s"',;}&]+`

// secretPair matches key: value, key=value and "key": "value" pairs whose key
// names a secret. The reference uses a backreference so an opening quote must
// be closed by the same quote; RE2 has none, so each quoting is spelled out:
// key groups 1 (double-quoted), 2 (single-quoted), 3 (bare); separator group 4;
// value groups 5 (double-quoted), 6 (single-quoted), 7 (bare). Alternatives
// are tried in the same order the reference's optional quote is, so matches
// are the same.
var secretPair = regexp.MustCompile(`(?i)(?:"(` + secretKey + `)"|'(` + secretKey + `)'|(` + secretKey + `))` +
	`(\s*[:=]\s*)` +
	`(?:"(` + secretValue + `)"|'(` + secretValue + `)'|(` + secretValue + `))`)

// notSecretKey matches keys that look secret but hold token counts, such as
// maxOutputTokens or contextTokens.
var notSecretKey = regexp.MustCompile(`(?i)(?:max|min|context|input|output|total)\w*tokens$`)

// authHeader matches Authorization header values; only the credential is masked.
var authHeader = regexp.MustCompile(`\b(Bearer|Basic)\s+[A-Za-z0-9._~+/=-]{8,}`)

// secretShapes are well-known credential shapes that can appear anywhere in
// free text; each whole match is masked.
var secretShapes = []*regexp.Regexp{
	regexp.MustCompile(`\bsk-[A-Za-z0-9_-]{16,}`),                                      // OpenAI / Anthropic style keys
	regexp.MustCompile(`\bhbg_[A-Za-z0-9_-]{8,}`),                                      // Homebridge Glass UI API tokens
	regexp.MustCompile(`\bAIza[0-9A-Za-z_-]{30,}`),                                     // Google API keys
	regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}`), // JWTs
}

// MaskSecrets is best-effort masking of credential-shaped text in free text
// such as log lines or error messages. Values of secret-named keys (password,
// token, apiKey, clientSecret, ...) become Redacted with the key, separator
// and quotes kept; keys that count tokens (maxOutputTokens) are left alone.
// Bearer and Basic credentials, sk-..., hbg_..., AIza... keys and JWTs are
// masked wherever they appear.
func MaskSecrets(s string) string {
	s = maskPairs(s)
	s = authHeader.ReplaceAllString(s, "${1} "+Redacted)
	for _, re := range secretShapes {
		s = re.ReplaceAllLiteralString(s, Redacted)
	}
	return s
}

// maskPairs replaces the value of every secretPair match whose key is not a
// token count.
func maskPairs(s string) string {
	matches := secretPair.FindAllStringSubmatchIndex(s, -1)
	if matches == nil {
		return s
	}
	var b strings.Builder
	last := 0
	for _, m := range matches {
		key := firstGroup(s, m, 1, 3)
		if notSecretKey.MatchString(key) {
			continue
		}
		for g := 5; g <= 7; g++ {
			if start := m[2*g]; start >= 0 {
				b.WriteString(s[last:start])
				b.WriteString(Redacted)
				last = m[2*g+1]
				break
			}
		}
	}
	b.WriteString(s[last:])
	return b.String()
}

// firstGroup returns the text of the first participating group among
// groups from..to of a submatch index slice.
func firstGroup(s string, m []int, from, to int) string {
	for g := from; g <= to; g++ {
		if m[2*g] >= 0 {
			return s[m[2*g]:m[2*g+1]]
		}
	}
	return ""
}
