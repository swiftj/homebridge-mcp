package notify

import (
	"fmt"
	"maps"
	"net/mail"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Limits on settings.
const (
	maxValueLen   = 2048
	maxRecipients = 10
)

// secretKeys holds the secret settings of each channel type.
var secretKeys = map[string][]string{
	TypeNtfy:     {"token"},
	TypePushover: {"appToken", "userKey"},
	TypeTelegram: {"botToken"},
	TypeWebhook:  {"secretHeader"},
	TypeEmail:    {"password"},
}

// settingKeys holds the required and optional settings of each type.
var settingKeys = map[string]struct{ required, optional []string }{
	TypeNtfy:     {required: []string{"url"}, optional: []string{"token"}},
	TypePushover: {required: []string{"appToken", "userKey"}},
	TypeTelegram: {required: []string{"botToken", "chatId"}},
	TypeWebhook:  {required: []string{"url"}, optional: []string{"secretHeader"}},
	TypeEmail:    {required: []string{"host", "port", "from", "to"}, optional: []string{"username", "password", "tls"}},
}

// Email TLS modes.
const (
	tlsStartTLS = "starttls"
	tlsImplicit = "tls"
)

var (
	pushoverKeyRE = regexp.MustCompile(`^[A-Za-z0-9]{30}$`)
	botTokenRE    = regexp.MustCompile(`^[0-9]{1,20}:[A-Za-z0-9_-]{35,}$`)
	chatIDRE      = regexp.MustCompile(`^-?[0-9]{1,20}$`)
	chatNameRE    = regexp.MustCompile(`^@[A-Za-z0-9_]{5,32}$`)
)

// isSecret reports whether key is a secret setting of typ.
func isSecret(typ, key string) bool {
	return slices.Contains(secretKeys[typ], key)
}

// setting returns a setting; an empty value is the same as an absent one.
func setting(c Channel, key string) string {
	return c.Settings[key]
}

func validateChannel(c Channel) error {
	keys, ok := settingKeys[c.Type]
	if !ok {
		return fmt.Errorf("unknown channel type %q (one of %v)", c.Type, Types)
	}
	for _, k := range slices.Sorted(maps.Keys(c.Settings)) {
		if !slices.Contains(keys.required, k) && !slices.Contains(keys.optional, k) {
			return fmt.Errorf("%s: unknown setting %s (known: %s)", c.Type, quoteKey(k),
				strings.Join(append(slices.Clone(keys.required), keys.optional...), ", "))
		}
		v := c.Settings[k]
		if len(v) > maxValueLen {
			return fmt.Errorf("%s: setting %s is longer than %d bytes", c.Type, k, maxValueLen)
		}
		if !utf8.ValidString(v) || strings.ContainsFunc(v, unicode.IsControl) {
			return fmt.Errorf("%s: setting %s contains control characters or invalid UTF-8", c.Type, k)
		}
		if _, rh := redactedHeaderName(v); v == Redacted || (k == "secretHeader" && rh) {
			return fmt.Errorf("%s: setting %s is still %s and no stored value replaced it", c.Type, k, Redacted)
		}
	}
	for _, k := range keys.required {
		if setting(c, k) == "" {
			return fmt.Errorf("%s: setting %s is required", c.Type, k)
		}
	}
	switch c.Type {
	case TypeNtfy:
		if err := checkURL(c.Type, setting(c, "url"), false); err != nil {
			return err
		}
		if t := setting(c, "token"); t != "" && strings.ContainsAny(t, " \t") {
			return fmt.Errorf("ntfy: setting token must not contain spaces")
		}
	case TypePushover:
		for _, k := range []string{"appToken", "userKey"} {
			if !pushoverKeyRE.MatchString(setting(c, k)) {
				return fmt.Errorf("pushover: setting %s must be 30 letters and digits", k)
			}
		}
	case TypeTelegram:
		if !botTokenRE.MatchString(setting(c, "botToken")) {
			return fmt.Errorf("telegram: setting botToken must look like <digits>:<at least 35 letters, digits, _ or ->")
		}
		id := setting(c, "chatId")
		if chatIDRE.MatchString(id) {
			if _, err := strconv.ParseInt(id, 10, 64); err != nil {
				return fmt.Errorf("telegram: setting chatId is out of range")
			}
		} else if !chatNameRE.MatchString(id) {
			return fmt.Errorf("telegram: setting chatId must be an integer chat id or @channelname")
		}
	case TypeWebhook:
		if err := checkURL(c.Type, setting(c, "url"), true); err != nil {
			return err
		}
		if h := setting(c, "secretHeader"); h != "" {
			if _, _, err := parseSecretHeader(h); err != nil {
				return err
			}
		}
	case TypeEmail:
		return validateEmail(c)
	}
	return nil
}

// quoteKey quotes an unknown setting name, cut to 64 bytes.
func quoteKey(k string) string {
	if len(k) > 64 {
		k = truncate(k, 64)
	}
	return strconv.Quote(k)
}

// checkURL checks a URL setting. The value is never echoed: a topic or
// webhook URL can itself work as a password.
func checkURL(typ, raw string, loopbackHTTP bool) error {
	bad := func(what string) error {
		if loopbackHTTP {
			return fmt.Errorf("%s: setting url %s (an https URL, or http to a loopback address)", typ, what)
		}
		return fmt.Errorf("%s: setting url %s (an https URL)", typ, what)
	}
	if strings.ContainsAny(raw, " \t#") {
		return bad("must not contain spaces or a fragment")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return bad("does not parse")
	}
	if u.Opaque != "" || u.Host == "" || u.Hostname() == "" {
		return bad("has no host")
	}
	if u.User != nil {
		return bad("must not contain user info")
	}
	switch u.Scheme {
	case "https":
	case "http":
		if !loopbackHTTP || !isLoopback(u.Hostname()) {
			return bad("must use https")
		}
	default:
		return bad("must use https")
	}
	if typ == TypeNtfy && strings.Trim(u.Path, "/") == "" {
		return bad("must name a topic")
	}
	return nil
}

// isLoopback reports whether host is "localhost" or a loopback IP literal.
func isLoopback(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	a, err := netip.ParseAddr(host)
	return err == nil && a.Unmap().IsLoopback()
}

// parseSecretHeader splits "Name: value".
func parseSecretHeader(h string) (name, value string, err error) {
	name, value, ok := strings.Cut(h, ":")
	name, value = strings.TrimSpace(name), strings.TrimSpace(value)
	if !ok || value == "" {
		return "", "", fmt.Errorf("webhook: setting secretHeader must be \"Name: value\"")
	}
	if !validHeaderName(name) {
		return "", "", fmt.Errorf("webhook: setting secretHeader has an invalid header name")
	}
	if forbiddenHeader(name) {
		return "", "", fmt.Errorf("webhook: setting secretHeader cannot set the %s header", name)
	}
	return name, value, nil
}

// redactedHeaderName reports whether h is "Name: __REDACTED__", returning
// the name.
func redactedHeaderName(h string) (string, bool) {
	name, value, ok := strings.Cut(h, ":")
	if !ok || strings.TrimSpace(value) != Redacted {
		return "", false
	}
	return strings.TrimSpace(name), true
}

// validHeaderName reports whether s is an HTTP token (RFC 9110).
func validHeaderName(s string) bool {
	if s == "" || len(s) > 128 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case 'a' <= c && c <= 'z', 'A' <= c && c <= 'Z', '0' <= c && c <= '9':
		case strings.IndexByte("!#$%&'*+-.^_`|~", c) >= 0:
		default:
			return false
		}
	}
	return true
}

