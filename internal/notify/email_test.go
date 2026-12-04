package notify

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/quotedprintable"
	"net"
	"net/http/httptest"
	"net/mail"
	"net/textproto"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestSendEmailMessage(t *testing.T) {
	type call struct {
		c    Channel
		from string
		to   []string
		msg  []byte
	}
	var got []call
	s := &Sender{SMTP: func(_ context.Context, c Channel, from string, to []string, msg []byte) error {
		got = append(got, call{c, from, to, msg})
		return nil
	}}
	m := testMessage()
	m.Title = "Mémoire élevée sur l'hôte"
	m.Body = "Line one\nA long line " + strings.Repeat("ü", 100) + "\n"
	if err := s.Send(context.Background(), validChannels()[TypeEmail], m); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 {
		t.Fatal(got)
	}
	g := got[0]
	if g.from != "hb@example.com" || strings.Join(g.to, " ") != "a@example.com jo@example.org" {
		t.Errorf("envelope %s %v", g.from, g.to)
	}
	raw := g.msg
	if bytes.Contains(bytes.ReplaceAll(raw, []byte("\r\n"), nil), []byte("\n")) ||
		bytes.Contains(bytes.ReplaceAll(raw, []byte("\r\n"), nil), []byte("\r")) {
		t.Error("bare CR or LF in the message")
	}
	for _, line := range strings.Split(string(raw), "\r\n") {
		if len(line) > 998 {
			t.Errorf("line of %d bytes", len(line))
		}
	}
	msg, err := mail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	h := msg.Header
	subject, err := new(mime.WordDecoder).DecodeHeader(h.Get("Subject"))
	if err != nil || subject != m.Title || !strings.Contains(h.Get("Subject"), "=?utf-8?q?") {
		t.Errorf("subject %q -> %q %v", h.Get("Subject"), subject, err)
	}
	if from, err := mail.ParseAddress(h.Get("From")); err != nil || from.Address != "hb@example.com" || from.Name != "Homebridge" {
		t.Errorf("from %q", h.Get("From"))
	}
	if to, err := h.AddressList("To"); err != nil || len(to) != 2 || to[1].Name != "Doe, Jo" {
		t.Errorf("to %q %v", h.Get("To"), err)
	}
	if d, err := h.Date(); err != nil || time.Since(d) > time.Minute {
		t.Errorf("date %q", h.Get("Date"))
	}
	if id := h.Get("Message-Id"); !strings.HasPrefix(id, "<") || !strings.HasSuffix(id, "@example.com>") || len(id) < 30 {
		t.Errorf("message id %q", id)
	}
	if h.Get("Content-Type") != "text/plain; charset=utf-8" || h.Get("Content-Transfer-Encoding") != "quoted-printable" || h.Get("Mime-Version") != "1.0" {
		t.Errorf("headers %v", h)
	}
	body, err := io.ReadAll(quotedprintable.NewReader(msg.Body))
	if err != nil {
		t.Fatal(err)
	}
	if want := strings.ReplaceAll(cleanMessage(m, time.Now()).Body+"\n", "\n", "\r\n"); string(body) != want {
		t.Errorf("body %q, want %q", body, want)
	}

	// Message ids differ; an ASCII subject is left as is; an empty title
	// gets a subject.
	m2 := testMessage()
	if err := s.Send(context.Background(), validChannels()[TypeEmail], m2); err != nil {
		t.Fatal(err)
	}
	m2.Title = ""
	if err := s.Send(context.Background(), validChannels()[TypeEmail], m2); err != nil {
		t.Fatal(err)
	}
	ids := map[string]bool{}
	for i, c := range got {
		msg, _ := mail.ReadMessage(bytes.NewReader(c.msg))
		ids[msg.Header.Get("Message-Id")] = true
		if i == 1 && msg.Header.Get("Subject") != "Low disk space" {
			t.Errorf("subject %q", msg.Header.Get("Subject"))
		}
		if i == 2 && msg.Header.Get("Subject") == "" {
			t.Error("empty subject")
		}
	}
	if len(ids) != 3 {
		t.Error("message ids repeat")
	}
}

