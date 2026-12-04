package auth

import "testing"

func TestStatic(t *testing.T) {
	const secret = "s3cret-token"
	tests := []struct {
		name       string
		configured string
		presented  string
		want       bool
	}{
		{name: "right token", configured: secret, presented: secret, want: true},
		{name: "wrong token", configured: secret, presented: "other", want: false},
		{name: "prefix of token", configured: secret, presented: secret[:5], want: false},
		{name: "token with suffix", configured: secret, presented: secret + "x", want: false},
		{name: "empty presented", configured: secret, presented: "", want: false},
		{name: "empty configured, empty presented", configured: "", presented: "", want: false},
		{name: "empty configured, other presented", configured: "", presented: "x", want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a := NewStatic("env", ScopeAdmin, tt.configured)
			p, ok := a.Authenticate(tt.presented)
			if ok != tt.want {
				t.Fatalf("Authenticate ok = %v, want %v", ok, tt.want)
			}
			want := Principal{}
			if tt.want {
				want = Principal{Name: "env", Scope: ScopeAdmin}
			}
			if p != want {
				t.Errorf("principal = %+v, want %+v", p, want)
			}
		})
	}
}

// countingAuth records how often it is asked.
type countingAuth struct {
	token string
	p     Principal
	calls int
}

func (c *countingAuth) Authenticate(tok string) (Principal, bool) {
	c.calls++
	if tok != "" && tok == c.token {
		return c.p, true
	}
	return Principal{}, false
}

func TestMulti(t *testing.T) {
	newSet := func() (*countingAuth, *countingAuth, *countingAuth) {
		return &countingAuth{token: "a", p: Principal{Name: "first", Scope: ScopeAdmin}},
			&countingAuth{token: "b", p: Principal{Name: "second", Scope: ScopeRead}},
			&countingAuth{token: "a", p: Principal{Name: "third", Scope: ScopeControl}}
	}
	tests := []struct {
		name     string
		token    string
		wantName string
		wantOK   bool
	}{
		{name: "first match wins", token: "a", wantName: "first", wantOK: true},
		{name: "later match", token: "b", wantName: "second", wantOK: true},
		{name: "no match", token: "c", wantOK: false},
		{name: "empty token", token: "", wantOK: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a1, a2, a3 := newSet()
			m := Multi(a1, nil, a2, a3)
			p, ok := m.Authenticate(tt.token)
			if ok != tt.wantOK || p.Name != tt.wantName {
				t.Errorf("Authenticate = %+v, %v; want name %q, %v", p, ok, tt.wantName, tt.wantOK)
			}
			for i, a := range []*countingAuth{a1, a2, a3} {
				if a.calls != 1 {
					t.Errorf("authenticator %d asked %d times, want 1", i+1, a.calls)
				}
			}
		})
	}
}

func TestMultiEmpty(t *testing.T) {
	if _, ok := Multi().Authenticate("x"); ok {
		t.Error("empty Multi accepted a token")
	}
}

func TestMultiWithStaticAndStore(t *testing.T) {
	st, err := OpenStore(t.TempDir() + "/tokens.json")
	if err != nil {
		t.Fatal(err)
	}
	fileTok, err := st.Add("laptop", ScopeRead)
	if err != nil {
		t.Fatal(err)
	}
	m := Multi(NewStatic("env", ScopeAdmin, "env-token"), st)
	if p, ok := m.Authenticate("env-token"); !ok || p.Name != "env" || p.Scope != ScopeAdmin {
		t.Errorf("env token: %+v, %v", p, ok)
	}
	if p, ok := m.Authenticate(fileTok); !ok || p.Name != "laptop" || p.Scope != ScopeRead {
		t.Errorf("file token: %+v, %v", p, ok)
	}
	if _, ok := m.Authenticate("nope"); ok {
		t.Error("unknown token accepted")
	}
}
