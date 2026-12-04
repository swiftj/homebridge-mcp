// Package notify holds notification channels and alert rules
// (docs/services.md, Watchdog and notifications) and sends messages.
//
// Two parts:
//
//   - The store: <data-dir>/notifications.json, {"version": 1, "channels":
//     {...}, "rules": {...}}, mode 0600, written with fsutil's atomic write
//     after every change, its directory created 0700 when missing. The
//     store keeps the file in memory and is safe for concurrent use. Rules
//     never stored keep their defaults (DefaultRules); a stored rule is
//     merged over its default, so a new field gets its default.
//   - Sending: Sender.Send delivers one Message to one Channel over HTTPS
//     (ntfy, pushover, telegram, webhook) or SMTP (email).
//
// Channel secrets are stored in the file in plain text (it is readable by
// the server user only) and never returned by Redacted; a settings value of
// "__REDACTED__" given to SetChannel keeps the stored secret.
package notify

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"sync"
	"time"
)

// Channel types; one channel of each type at most, named by its type.
const (
	TypeNtfy     = "ntfy"
	TypePushover = "pushover"
	TypeTelegram = "telegram"
	TypeWebhook  = "webhook"
	TypeEmail    = "email"
)

// Types lists the channel types in display order.
var Types = []string{TypeWebhook, TypeNtfy, TypePushover, TypeTelegram, TypeEmail}

// Redacted is the placeholder for a secret.
const Redacted = "__REDACTED__"

// Channel is one notification channel.
//
// Settings per type (all strings; unknown keys are refused):
//
//   - ntfy: "url" (required, https, the topic URL such as
//     https://ntfy.sh/my-topic), "token" (optional, secret; sent as
//     "Authorization: Bearer").
//   - pushover: "appToken" and "userKey" (required, secrets; 30
//     characters [A-Za-z0-9]). Posted to https://api.pushover.net/1/messages.json.
//   - telegram: "botToken" (required, secret, "<digits>:<35+ chars
//     [A-Za-z0-9_-]>"), "chatId" (required, an integer, may be negative,
//     or "@channelname"). Posted to https://api.telegram.org/bot<token>/sendMessage.
//   - webhook: "url" (required, https, or http to a loopback address),
//     "secretHeader" (optional, "Name: value"; the value is secret; the
//     name a valid header token not in the hop-by-hop or Host/Content-*
//     set).
//   - email: "host" (required), "port" (required, 1-65535), "username"
//     and "password" (optional together; password secret), "from"
//     (required, an address), "to" (required, comma-separated addresses,
//     at most 10), "tls" ("starttls" (default) or "tls"). Plain SMTP is
//     never used: STARTTLS must succeed, and the server certificate is
//     verified.
//
// URLs: no user info, no fragment, at most 2048 bytes; https only except
// webhook to loopback. Every value at most 2048 bytes, no control
// characters.
type Channel struct {
	Type     string            `json:"type"`
	Enabled  bool              `json:"enabled"`
	Settings map[string]string `json:"settings"`
	// Updated is when the channel was last set.
	Updated time.Time `json:"updated"`
}

// SecretKeys returns the secret settings of a channel type.
func SecretKeys(typ string) []string {
	return slices.Clone(secretKeys[typ])
}

// ValidateChannel checks a channel's type and settings as Channel
// describes, after Restore. Errors name the setting and say what is
// expected, never echoing a secret value.
func ValidateChannel(c Channel) error {
	return validateChannel(c)
}

// RedactChannel returns c with every secret setting that is set replaced
// by Redacted (a copy; c is unchanged). Webhook "secretHeader" keeps its
// name: "X-Token: __REDACTED__".
func RedactChannel(c Channel) Channel {
	return redactChannel(c)
}

// Rule names.
const (
	RuleHomebridgeDown        = "homebridge_down"
	RuleChildBridgeCrashLoop  = "child_bridge_crash_loop"
	RuleUpgradeFailed         = "upgrade_failed"
	RuleAccessoryUnresponsive = "accessory_unresponsive"
	RuleLowDisk               = "low_disk"
	RuleHighMemory            = "high_memory"
	RuleNewError              = "new_error"
)