// forbiddenHeader reports whether a header is hop-by-hop, Host or Content-*.
func forbiddenHeader(name string) bool {
	n := strings.ToLower(name)
	switch n {
	case "connection", "keep-alive", "proxy-authenticate", "proxy-authorization",
		"proxy-connection", "te", "trailer", "trailers", "transfer-encoding", "upgrade", "host":
		return true
	}
	return strings.HasPrefix(n, "content-")
}

func validateEmail(c Channel) error {
	host := setting(c, "host")
	if !validHost(host) {
		return fmt.Errorf("email: setting host must be a host name or IP address")
	}
	if p := setting(c, "port"); !validPort(p) {
		return fmt.Errorf("email: setting port must be a number from 1 to 65535")
	}
	if (setting(c, "username") == "") != (setting(c, "password") == "") {
		return fmt.Errorf("email: settings username and password are set together or not at all")
	}
	if _, _, err := parseFrom(setting(c, "from")); err != nil {
		return err
	}
	if _, err := parseTo(setting(c, "to")); err != nil {
		return err
	}
	switch setting(c, "tls") {
	case "", tlsStartTLS, tlsImplicit:
	default:
		return fmt.Errorf("email: setting tls must be %q or %q", tlsStartTLS, tlsImplicit)
	}
	return nil
}

