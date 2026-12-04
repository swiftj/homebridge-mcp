// Package uitoken makes service tokens for the Homebridge UI.
//
// The Homebridge UI has no API keys. Besides its login tokens it accepts
// service tokens: short-lived HS256 JWTs that a program on the same host
// signs itself with the key the UI keeps in <storage>/.uix-secrets. A
// service token carries these claims:
//
//   - service: a non-empty name for the caller; its presence marks the token
//     as a service token, which the UI does not tie to any user account
//   - instanceId: the SHA-256 of the key, as lowercase hex
//   - admin: whether the token may use administrator routes
//   - iat and exp: issued-at and expiry, at most 300 seconds apart
//
// Mint signs one token. A Source hands tokens to the Homebridge UI client,
// minting a new one shortly before the current one expires; it implements
// the hbui.TokenSource interface without importing hbui.
package uitoken

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"strings"
	"time"
)

// MaxTTL is the longest lifetime the Homebridge UI accepts for a service
// token, from iat to exp.
const MaxTTL = 5 * time.Minute

// maxSecretsFile bounds how much of the key file is read. The real file is
// well under 100 bytes.
const maxSecretsFile = 64 << 10

// ReadSecret reads the Homebridge UI's signing key from a .uix-secrets file
// (JSON with a "secretKey" string). Errors name the file but never contain
// any of its content.
func ReadSecret(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		if errors.Is(err, fs.ErrPermission) {
			return "", fmt.Errorf("cannot read the Homebridge UI key file %s: permission denied (the Homebridge UI keeps it readable by its owner only)", path)
		}
		if errors.Is(err, fs.ErrNotExist) {
			return "", fmt.Errorf("the Homebridge UI key file %s does not exist", path)
		}
		return "", fmt.Errorf("cannot open the Homebridge UI key file: %w", err)
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, maxSecretsFile+1))
	if err != nil {
		return "", fmt.Errorf("cannot read the Homebridge UI key file %s: %w", path, err)
	}
	if len(data) > maxSecretsFile {
		return "", fmt.Errorf("the Homebridge UI key file %s is larger than %d KiB", path, maxSecretsFile>>10)
	}
	var secrets struct {
		SecretKey *string `json:"secretKey"`
	}
	// The decoder's own messages can quote bits of the file, so they are not
	// passed on.
	if err := json.Unmarshal(data, &secrets); err != nil {
		return "", fmt.Errorf("the Homebridge UI key file %s is not a JSON object with a secretKey string", path)
	}
	if secrets.SecretKey == nil {
		return "", fmt.Errorf("the Homebridge UI key file %s has no secretKey", path)
	}
	if *secrets.SecretKey == "" {
		return "", fmt.Errorf("the Homebridge UI key file %s has an empty secretKey", path)
	}
	return *secrets.SecretKey, nil
}

// InstanceID returns the instanceId claim the Homebridge UI expects for
// tokens signed with secretKey: the SHA-256 of the key as lowercase hex.
func InstanceID(secretKey string) string {
	sum := sha256.Sum256([]byte(secretKey))
	return hex.EncodeToString(sum[:])
}

// claims is the payload of a service token, in a fixed field order.
type claims struct {
	Service    string `json:"service"`
	InstanceID string `json:"instanceId"`
	Admin      bool   `json:"admin"`
	IssuedAt   int64  `json:"iat"`
	Expires    int64  `json:"exp"`
}

// jwtHeader is the encoded header of every token: {"alg":"HS256","typ":"JWT"}.
var jwtHeader = base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"HS256","typ":"JWT"}`))

// Mint returns a service token signed with secretKey, issued at now and
// valid for ttl. service names the caller and must not be blank; admin asks
// for administrator access. ttl must be at least one second and at most
// MaxTTL. Errors never contain the key.
func Mint(secretKey, service string, admin bool, ttl time.Duration, now time.Time) (string, error) {
	if secretKey == "" {
		return "", errors.New("uitoken: the signing key is empty")
	}
	if strings.TrimSpace(service) == "" {
		return "", errors.New("uitoken: the service name must not be blank")
	}
	if ttl < time.Second {
		return "", fmt.Errorf("uitoken: token lifetime must be at least 1s, got %s", ttl)
	}
	if ttl > MaxTTL {
		return "", fmt.Errorf("uitoken: token lifetime must be at most %s (the Homebridge UI refuses longer ones), got %s", MaxTTL, ttl)
	}
	iat := now.Unix()
	payload, err := json.Marshal(claims{
		Service:    service,
		InstanceID: InstanceID(secretKey),
		Admin:      admin,
		IssuedAt:   iat,
		// Computed from iat, so exp - iat never exceeds ttl after rounding.
		Expires: iat + int64(ttl/time.Second),
	})
	if err != nil {
		return "", fmt.Errorf("uitoken: cannot encode the claims: %w", err)
	}
	signingInput := jwtHeader + "." + base64.RawURLEncoding.EncodeToString(payload)
	mac := hmac.New(sha256.New, []byte(secretKey))
	mac.Write([]byte(signingInput))
	return signingInput + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil)), nil
}

// Expiry returns the exp claim of a JWT without checking its signature. It
// is for scheduling renewals of a token this program obtained itself, never
// for deciding whether to trust one. Errors never contain the token.
func Expiry(token string) (time.Time, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return time.Time{}, errors.New("not a JWT (expected three dot-separated parts)")
	}
	for _, p := range parts {
		if p == "" || strings.Trim(p, "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_") != "" {
			return time.Time{}, errors.New("not a JWT (a part is empty or not base64url)")
		}
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return time.Time{}, errors.New("not a JWT (the payload is not base64url)")
	}
	var c struct {
		Exp *json.Number `json:"exp"`
	}
	if err := json.Unmarshal(payload, &c); err != nil {
		return time.Time{}, errors.New("not a JWT (the payload is not a JSON object)")
	}
	if c.Exp == nil {
		return time.Time{}, errors.New("the token has no exp claim")
	}
	exp, err := c.Exp.Int64()
	if err != nil {
		return time.Time{}, errors.New("the token's exp claim is not a whole number of seconds")
	}
	return time.Unix(exp, 0), nil
}
