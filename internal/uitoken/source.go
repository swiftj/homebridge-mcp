package uitoken

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"sync"
	"time"
)

const (
	// RenewBefore is how long before a token's expiry a Source replaces it, so
	// a request never sets out with a token about to lapse.
	RenewBefore = 60 * time.Second
	// DefaultService is the service claim of tokens this server mints.
	DefaultService = "homebridge-mcp"
	// helperTimeout bounds one run of the helper command.
	helperTimeout = 20 * time.Second
	// maxHelperOutput bounds what is read from the helper's stdout. A service
	// token is a few hundred bytes.
	maxHelperOutput = 8 << 10
	// maxHelperStderr bounds the helper's stderr kept for an error message.
	maxHelperStderr = 512
)

// Source supplies service tokens for the Homebridge UI client. It keeps the
// current token and makes a new one RenewBefore its expiry, or after
// Invalidate. One token is made at a time; concurrent callers wait for it.
// A Source is safe for concurrent use and satisfies hbui.TokenSource.
type Source struct {
	mint func(ctx context.Context, now time.Time) (string, time.Time, error)
	now  func() time.Time
	// sem admits one caller at a time to minting; waiting for it can be
	// cancelled, unlike waiting for a mutex.
	sem chan struct{}

	mu      sync.Mutex
	token   string
	renewAt time.Time
}

func newSource(mint func(ctx context.Context, now time.Time) (string, time.Time, error)) *Source {
	return &Source{mint: mint, now: time.Now, sem: make(chan struct{}, 1)}
}

// NewSecretsFileSource returns a Source that reads the key from the
// .uix-secrets file at path each time it needs a token and signs it in this
// process, valid for MaxTTL. Only a process that can read that file (the
// Homebridge service user, or root) can use it. service names the caller in
// the tokens; empty means DefaultService. admin asks for administrator access.
func NewSecretsFileSource(path, service string, admin bool) (*Source, error) {
	if path == "" {
		return nil, errors.New("uitoken: the Homebridge UI key file path is required")
	}
	if service == "" {
		service = DefaultService
	}
	if strings.TrimSpace(service) == "" {
		return nil, errors.New("uitoken: the service name must not be blank")
	}
	return newSource(func(_ context.Context, now time.Time) (string, time.Time, error) {
		key, err := ReadSecret(path)
		if err != nil {
			return "", time.Time{}, err
		}
		tok, err := Mint(key, service, admin, MaxTTL, now)
		if err != nil {
			return "", time.Time{}, err
		}
		return tok, time.Unix(now.Unix(), 0).Add(MaxTTL), nil
	}), nil
}

// Runner runs a command given as a fixed argument list (never through a
// shell) and returns its standard output. A Runner must fail rather than
// return more than limit bytes of output.
type Runner interface {
	Output(ctx context.Context, argv []string, limit int) ([]byte, error)
}

// ExecRunner runs commands with os/exec.
type ExecRunner struct{}

// Output runs argv[0] with the arguments argv[1:] and returns its stdout. The
// command gets no stdin and is killed when ctx ends. A failure names the
// program and includes the start of its stderr.
func (ExecRunner) Output(ctx context.Context, argv []string, limit int) ([]byte, error) {
	if len(argv) == 0 || argv[0] == "" {
		return nil, errors.New("no command to run")
	}
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	stdout := &capWriter{limit: limit}
	stderr := &capWriter{limit: maxHelperStderr}
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	// Do not wait forever for pipes held open by a child of the command.
	cmd.WaitDelay = 2 * time.Second
	if err := cmd.Run(); err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, fmt.Errorf("%s did not finish: %w", argv[0], ctxErr)
		}
		msg := strings.TrimSpace(strings.ToValidUTF8(stderr.buf.String(), ""))
		if msg != "" {
			return nil, fmt.Errorf("%s failed: %w: %s", argv[0], err, msg)
		}
		return nil, fmt.Errorf("%s failed: %w", argv[0], err)
	}
	if stdout.over {
		return nil, fmt.Errorf("%s wrote more than %d bytes", argv[0], limit)
	}
	return stdout.buf.Bytes(), nil
}