func TestSendEmailErrorScrubbed(t *testing.T) {
	s := &Sender{SMTP: func(context.Context, Channel, string, []string, []byte) error {
		return fmt.Errorf("535 authentication failed for password %s", testPassword)
	}}
	err := s.Send(context.Background(), validChannels()[TypeEmail], testMessage())
	if err == nil || !strings.HasPrefix(err.Error(), "email: ") || !strings.Contains(err.Error(), "535") {
		t.Errorf("err = %v", err)
	}
	assertNoSecret(t, err)
}

// smtpSession is what the test SMTP server saw on one connection.
type smtpSession struct {
	tls        bool
	user, pass string
	from       string
	rcpt       []string
	data       string
	quit       bool
}

// smtpServer is a minimal SMTP server for tests.
type smtpServer struct {
	ln         net.Listener
	cfg        *tls.Config
	implicit   bool // TLS from the first byte
	starttls   bool // offer STARTTLS
	silent     bool // accept and say nothing
	rejectAuth string
	sessions   chan smtpSession
}

// testCert returns a certificate for 127.0.0.1 and a pool that trusts it.
func testCert(t *testing.T) (tls.Certificate, *x509.CertPool) {
	t.Helper()
	srv := httptest.NewTLSServer(nil)
	defer srv.Close()
	pool := x509.NewCertPool()
	pool.AddCert(srv.Certificate())
	return srv.TLS.Certificates[0], pool
}

func startSMTP(t *testing.T, srv *smtpServer) (port string, roots *x509.CertPool) {
	t.Helper()
	cert, pool := testCert(t)
	srv.cfg = &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}
	srv.sessions = make(chan smtpSession, 4)
	ln, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv.ln = ln
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go srv.handle(conn)
		}
	}()
	return strconv.Itoa(ln.Addr().(*net.TCPAddr).Port), pool
}

func (srv *smtpServer) handle(conn net.Conn) {
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	sess := smtpSession{}
	defer func() { srv.sessions <- sess }()
	if srv.silent {
		_, _ = io.Copy(io.Discard, conn)
		return
	}
	if srv.implicit {
		tc := tls.Server(conn, srv.cfg)
		if tc.HandshakeContext(context.Background()) != nil {
			return
		}
		conn, sess.tls = tc, true
	}
	tp := textproto.NewConn(conn)
	_ = tp.PrintfLine("220 test.local ESMTP")
	for {
		line, err := tp.ReadLine()
		if err != nil {
			return
		}
		verb, arg, _ := strings.Cut(line, " ")
		switch strings.ToUpper(verb) {
		case "EHLO", "HELO":
			lines := []string{"test.local", "8BITMIME"}
			if srv.starttls && !sess.tls {
				lines = append(lines, "STARTTLS")
			}
			if sess.tls {
				lines = append(lines, "AUTH PLAIN")
			}
			for i, l := range lines {
				sep := "-"
				if i == len(lines)-1 {
					sep = " "
				}
				_ = tp.PrintfLine("250%s%s", sep, l)
			}
		case "STARTTLS":
			_ = tp.PrintfLine("220 go ahead")
			tc := tls.Server(conn, srv.cfg)
			if tc.HandshakeContext(context.Background()) != nil {
				return
			}
			conn, sess.tls = tc, true
			tp = textproto.NewConn(conn)
		case "AUTH":
			_, b64, _ := strings.Cut(arg, " ")
			dec, _ := base64.StdEncoding.DecodeString(b64)
			parts := strings.Split(string(dec), "\x00")
			if len(parts) == 3 {
				sess.user, sess.pass = parts[1], parts[2]
			}
			if srv.rejectAuth != "" {
				_ = tp.PrintfLine("535 %s", srv.rejectAuth)
				continue
			}
			_ = tp.PrintfLine("235 ok")
		case "MAIL":
			sess.from = arg
			_ = tp.PrintfLine("250 ok")
		case "RCPT":
			sess.rcpt = append(sess.rcpt, arg)
			_ = tp.PrintfLine("250 ok")
		case "DATA":
			_ = tp.PrintfLine("354 go on")
			data, err := tp.ReadDotBytes()
			if err != nil {
				return
			}
			sess.data = string(data)
			_ = tp.PrintfLine("250 queued")
		case "QUIT":
			sess.quit = true
			_ = tp.PrintfLine("221 bye")
			return
		default:
			_ = tp.PrintfLine("502 unknown")
		}
	}
}

