package hbui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"time"
)

// TokenSource supplies the bearer tokens the client sends to the Homebridge
// UI. Implementations must be safe for concurrent use.
//
// Token returns the token to use now, obtaining a new one if needed. Its
// errors must not contain credentials (the client scrubs the tokens it has
// sent, but cannot know a source's other secrets).
//
// Invalidate reports that the Homebridge UI refused token (answered 401).
// The source should hand out a different token on the next call to Token.
// A token that has already been replaced must be ignored, so that many
// requests refused with the same token cause a single renewal. A source that
// cannot renew may ignore Invalidate; the client then does not retry.
//
// The client logs in with a username and password through a built-in
// source when Config.TokenSource is nil. Package uitoken provides sources
// for service tokens.
type TokenSource interface {
	Token(ctx context.Context) (string, error)
	Invalidate(token string)
}

// refusedLoginPause is how long the client waits after the Homebridge UI
// refused its username and password before it tries again. The UI locks a
// username and address out after 10 failures in 5 minutes; one attempt per
// window never adds up to that.
const refusedLoginPause = 5 * time.Minute

// loginSource is the TokenSource for username and password: it logs in
// through POST /api/auth/login and renews an invalidated session through
// POST /api/auth/refresh, falling back to a new login. Concurrent callers
// share one renewal.
type loginSource struct {
	c                  *Client
	username, password string
	now                func() time.Time

	mu sync.Mutex
	// token is the current session token; stale marks it refused, kept so
	// the renewal can try to refresh it.
	token   string
	stale   bool
	renewal *renewal
	// refused is the error of a login the Homebridge UI refused, and
	// refusedAt when that happened. No login is tried for refusedLoginPause.
	refused   error
	refusedAt time.Time
}

// renewal is an in-flight login or refresh shared by concurrent callers.
type renewal struct {
	done chan struct{}
	err  error
}

func newLoginSource(c *Client, username, password string) *loginSource {
	return &loginSource{c: c, username: username, password: password, now: time.Now}
}

// current returns the session token, valid or not, for scrubbing.
func (s *loginSource) current() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.token
}

// Token returns the session token, logging in or renewing first when there
// is none or it was refused.
func (s *loginSource) Token(ctx context.Context) (string, error) {
	for {
		s.mu.Lock()
		if s.token != "" && !s.stale {
			tok := s.token
			s.mu.Unlock()
			return tok, nil
		}
		r := s.renewal
		if r == nil {
			if s.refused != nil {
				if wait := refusedLoginPause - s.now().Sub(s.refusedAt); wait > 0 {
					err := fmt.Errorf("not logging in to Homebridge again for %s, to avoid locking the account out: %w", wait.Round(time.Second), s.refused)
					s.mu.Unlock()
					return "", err
				}
			}
			r = &renewal{done: make(chan struct{})}
			s.renewal = r
			old := ""
			if s.stale {
				old = s.token
			}
			// The renewal outlives a caller that gives up, since others may
			// be waiting on it; each of its requests is still bounded by the
			// client timeout.
			go s.run(context.WithoutCancel(ctx), r, old)
		}
		s.mu.Unlock()
		select {
		case <-r.done:
			if r.err != nil {
				return "", r.err
			}
		case <-ctx.Done():
			return "", fmt.Errorf("waiting for the Homebridge login: %w", ctx.Err())
		}
	}
}

// Invalidate marks token refused if it is still the session token.
func (s *loginSource) Invalidate(token string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if token != "" && token == s.token {
		s.stale = true
	}
}

// run renews the session: a refresh of old when there is one, else (or when
// the refresh fails) a full login.
func (s *loginSource) run(ctx context.Context, r *renewal, old string) {
	token, err := "", error(nil)
	if old != "" {
		token, err = s.refresh(ctx, old)
	}
	refused := false
	if old == "" || err != nil {
		token, err = s.login(ctx)
		refused = loginRefused(err)
	}
	s.mu.Lock()
	if err == nil {
		s.token, s.stale = token, false
		s.refused = nil
	} else if refused {
		s.refused, s.refusedAt = err, s.now()
	}
	r.err = err
	s.renewal = nil
	s.mu.Unlock()
	close(r.done)
}

// loginRefused reports whether the Homebridge UI turned the login down (wrong
// credentials, a missing user, or a lockout), as opposed to being unreachable.
func loginRefused(err error) bool {
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		return false
	}
	switch apiErr.Status {
	case http.StatusUnauthorized, http.StatusForbidden, http.StatusTooManyRequests:
		return true
	}
	return false
}

type tokenResponse struct {
	AccessToken string `json:"access_token"`
}

func (s *loginSource) login(ctx context.Context) (string, error) {
	const path = "/api/auth/login"
	body, err := json.Marshal(map[string]string{"username": s.username, "password": s.password})
	if err != nil {
		return "", fmt.Errorf("hbui: cannot encode login request: %w", err)
	}
	token, err := s.tokenRequest(ctx, path, body, "")
	if err != nil {
		return "", fmt.Errorf("logging in to Homebridge: %w", err)
	}
	return token, nil
}

func (s *loginSource) refresh(ctx context.Context, old string) (string, error) {
	return s.tokenRequest(ctx, "/api/auth/refresh", []byte("{}"), old)
}

func (s *loginSource) tokenRequest(ctx context.Context, path string, body []byte, bearer string) (string, error) {
	c := s.c
	resp, err := c.send(ctx, http.MethodPost, path, body, bearer)
	if err != nil {
		return "", err
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return "", c.apiError(resp, http.MethodPost, path)
	}
	defer func() { _ = resp.Body.Close() }()
	var tr tokenResponse
	if err := c.decode(ctx, resp, http.MethodPost, path, &tr); err != nil {
		return "", err
	}
	if tr.AccessToken == "" {
		return "", fmt.Errorf("no access_token in the Homebridge answer to POST %s", path)
	}
	return tr.AccessToken, nil
}
