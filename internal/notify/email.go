package notify

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"mime/quotedprintable"
	"net"
	"net/mail"
	"net/smtp"
	"os"
	"strings"
	"time"
)

// smtpTimeout bounds one email, from dial to QUIT.
const smtpTimeout = 30 * time.Second

func (s *Sender) sendEmail(ctx context.Context, c Channel, m Message) error {
	from, domain, err := parseFrom(setting(c, "from"))
	if err != nil {
		return err
	}
	to, err := parseTo(setting(c, "to"))
	if err != nil {
		return err
	}
	data, err := buildEmail(from.String(), domain, to, m, time.Now())
	if err != nil {
		return fmt.Errorf("email: %w", err)
	}
	rcpt := make([]string, len(to))
	for i, a := range to {
		rcpt[i] = a.Address
	}
	send := s.SMTP
	if send == nil {
		send = s.smtpSend
	}
	if err := send(ctx, c, from.Address, rcpt, data); err != nil {
		return fmt.Errorf("email: %w", err)
	}
	return nil
}

// buildEmail composes the message: CRLF line ends, a text/plain UTF-8
// body in quoted-printable (so long lines and 8-bit text pass any server).
// Header values come from parsed addresses and the cleaned title, so they
// hold no CR or LF.
func buildEmail(from, domain string, to []*mail.Address, m Message, now time.Time) ([]byte, error) {
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return nil, fmt.Errorf("message id: %w", err)
	}
	rcpt := make([]string, len(to))
	for i, a := range to {
		rcpt[i] = a.String()
	}
	subject := m.Title
	if subject == "" {
		subject = "Homebridge notification"
	}
	var b bytes.Buffer
	header := func(name, value string) {
		value = strings.NewReplacer("\r", "", "\n", "").Replace(value)
		b.WriteString(name + ": " + value + "\r\n")
	}
	header("From", from)
	header("To", strings.Join(rcpt, ", "))
	header("Subject", headerText(subject))
	header("Date", now.Format(time.RFC1123Z))
	header("Message-ID", "<"+hex.EncodeToString(id[:])+"@"+domain+">")
	header("MIME-Version", "1.0")
	header("Content-Type", "text/plain; charset=utf-8")
	header("Content-Transfer-Encoding", "quoted-printable")
	b.WriteString("\r\n")
	qp := quotedprintable.NewWriter(&b)
	if _, err := qp.Write([]byte(m.Body + "\n")); err != nil {
		return nil, err
	}
	if err := qp.Close(); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

// smtpSend is the default Sender.SMTP: net/smtp over implicit TLS or
// STARTTLS (required: never in clear), the certificate verified against
// the host name, PLAIN authentication when a username is set.
func (s *Sender) smtpSend(ctx context.Context, c Channel, from string, to []string, msg []byte) (err error) {
	ctx, cancel := context.WithTimeout(ctx, smtpTimeout)
	defer cancel()
	host := setting(c, "host")
	addr := net.JoinHostPort(host, setting(c, "port"))
	cfg := &tls.Config{ServerName: host, RootCAs: s.rootCAs, MinVersion: tls.VersionTLS12}
	dialer := &net.Dialer{}
	var conn net.Conn
	if setting(c, "tls") == tlsImplicit {
		conn, err = (&tls.Dialer{NetDialer: dialer, Config: cfg}).DialContext(ctx, "tcp", addr)
	} else {
		conn, err = dialer.DialContext(ctx, "tcp", addr)
	}
	if err != nil {
		return fmt.Errorf("connect to %s: %w", addr, err)
	}
	if dl, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(dl)
	}
	// Cancelling ctx closes the connection, which ends any blocked read.
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	defer func() {
		switch {
		case err == nil:
		case ctx.Err() != nil:
			err = fmt.Errorf("%w (%w)", err, ctx.Err())
		case errors.Is(err, os.ErrDeadlineExceeded):
			// The connection's deadline is ctx's, and can pass a moment
			// before ctx reports it.
			err = fmt.Errorf("%w (%w)", err, context.DeadlineExceeded)
		}
	}()

	cl, err := smtp.NewClient(conn, host)
	if err != nil {
		_ = conn.Close()
		return fmt.Errorf("greeting from %s: %w", addr, err)
	}
	defer func() { _ = cl.Close() }()
	if setting(c, "tls") != tlsImplicit {
		if ok, _ := cl.Extension("STARTTLS"); !ok {
			return errors.New("the server does not offer STARTTLS; refusing to send without TLS")
		}
		if err := cl.StartTLS(cfg); err != nil {
			return fmt.Errorf("STARTTLS: %w", err)
		}
	}
	if user := setting(c, "username"); user != "" {
		if ok, _ := cl.Extension("AUTH"); !ok {
			return errors.New("the server does not offer authentication")
		}
		if err := cl.Auth(smtp.PlainAuth("", user, setting(c, "password"), host)); err != nil {
			return fmt.Errorf("authenticate: %w", err)
		}
	}
	if err := cl.Mail(from); err != nil {
		return fmt.Errorf("MAIL FROM: %w", err)
	}
	for _, r := range to {
		if err := cl.Rcpt(r); err != nil {
			return fmt.Errorf("RCPT TO: %w", err)
		}
	}
	w, err := cl.Data()
	if err != nil {
		return fmt.Errorf("DATA: %w", err)
	}
	if _, err := w.Write(msg); err != nil {
		return fmt.Errorf("DATA: %w", err)
	}
	if err := w.Close(); err != nil {
		return fmt.Errorf("DATA: %w", err)
	}
	// The server accepted the message with the end of DATA; a failed QUIT
	// does not undo that.
	_ = cl.Quit()
	return nil
}