// RuleNames lists the rules in display order.
var RuleNames = []string{RuleHomebridgeDown, RuleChildBridgeCrashLoop, RuleUpgradeFailed,
	RuleAccessoryUnresponsive, RuleLowDisk, RuleHighMemory, RuleNewError}

// QuietHours is a daily local-time window ("HH:MM", 24-hour) in which
// notifications are held back; End before Start wraps past midnight. Equal
// Start and End are refused.
type QuietHours struct {
	Start string `json:"start"`
	End   string `json:"end"`
}

// Rule is one alert rule. What Threshold and ForMinutes mean depends on
// the rule:
//
//	homebridge_down          ForMinutes 2 (down at least this long); Threshold unused (0)
//	child_bridge_crash_loop  Threshold 3 crashes within ForMinutes 10
//	upgrade_failed           both unused (0); fires on every failed or rolled-back software job
//	accessory_unresponsive   ForMinutes 30 (unreachable at least this long); Threshold unused (0)
//	low_disk                 Threshold 10 (percent free below); also below 1 GiB free; ForMinutes 0
//	high_memory              Threshold 90 (percent used above) for ForMinutes 10
//	new_error                both unused (0); a log error signature not seen in the 7 days before
//
// Ranges: Threshold 0-100 (crash count 2-100); ForMinutes 0-1440;
// CooldownMinutes 0-10080 (default 60). Enabled defaults true except
// new_error.
type Rule struct {
	Name            string      `json:"name"`
	Enabled         bool        `json:"enabled"`
	Threshold       float64     `json:"threshold"`
	ForMinutes      int         `json:"forMinutes"`
	CooldownMinutes int         `json:"cooldownMinutes"`
	QuietHours      *QuietHours `json:"quietHours,omitempty"`
}

// DefaultRules returns every rule with its defaults, in RuleNames order.
func DefaultRules() []Rule {
	return []Rule{
		{Name: RuleHomebridgeDown, Enabled: true, ForMinutes: 2, CooldownMinutes: defaultCooldown},
		{Name: RuleChildBridgeCrashLoop, Enabled: true, Threshold: 3, ForMinutes: 10, CooldownMinutes: defaultCooldown},
		{Name: RuleUpgradeFailed, Enabled: true, CooldownMinutes: defaultCooldown},
		{Name: RuleAccessoryUnresponsive, Enabled: true, ForMinutes: 30, CooldownMinutes: defaultCooldown},
		{Name: RuleLowDisk, Enabled: true, Threshold: 10, CooldownMinutes: defaultCooldown},
		{Name: RuleHighMemory, Enabled: true, Threshold: 90, ForMinutes: 10, CooldownMinutes: defaultCooldown},
		{Name: RuleNewError, Enabled: false, CooldownMinutes: defaultCooldown},
	}
}

// DefaultRule returns the default of one rule.
func DefaultRule(name string) (Rule, bool) {
	for _, r := range DefaultRules() {
		if r.Name == name {
			return r, true
		}
	}
	return Rule{}, false
}

const defaultCooldown = 60

