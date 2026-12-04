package auth

import (
	"crypto/sha256"
	"crypto/subtle"
)

// static accepts one token, stored only as its hash.
type static struct {
	principal Principal
	hash      [sha256.Size]byte
	empty     bool // the configured token was empty: match nothing
}

func newStatic(name string, scope Scope, token string) *static {
	return &static{
		principal: Principal{Name: name, Scope: scope},
		hash:      sha256.Sum256([]byte(token)),
		empty:     token == "",
	}
}

// Authenticate compares the hash of token with the stored hash in constant
// time. Comparing hashes rather than tokens means the time taken does not
// depend on either token's length.
func (s *static) Authenticate(token string) (Principal, bool) {
	h := sha256.Sum256([]byte(token))
	eq := subtle.ConstantTimeCompare(h[:], s.hash[:]) == 1
	if !eq || token == "" || s.empty {
		return Principal{}, false
	}
	return s.principal, true
}

// Multi returns an Authenticator that asks each of as in turn and returns
// the principal from the first one that accepts the token. Every
// authenticator is asked, even after a match, so the time taken does not
// reveal which one matched. Nil authenticators are skipped. With none, it
// accepts nothing.
func Multi(as ...Authenticator) Authenticator {
	list := make([]Authenticator, 0, len(as))
	for _, a := range as {
		if a != nil {
			list = append(list, a)
		}
	}
	return multi(list)
}

type multi []Authenticator

func (m multi) Authenticate(token string) (Principal, bool) {
	var (
		found Principal
		ok    bool
	)
	for _, a := range m {
		p, match := a.Authenticate(token)
		if match && !ok {
			found, ok = p, true
		}
	}
	return found, ok
}
