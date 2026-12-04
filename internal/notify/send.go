package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	httpTimeout = 15 * time.Second
	// maxResponse bounds how much of an answer is read.
	maxResponse = 64 << 10
	maxTitle    = 200
	maxBody     = 4000
	// maxDescription bounds a service's error description in an error.
	maxDescription = 200
	// maxTags and maxTagLen bound Message.Tags as sent.
	maxTags   = 20
	maxTagLen = 64
	// pushoverMaxMessage is Pushover's limit on a message, in characters.
	pushoverMaxMessage = 1024
	// telegramMaxText is Telegram's limit on a text message; counted here
	// in bytes, which is never less than its count in UTF-16 units.
	telegramMaxText = 4096

	defaultPushoverURL = "https://api.pushover.net"
	defaultTelegramURL = "https://api.telegram.org"

	userAgent = "homebridge-mcp"
	// source is the "source" field of webhook payloads.
	source = "homebridge-mcp"
	// ellipsis marks a cut.
	ellipsis = "…"
)

// defaultHTTP is the client used when Sender.HTTP is nil.
var defaultHTTP = &http.Client{
	Timeout: httpTimeout,
	CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	},
}

func (s *Sender) send(ctx context.Context, c Channel, msg Message) error {
	if !c.Enabled {
		return ErrDisabled
	}
	if err := ValidateChannel(c); err != nil {
		return err
	}
	m := cleanMessage(msg, time.Now())
	var err error
	switch c.Type {
	case TypeNtfy:
		err = s.sendNtfy(ctx, c, m)
	case TypePushover:
		err = s.sendPushover(ctx, c, m)
	case TypeTelegram:
		err = s.sendTelegram(ctx, c, m)
	case TypeWebhook:
		err = s.sendWebhook(ctx, c, m)
	case TypeEmail:
		err = s.sendEmail(ctx, c, m)
	}
	if err != nil {
		return scrub(c, err)
	}
	return nil
}

// cleanMessage bounds and cleans a message: the title on one line, cut to
// maxTitle bytes; the body with "\n" line ends and no other control
// characters but tabs, cut to maxBody bytes; an unknown severity becomes
// info; a zero time becomes now; tags cleaned to at most maxTags of at
// most maxTagLen bytes.
func cleanMessage(m Message, now time.Time) Message {
	out := Message{Severity: m.Severity, Time: m.Time}
	title := strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, strings.ToValidUTF8(m.Title, "�"))
	out.Title = truncate(strings.Join(strings.Fields(title), " "), maxTitle)

	body := strings.ToValidUTF8(m.Body, "�")
	body = strings.ReplaceAll(body, "\r\n", "\n")
	body = strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' {
			return r
		}
		if r == '\r' {
			return '\n'
		}
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, body)
	out.Body = truncate(strings.TrimRight(body, " \t\n"), maxBody)

	switch m.Severity {
	case SeverityInfo, SeverityWarning, SeverityCritical, SeverityResolved:
	default:
		out.Severity = SeverityInfo
	}
	if out.Time.IsZero() {
		out.Time = now
	}
	out.Tags = []string{}
	for _, t := range m.Tags {
		t = strings.Map(func(r rune) rune {
			if unicode.IsControl(r) || r == ',' {
				return -1
			}
			return r
		}, strings.ToValidUTF8(t, ""))
		t = truncate(strings.TrimSpace(t), maxTagLen)
		if t != "" && len(out.Tags) < maxTags {
			out.Tags = append(out.Tags, t)
		}
	}
	return out
}

// truncate cuts s to at most n bytes on a rune boundary, ending in "…"
// when cut.
func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	cut := n - len(ellipsis)
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:max(cut, 0)] + ellipsis
}

// truncateRunes cuts s to at most n characters, ending in "…" when cut.
func truncateRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return string(r[:n-1]) + ellipsis
}

// text is the title and body as one text, for services without a title.
func text(m Message) string {
	if m.Body == "" {
		return m.Title
	}
	if m.Title == "" {
		return m.Body
	}
	return m.Title + "\n\n" + m.Body
}

// sendError is an error whose text has been cleaned of secrets. It unwraps
// only to the context errors, so the original (which may hold a URL with a
// token) cannot be reached.
type sendError struct {
	msg   string
	cause error
}