// ValidateRule checks a rule's name and ranges as Rule describes.
func ValidateRule(r Rule) error {
	if !slices.Contains(RuleNames, r.Name) {
		return fmt.Errorf("unknown rule %q (one of %v)", r.Name, RuleNames)
	}
	switch r.Name {
	case RuleChildBridgeCrashLoop:
		if r.Threshold < 2 || r.Threshold > 100 || r.Threshold != float64(int(r.Threshold)) {
			return fmt.Errorf("%s: threshold is a crash count, a whole number from 2 to 100", r.Name)
		}
	case RuleLowDisk, RuleHighMemory:
		if r.Threshold <= 0 || r.Threshold >= 100 {
			return fmt.Errorf("%s: threshold is a percentage above 0 and below 100", r.Name)
		}
	default:
		if r.Threshold != 0 {
			return fmt.Errorf("%s takes no threshold", r.Name)
		}
	}
	if r.ForMinutes < 0 || r.ForMinutes > 1440 {
		return fmt.Errorf("%s: forMinutes is 0 to 1440", r.Name)
	}
	switch r.Name {
	case RuleUpgradeFailed, RuleNewError, RuleLowDisk:
		if r.ForMinutes != 0 {
			return fmt.Errorf("%s takes no forMinutes", r.Name)
		}
	case RuleChildBridgeCrashLoop:
		if r.ForMinutes < 1 {
			return fmt.Errorf("%s: forMinutes (the crash window) is 1 to 1440", r.Name)
		}
	}
	if r.CooldownMinutes < 0 || r.CooldownMinutes > 10080 {
		return fmt.Errorf("%s: cooldownMinutes is 0 to 10080", r.Name)
	}
	if q := r.QuietHours; q != nil {
		s, err1 := clock(q.Start)
		e, err2 := clock(q.End)
		if err1 != nil || err2 != nil {
			return fmt.Errorf("%s: quietHours start and end are times such as \"22:00\"", r.Name)
		}
		if s == e {
			return fmt.Errorf("%s: quietHours start and end are the same", r.Name)
		}
	}
	return nil
}

// clock parses "HH:MM" into minutes after midnight.
func clock(s string) (int, error) {
	t, err := time.Parse("15:04", s)
	if err != nil || len(s) != 5 {
		return 0, fmt.Errorf("bad time %q", s)
	}
	return t.Hour()*60 + t.Minute(), nil
}

// InQuiet reports whether t (in t's location) is inside q. Nil q is never
// quiet.
func InQuiet(q *QuietHours, t time.Time) bool {
	if q == nil {
		return false
	}
	s, err1 := clock(q.Start)
	e, err2 := clock(q.End)
	if err1 != nil || err2 != nil || s == e {
		return false
	}
	m := t.Hour()*60 + t.Minute()
	if s < e {
		return m >= s && m < e
	}
	return m >= s || m < e
}

// Store is notifications.json.
type Store struct {
	path string
	// now gives the time SetChannel records; time.Now outside tests.
	now func() time.Time

	// mu guards channels and rules. Mutations build new maps, write them
	// and only then swap them in; the values in them are never modified in
	// place.
	mu       sync.RWMutex
	channels map[string]Channel
	rules    map[string]Rule // stored rules only, each merged over its default
}

// Open reads path, or starts empty when it does not exist. A file that
// does not parse, is not a regular file, or is larger than 1 MiB is an
// error; so are invalid stored channels or rules.
func Open(path string) (*Store, error) {
	return openStore(path)
}

// Channels returns the stored channels (with secrets), sorted by Types
// order.
func (s *Store) Channels() []Channel {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]Channel, 0, len(s.channels))
	for _, typ := range Types {
		if c, ok := s.channels[typ]; ok {
			out = append(out, cloneChannel(c))
		}
	}
	return out
}

// Channel returns one stored channel (with secrets).
func (s *Store) Channel(typ string) (Channel, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	c, ok := s.channels[typ]
	if !ok {
		return Channel{}, false
	}
	return cloneChannel(c), true
}

// SetChannel validates and stores c (replacing any channel of that type)
// and returns what was stored. Settings equal to Redacted are taken from
// the stored channel of that type; when it has no such setting that is an
// error. Updated is set to now.
//
// Values are trimmed of surrounding white space and empty values are
// dropped (an empty optional setting is the same as an absent one). For
// webhook "secretHeader", "Name: __REDACTED__" keeps the stored header's
// value under the name given.
func (s *Store) SetChannel(c Channel) (Channel, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	stored, had := s.channels[c.Type]
	settings, err := restoreSettings(c.Type, c.Settings, stored.Settings, had)
	if err != nil {
		return Channel{}, err
	}
	nc := Channel{Type: c.Type, Enabled: c.Enabled, Settings: settings, Updated: s.now().UTC()}
	if err := ValidateChannel(nc); err != nil {
		return Channel{}, err
	}
	channels := maps.Clone(s.channels)
	if channels == nil {
		channels = map[string]Channel{}
	}
	channels[nc.Type] = nc
	if err := s.commitLocked(channels, s.rules); err != nil {
		return Channel{}, err
	}
	return cloneChannel(nc), nil
}