func emailChannel(port, mode string) Channel {
	return with(validChannels()[TypeEmail], "host", "127.0.0.1", "port", port, "tls", mode)
}

func TestSMTPStartTLS(t *testing.T) {
	srv := &smtpServer{starttls: true}
	port, roots := startSMTP(t, srv)
	s := &Sender{rootCAs: roots}
	if err := s.Send(context.Background(), emailChannel(port, "starttls"), testMessage()); err != nil {
		t.Fatal(err)
	}
	sess := <-srv.sessions
	if !sess.tls || sess.user != "alerts" || sess.pass != testPassword || !sess.quit {
		t.Errorf("session %+v", sess)
	}
	if !strings.Contains(sess.from, "<hb@example.com>") || len(sess.rcpt) != 2 || !strings.Contains(sess.rcpt[1], "jo@example.org") {
		t.Errorf("envelope %q %q", sess.from, sess.rcpt)
	}
	if !strings.Contains(sess.data, "Subject: Low disk space") {
		t.Errorf("data %q", sess.data)
	}

	// Without credentials there is no AUTH; the default tls mode is STARTTLS.
	c := with(emailChannel(port, "starttls"), "username", "<delete>", "password", "<delete>", "tls", "<delete>")
	if err := s.Send(context.Background(), c, testMessage()); err != nil {
		t.Fatal(err)
	}
	if sess := <-srv.sessions; !sess.tls || sess.user != "" || sess.data == "" {
		t.Errorf("session %+v", sess)
	}
}

func TestSMTPImplicitTLS(t *testing.T) {
	srv := &smtpServer{implicit: true}
	port, roots := startSMTP(t, srv)
	s := &Sender{rootCAs: roots}
	if err := s.Send(context.Background(), emailChannel(port, "tls"), testMessage()); err != nil {
		t.Fatal(err)
	}
	if sess := <-srv.sessions; !sess.tls || sess.pass != testPassword || sess.data == "" {
		t.Errorf("session %+v", sess)
	}
}

func TestSMTPRequiresStartTLS(t *testing.T) {
	srv := &smtpServer{starttls: false}
	port, roots := startSMTP(t, srv)
	err := (&Sender{rootCAs: roots}).Send(context.Background(), emailChannel(port, "starttls"), testMessage())
	if err == nil || !strings.Contains(err.Error(), "STARTTLS") {
		t.Errorf("err = %v", err)
	}
	if sess := <-srv.sessions; sess.from != "" || sess.user != "" || sess.data != "" {
		t.Errorf("sent in clear: %+v", sess)
	}
}

func TestSMTPVerifiesCertificate(t *testing.T) {
	for _, mode := range []string{"starttls", "tls"} {
		srv := &smtpServer{starttls: true, implicit: mode == "tls"}
		port, _ := startSMTP(t, srv)
		err := (&Sender{}).Send(context.Background(), emailChannel(port, mode), testMessage())
		if err == nil || !strings.Contains(err.Error(), "certificate") {
			t.Errorf("%s: err = %v", mode, err)
		}
		if sess := <-srv.sessions; sess.from != "" || sess.pass != "" {
			t.Errorf("%s: session %+v", mode, sess)
		}
	}
}

func TestSMTPAuthFailureScrubbed(t *testing.T) {
	srv := &smtpServer{starttls: true, rejectAuth: "bad credentials " + testPassword}
	port, roots := startSMTP(t, srv)
	err := (&Sender{rootCAs: roots}).Send(context.Background(), emailChannel(port, "starttls"), testMessage())
	if err == nil || !strings.Contains(err.Error(), "535") {
		t.Errorf("err = %v", err)
	}
	assertNoSecret(t, err)
	if sess := <-srv.sessions; sess.data != "" {
		t.Error("sent after failed authentication")
	}
}

func TestSMTPContext(t *testing.T) {
	srv := &smtpServer{silent: true}
	port, roots := startSMTP(t, srv)
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	err := (&Sender{rootCAs: roots}).Send(ctx, emailChannel(port, "starttls"), testMessage())
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("err = %v", err)
	}
	if time.Since(start) > 5*time.Second {
		t.Error("send ignored the context")
	}
}