func (e *sendError) Error() string { return e.msg }
func (e *sendError) Unwrap() error { return e.cause }

// scrub returns err with every secret of c removed from its text.
func scrub(c Channel, err error) error {
	msg := err.Error()
	for _, k := range secretKeys[c.Type] {
		v := c.Settings[k]
		if k == "secretHeader" {
			_, v, _ = strings.Cut(v, ":")
			v = strings.TrimSpace(v)
		}
		if v == "" {
			continue
		}
		for _, form := range []string{v, url.PathEscape(v), url.QueryEscape(v)} {
			msg = strings.ReplaceAll(msg, form, Redacted)
		}
	}
	e := &sendError{msg: msg}
	switch {
	case errors.Is(err, context.Canceled):
		e.cause = context.Canceled
	case errors.Is(err, context.DeadlineExceeded):
		e.cause = context.DeadlineExceeded
	}
	return e
}

func (s *Sender) client() *http.Client {
	if s.HTTP != nil {
		return s.HTTP
	}
	return defaultHTTP
}

// response is an HTTP answer, its body read up to maxResponse bytes.
type response struct {
	status string
	code   int
	body   []byte
}

func (r response) ok() bool { return r.code >= 200 && r.code <= 299 }

// do sends req. A transport error is reported with the URL cut to its
// scheme and host, since paths can hold tokens.
func (s *Sender) do(req *http.Request) (response, error) {
	req.Header.Set("User-Agent", userAgent)
	resp, err := s.client().Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			where := "the service"
			if u, perr := url.Parse(ue.URL); perr == nil && u.Host != "" {
				where = u.Scheme + "://" + u.Host
			}
			return response{}, &sendError{msg: fmt.Sprintf("%s %s: %v", ue.Op, where, ue.Err), cause: ue.Err}
		}
		return response{}, err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse))
	if err != nil {
		return response{}, fmt.Errorf("read the answer: %w", err)
	}
	return response{status: resp.Status, code: resp.StatusCode, body: body}, nil
}

// statusError reports a non-2xx answer, with the service's description
// when there is one.
func statusError(typ string, r response, description string) error {
	status := strings.TrimSpace(r.status)
	if status == "" {
		status = strconv.Itoa(r.code)
	}
	if d := cleanDescription(description); d != "" {
		return fmt.Errorf("%s: the service answered HTTP %s: %s", typ, status, d)
	}
	return fmt.Errorf("%s: the service answered HTTP %s", typ, status)
}

// cleanDescription makes a service's description one line of at most
// maxDescription bytes.
func cleanDescription(d string) string {
	d = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, strings.ToValidUTF8(d, ""))
	return truncate(strings.Join(strings.Fields(d), " "), maxDescription)
}

// headerText returns s as a header value: as is when ASCII, else RFC 2047
// encoded.
func headerText(s string) string {
	for i := 0; i < len(s); i++ {
		if s[i] >= utf8.RuneSelf {
			return mime.QEncoding.Encode("utf-8", s)
		}
	}
	return s
}

func newRequest(ctx context.Context, typ, target string, body []byte, contentType string) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(body))
	if err != nil {
		// The parse error would quote the URL, which can hold a token.
		return nil, fmt.Errorf("%s: cannot build the request", typ)
	}
	req.Header.Set("Content-Type", contentType)
	return req, nil
}

func (s *Sender) sendNtfy(ctx context.Context, c Channel, m Message) error {
	body := m.Body
	if body == "" {
		body = m.Title
	}
	req, err := newRequest(ctx, TypeNtfy, setting(c, "url"), []byte(body), "text/plain; charset=utf-8")
	if err != nil {
		return err
	}
	if m.Title != "" {
		req.Header.Set("Title", headerText(m.Title))
	}
	priority := "3"
	switch m.Severity {
	case SeverityCritical:
		priority = "5"
	case SeverityWarning:
		priority = "4"
	}
	req.Header.Set("Priority", priority)
	if len(m.Tags) > 0 {
		req.Header.Set("Tags", headerText(strings.Join(m.Tags, ",")))
	}
	if t := setting(c, "token"); t != "" {
		req.Header.Set("Authorization", "Bearer "+t)
	}
	r, err := s.do(req)
	if err != nil {
		return fmt.Errorf("ntfy: %w", err)
	}
	if !r.ok() {
		return statusError(TypeNtfy, r, "")
	}
	return nil
}