// RemoveChannel removes a channel; false when there was none.
func (s *Store) RemoveChannel(typ string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.channels[typ]; !ok {
		return false, nil
	}
	channels := maps.Clone(s.channels)
	delete(channels, typ)
	if err := s.commitLocked(channels, s.rules); err != nil {
		return false, err
	}
	return true, nil
}

// Rules returns every rule, stored values over defaults, in RuleNames
// order.
func (s *Store) Rules() []Rule {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := DefaultRules()
	for i, r := range out {
		if st, ok := s.rules[r.Name]; ok {
			out[i] = cloneRule(st)
		}
	}
	return out
}

// Rule returns one rule (stored over default); false for an unknown name.
func (s *Store) Rule(name string) (Rule, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if st, ok := s.rules[name]; ok {
		return cloneRule(st), true
	}
	return DefaultRule(name)
}

// SetRule validates and stores r.
func (s *Store) SetRule(r Rule) error {
	if err := ValidateRule(r); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rules := maps.Clone(s.rules)
	if rules == nil {
		rules = map[string]Rule{}
	}
	rules[r.Name] = cloneRule(r)
	return s.commitLocked(s.channels, rules)
}

// Severity of a message.
const (
	SeverityInfo     = "info"
	SeverityWarning  = "warning"
	SeverityCritical = "critical"
	SeverityResolved = "resolved"
)

// Message is one notification.
type Message struct {
	// Title is one line, at most 200 bytes after trimming (cut with "…").
	Title string
	// Body is plain text, at most 4000 bytes (cut with "…").
	Body     string
	Severity string
	// Time is when the event happened.
	Time time.Time
	// Tags are short labels ("homebridge", "rule:low_disk").
	Tags []string
}

// ErrDisabled is returned by Send for a disabled channel.
var ErrDisabled = errors.New("the channel is disabled")

// Sender sends messages.
type Sender struct {
	// HTTP is the client for the HTTP channels; nil means a client with a
	// 15 s timeout that refuses redirects.
	HTTP *http.Client
	// SMTP sends one email; nil means the standard library's net/smtp
	// with STARTTLS or implicit TLS as the channel says, a 30 s timeout
	// and certificate verification.
	SMTP func(ctx context.Context, c Channel, from string, to []string, msg []byte) error
	// Endpoints replace the fixed service URLs in tests: "pushover" and
	// "telegram" base URLs. Empty means the real ones.
	PushoverURL, TelegramURL string

	// rootCAs replaces the system roots for the default SMTP function in
	// tests; nil means the system roots.
	rootCAs *x509.CertPool
}

// Send delivers msg on c (which must be valid and enabled). The payload per
// type:
//
//   - ntfy: POST to the URL, body the message body, headers "Title",
//     "Priority" (5 critical, 4 warning, 3 otherwise), "Tags".
//   - pushover: form POST token, user, title, message, priority (1
//     critical, 0 otherwise), timestamp.
//   - telegram: JSON POST {chat_id, text: "<title>\n\n<body>"}, no parse
//     mode (plain text, so nothing in a message is interpreted).
//   - webhook: JSON POST {"title", "body", "severity", "time" (RFC 3339),
//     "tags", "source": "homebridge-mcp"}, plus the secret header.
//   - email: a text/plain UTF-8 message with Subject (the title,
//     RFC 2047 encoded when not ASCII), From, To, Date, Message-ID; CR and
//     LF are removed from header values.
//
// A non-2xx answer is an error naming the status (and, for telegram and
// pushover, their error description, at most 200 bytes); errors never
// contain a secret (URLs with a token in the path are reported without
// it). Responses are read up to 64 KiB.
func (s *Sender) Send(ctx context.Context, c Channel, msg Message) error {
	return s.send(ctx, c, msg)
}