// capWriter keeps the first limit bytes written to it and notes whether there
// were more. It never fails, so the command is not cut off mid-write.
type capWriter struct {
	buf   bytes.Buffer
	limit int
	over  bool
}

func (w *capWriter) Write(p []byte) (int, error) {
	if room := w.limit - w.buf.Len(); room < len(p) {
		w.over = true
		if room > 0 {
			w.buf.Write(p[:room])
		}
		return len(p), nil
	}
	w.buf.Write(p)
	return len(p), nil
}

// NewHelperSource returns a Source that runs the command argv (for example
// sudo -n /usr/local/bin/homebridge-mcp helper mint-ui-token) and takes the
// one line it prints as the token. The key never enters this process. The
// token's expiry is read from its exp claim. runner nil means ExecRunner.
func NewHelperSource(runner Runner, argv []string) (*Source, error) {
	if len(argv) == 0 || argv[0] == "" {
		return nil, errors.New("uitoken: the helper command is required")
	}
	if runner == nil {
		runner = ExecRunner{}
	}
	argv = append([]string(nil), argv...)
	return newSource(func(ctx context.Context, now time.Time) (string, time.Time, error) {
		rctx, cancel := context.WithTimeout(ctx, helperTimeout)
		defer cancel()
		out, err := runner.Output(rctx, argv, maxHelperOutput)
		if err != nil {
			return "", time.Time{}, fmt.Errorf("running the token helper: %w", err)
		}
		if len(out) > maxHelperOutput {
			return "", time.Time{}, fmt.Errorf("the token helper wrote more than %d bytes", maxHelperOutput)
		}
		// Nothing of the output goes into an error: it may be a token.
		line := strings.TrimSuffix(strings.TrimSuffix(string(out), "\n"), "\r")
		if line == "" {
			return "", time.Time{}, errors.New("the token helper printed no token")
		}
		if strings.ContainsAny(line, "\r\n") {
			return "", time.Time{}, errors.New("the token helper printed more than one line")
		}
		exp, err := Expiry(line)
		if err != nil {
			return "", time.Time{}, fmt.Errorf("the token helper printed something that is not a usable token: %w", err)
		}
		if !exp.After(now) {
			return "", time.Time{}, errors.New("the token helper printed a token that has already expired (are the clocks in agreement?)")
		}
		return line, exp, nil
	}), nil
}

// Token returns a token that is valid for at least a while yet, making a new
// one when there is none, it is close to expiry, or it was invalidated.
func (s *Source) Token(ctx context.Context) (string, error) {
	if tok, ok := s.cached(); ok {
		return tok, nil
	}
	select {
	case s.sem <- struct{}{}:
	case <-ctx.Done():
		return "", fmt.Errorf("waiting for a Homebridge UI service token: %w", ctx.Err())
	}
	defer func() { <-s.sem }()
	// Another caller may have made one while this one waited.
	if tok, ok := s.cached(); ok {
		return tok, nil
	}

	now := s.now()
	tok, exp, err := s.mint(ctx, now)
	if err != nil {
		return "", fmt.Errorf("making a Homebridge UI service token: %w", err)
	}
	renewAt := exp.Add(-RenewBefore)
	if !renewAt.After(now) {
		// A short-lived token: use it for the first half of its life.
		renewAt = now.Add(exp.Sub(now) / 2)
	}
	s.mu.Lock()
	s.token, s.renewAt = tok, renewAt
	s.mu.Unlock()
	return tok, nil
}

// cached returns the current token if it is not yet due for renewal.
func (s *Source) cached() (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.token != "" && s.now().Before(s.renewAt) {
		return s.token, true
	}
	return "", false
}

// Invalidate drops token if it is the current one, so the next Token call
// makes a new one. It is called when the Homebridge UI refuses a token. A
// token that was already replaced is ignored.
func (s *Source) Invalidate(token string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if token != "" && token == s.token {
		s.token = ""
	}
}