func (s *Sender) sendPushover(ctx context.Context, c Channel, m Message) error {
	base := s.PushoverURL
	if base == "" {
		base = defaultPushoverURL
	}
	message := m.Body
	if message == "" {
		message = m.Title
	}
	priority := "0"
	if m.Severity == SeverityCritical {
		priority = "1"
	}
	form := url.Values{
		"token":     {setting(c, "appToken")},
		"user":      {setting(c, "userKey")},
		"message":   {truncateRunes(message, pushoverMaxMessage)},
		"priority":  {priority},
		"timestamp": {strconv.FormatInt(m.Time.Unix(), 10)},
	}
	if m.Title != "" {
		form.Set("title", m.Title)
	}
	req, err := newRequest(ctx, TypePushover, strings.TrimRight(base, "/")+"/1/messages.json",
		[]byte(form.Encode()), "application/x-www-form-urlencoded")
	if err != nil {
		return err
	}
	r, err := s.do(req)
	if err != nil {
		return fmt.Errorf("pushover: %w", err)
	}
	var answer struct {
		Status *int     `json:"status"`
		Errors []string `json:"errors"`
	}
	parsed := json.Unmarshal(r.body, &answer) == nil
	if !r.ok() {
		return statusError(TypePushover, r, strings.Join(answer.Errors, "; "))
	}
	if parsed && answer.Status != nil && *answer.Status != 1 {
		return fmt.Errorf("pushover: the message was refused: %s", cleanDescription(strings.Join(answer.Errors, "; ")))
	}
	return nil
}

func (s *Sender) sendTelegram(ctx context.Context, c Channel, m Message) error {
	base := s.TelegramURL
	if base == "" {
		base = defaultTelegramURL
	}
	payload := struct {
		ChatID any    `json:"chat_id"`
		Text   string `json:"text"`
	}{Text: truncate(text(m), telegramMaxText)}
	id := setting(c, "chatId")
	if n, err := strconv.ParseInt(id, 10, 64); err == nil {
		payload.ChatID = n
	} else {
		payload.ChatID = id
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("telegram: encode: %w", err)
	}
	target := strings.TrimRight(base, "/") + "/bot" + setting(c, "botToken") + "/sendMessage"
	req, err := newRequest(ctx, TypeTelegram, target, body, "application/json")
	if err != nil {
		return err
	}
	r, err := s.do(req)
	if err != nil {
		return fmt.Errorf("telegram: %w", err)
	}
	var answer struct {
		OK          *bool  `json:"ok"`
		Description string `json:"description"`
	}
	parsed := json.Unmarshal(r.body, &answer) == nil
	if !r.ok() {
		return statusError(TypeTelegram, r, answer.Description)
	}
	if parsed && answer.OK != nil && !*answer.OK {
		return fmt.Errorf("telegram: the message was refused: %s", cleanDescription(answer.Description))
	}
	return nil
}

// webhookPayload is the JSON body of a webhook.
type webhookPayload struct {
	Title    string   `json:"title"`
	Body     string   `json:"body"`
	Severity string   `json:"severity"`
	Time     string   `json:"time"`
	Tags     []string `json:"tags"`
	Source   string   `json:"source"`
}

func (s *Sender) sendWebhook(ctx context.Context, c Channel, m Message) error {
	body, err := json.Marshal(webhookPayload{
		Title:    m.Title,
		Body:     m.Body,
		Severity: m.Severity,
		Time:     m.Time.UTC().Format(time.RFC3339),
		Tags:     m.Tags,
		Source:   source,
	})
	if err != nil {
		return fmt.Errorf("webhook: encode: %w", err)
	}
	req, err := newRequest(ctx, TypeWebhook, setting(c, "url"), body, "application/json")
	if err != nil {
		return err
	}
	if h := setting(c, "secretHeader"); h != "" {
		name, value, err := parseSecretHeader(h)
		if err != nil {
			return err
		}
		req.Header.Set(name, value)
	}
	r, err := s.do(req)
	if err != nil {
		return fmt.Errorf("webhook: %w", err)
	}
	if !r.ok() {
		return statusError(TypeWebhook, r, "")
	}
	return nil
}