// validHost accepts a DNS name or an IP literal.
func validHost(h string) bool {
	if _, err := netip.ParseAddr(h); err == nil {
		return true
	}
	if h == "" || len(h) > 253 {
		return false
	}
	for _, label := range strings.Split(strings.TrimSuffix(h, "."), ".") {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for i := 0; i < len(label); i++ {
			switch c := label[i]; {
			case 'a' <= c && c <= 'z', 'A' <= c && c <= 'Z', '0' <= c && c <= '9', c == '-', c == '_':
			default:
				return false
			}
		}
	}
	return true
}

func validPort(p string) bool {
	if p == "" || len(p) > 5 || strings.TrimLeft(p, "0123456789") != "" {
		return false
	}
	n, err := strconv.Atoi(p)
	return err == nil && n >= 1 && n <= 65535
}

// parseFrom parses the from setting, returning the address and its domain.
func parseFrom(s string) (*mail.Address, string, error) {
	a, err := mail.ParseAddress(s)
	if err != nil {
		return nil, "", fmt.Errorf("email: setting from must be an email address")
	}
	_, domain, ok := strings.Cut(a.Address, "@")
	if !ok || domain == "" {
		return nil, "", fmt.Errorf("email: setting from must be an email address")
	}
	return a, domain, nil
}

// parseTo parses the comma-separated to setting.
func parseTo(s string) ([]*mail.Address, error) {
	list, err := mail.ParseAddressList(s)
	if err != nil || len(list) == 0 {
		return nil, fmt.Errorf("email: setting to must be comma-separated email addresses")
	}
	if len(list) > maxRecipients {
		return nil, fmt.Errorf("email: setting to has more than %d addresses", maxRecipients)
	}
	return list, nil
}

func redactChannel(c Channel) Channel {
	out := cloneChannel(c)
	for _, k := range secretKeys[c.Type] {
		v, ok := out.Settings[k]
		if !ok || v == "" {
			continue
		}
		if k == "secretHeader" {
			if name, _, found := strings.Cut(v, ":"); found {
				out.Settings[k] = strings.TrimSpace(name) + ": " + Redacted
				continue
			}
		}
		out.Settings[k] = Redacted
	}
	return out
}

// restoreSettings cleans the settings given to SetChannel (values trimmed,
// empty values dropped) and replaces Redacted placeholders with the stored
// secrets of that type.
func restoreSettings(typ string, given, stored map[string]string, had bool) (map[string]string, error) {
	out := make(map[string]string, len(given))
	for k, v := range given {
		v = strings.TrimSpace(v)
		if v == "" {
			continue
		}
		headerName, redactedHeader := "", false
		if k == "secretHeader" {
			headerName, redactedHeader = redactedHeaderName(v)
		}
		if v != Redacted && !redactedHeader {
			out[k] = v
			continue
		}
		if !isSecret(typ, k) {
			return nil, fmt.Errorf("%s: setting %s is not a secret, so %s cannot keep a stored value", typ, quoteKey(k), Redacted)
		}
		old := ""
		if had {
			old = stored[k]
		}
		if old == "" {
			return nil, fmt.Errorf("%s: setting %s is %s but no stored %s exists to keep", typ, k, Redacted, k)
		}
		if redactedHeader {
			// "Name: __REDACTED__": the name given, the stored value.
			_, oldValue, err := parseSecretHeader(old)
			if err != nil {
				return nil, err
			}
			out[k] = headerName + ": " + oldValue
			continue
		}
		out[k] = old
	}
	return out, nil
}

// cloneChannel copies c, its settings map included (never nil).
func cloneChannel(c Channel) Channel {
	out := c
	out.Settings = make(map[string]string, len(c.Settings))
	maps.Copy(out.Settings, c.Settings)
	return out
}

// cloneRule copies r, its quiet hours included.
func cloneRule(r Rule) Rule {
	if r.QuietHours != nil {
		q := *r.QuietHours
		r.QuietHours = &q
	}
	return r
}
