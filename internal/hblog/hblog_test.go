package hblog

import (
	"reflect"
	"strings"
	"testing"
)

func TestStripANSI(t *testing.T) {
	tests := []struct {
		name, in, want string
	}{
		{"plain", "hello", "hello"},
		{"colour", "\x1b[31mred\x1b[39m text", "red text"},
		{"multi code", "\x1b[1;33mwarn\x1b[0m", "warn"},
		{"erase and cursor", "\x1b[2K\x1b[1Gprogress", "progress"},
		{"reset only", "a\x1b[mb", "ab"},
		{"bare escape kept", "a\x1bb", "a\x1bb"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := StripANSI(tt.in); got != tt.want {
				t.Errorf("StripANSI(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

func TestLines(t *testing.T) {
	tests := []struct {
		name      string
		text      string
		truncated bool
		want      []string
	}{
		{"empty", "", false, []string{}},
		{"trailing newline dropped", "a\nb\n", false, []string{"a", "b"}},
		{"no trailing newline", "a\nb", false, []string{"a", "b"}},
		{"only last empty line dropped", "a\n\nb\n\n", false, []string{"a", "", "b", ""}},
		{"crlf", "a\r\nb\r\n", false, []string{"a", "b"}},
		{"mixed endings", "a\r\nb\nc", false, []string{"a", "b", "c"}},
		{"truncated drops partial first", "tail of earlier\nfull 1\nfull 2\n", true, []string{"full 1", "full 2"}},
		{"truncated single line", "partial\n", true, []string{}},
		{"truncated empty", "", true, []string{}},
		{"ansi kept", "\x1b[31mred\x1b[39m\n", false, []string{"\x1b[31mred\x1b[39m"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := Lines(tt.text, tt.truncated)
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("Lines(%q, %v) = %q, want %q", tt.text, tt.truncated, got, tt.want)
			}
		})
	}
}

func TestMaskSecrets(t *testing.T) {
	const R = Redacted
	tests := []struct {
		name, in, want string
	}{
		// Key/value pairs, unquoted.
		{"key=value", "password=hunter22 next", "password=" + R + " next"},
		{"key: value", "apiKey: abc123 rest", "apiKey: " + R + " rest"},
		{"spaces around separator", "token = abc", "token = " + R},
		{"prefix and suffix in key", "mqttPassword=x1&user=bob", "mqttPassword=" + R + "&user=bob"},
		{"client_secret", "client_secret=s3cr3t;", "client_secret=" + R + ";"},
		{"api-key dashed", "api-key=k", "api-key=" + R},
		{"private_key", "private_key: pem", "private_key: " + R},
		{"credential", "credentials=abc,other", "credentials=" + R + ",other"},
		{"passphrase", "Passphrase=open", "Passphrase=" + R},
		{"passwd", "PASSWD:x", "PASSWD:" + R},
		{"dotted key", "auth.token=abc", "auth.token=" + R},
		{"query string", "/cb?access_token=abc&state=1", "/cb?access_token=" + R + "&state=1"},

		// Key/value pairs, quoted.
		{"json double quotes", `{"password": "hunter2", "user": "bob"}`, `{"password": "` + R + `", "user": "bob"}`},
		{"json no space", `{"accessToken":"abc"}`, `{"accessToken":"` + R + `"}`},
		{"single quotes", `{'secret': 'abc'}`, `{'secret': '` + R + `'}`},
		{"quoted key bare value", `"pin_token": 1234,`, `"pin_token": ` + R + `,`},
		{"bare key quoted value", `token="abc"`, `token="` + R + `"`},
		{"bare key single-quoted value", `token='abc'`, `token='` + R + `'`},
		{"mismatched key quotes", `"password': x`, `"password': x`},
		{"unclosed value quote", `password="abc def`, `password="abc def`},
		{"value with space not masked", `"apiKey": "abc def"`, `"apiKey": "abc def"`},
		{"unterminated key quote masks bare pair", `"password: x`, `"password: ` + R},
		{"several pairs", "user=a password=b token=c", "user=a password=" + R + " token=" + R},

		// Token counts are not secrets.
		{"maxOutputTokens", "maxOutputTokens: 4096", "maxOutputTokens: 4096"},
		{"contextTokens json", `"contextTokens": 200000`, `"contextTokens": 200000`},
		{"inputTokens", "inputTokens=12 outputTokens=34 totalTokens=46", "inputTokens=12 outputTokens=34 totalTokens=46"},
		{"min tokens", "min_tokens=1", "min_tokens=1"},
		{"tokens but not a count", "refreshTokens=abc", "refreshTokens=" + R},
		{"count key next to a secret", "maxTokens=5 token=abc", "maxTokens=5 token=" + R},

		// Shapes.
		{"bearer", "Authorization: Bearer abcdefgh12345678", "Authorization: Bearer " + R},
		{"basic", "Basic dXNlcjpwYXNzd29yZA==", "Basic " + R},
		{"bearer too short", "Bearer abc", "Bearer abc"},
		{"sk key", "key sk-ant-abcdefghijklmnop0123 used", "key " + R + " used"},
		{"sk too short", "sk-short", "sk-short"},
		{"hbg token", "using hbg_abcdef123456", "using " + R},
		{"google key", "AIzaSyA1234567890abcdefghijklmnopqrstu", R},
		{"jwt", "jwt eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.abcdefghijk end", "jwt " + R + " end"},
		{"not a word boundary", "xsk-abcdefghijklmnopqrstu", "xsk-abcdefghijklmnopqrstu"},

		// Nothing to mask.
		{"plain log", "[Hue] Light turned on", "[Hue] Light turned on"},
		{"secret word without value", "the token expired", "the token expired"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := MaskSecrets(tt.in); got != tt.want {
				t.Errorf("MaskSecrets(%q)\n got  %q\n want %q", tt.in, got, tt.want)
			}
		})
	}
}

func TestMaskSecretsIdempotent(t *testing.T) {
	in := `password=x Bearer abcdefgh12345678 {"token": "y"}`
	once := MaskSecrets(in)
	if twice := MaskSecrets(once); twice != once {
		t.Errorf("second pass changed %q to %q", once, twice)
	}
	if strings.Contains(once, "abcdefgh") {
		t.Errorf("bearer credential leaked: %q", once)
	}
}
