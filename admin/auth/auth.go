package auth

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"strings"
	"time"
)

// Manager handles Admin API credential verification and HMAC-SHA256 bearer tokens.
type Manager struct {
	username string
	password string
	secret   []byte
	ttl      time.Duration
}

// NewManager creates an auth Manager. If secret is empty, a random 32-byte key is generated.
func NewManager(username, password, secret string, ttl time.Duration) *Manager {
	if username == "" {
		username = "admin"
	}
	if password == "" {
		password = "admin"
	}
	if ttl <= 0 {
		ttl = 24 * time.Hour
	}
	sec := []byte(secret)
	if len(sec) == 0 {
		sec = make([]byte, 32)
		_, _ = rand.Read(sec)
	}
	return &Manager{
		username: username,
		password: password,
		secret:   sec,
		ttl:      ttl,
	}
}

// Authenticate verifies username/password in constant time and returns a signed token.
func (m *Manager) Authenticate(username, password string) (string, error) {
	uOK := subtle.ConstantTimeCompare([]byte(username), []byte(m.username)) == 1
	pOK := subtle.ConstantTimeCompare([]byte(password), []byte(m.password)) == 1
	if !uOK || !pOK {
		return "", fmt.Errorf("invalid credentials")
	}
	exp := time.Now().Add(m.ttl).Unix()
	payload := base64.RawURLEncoding.EncodeToString([]byte(fmt.Sprintf("%s|%d", username, exp)))
	sig := m.sign(payload)
	return payload + "." + sig, nil
}

// Verify checks a bearer token's signature and expiration, returning the username.
func (m *Manager) Verify(token string) (string, bool) {
	parts := strings.Split(token, ".")
	if len(parts) != 2 {
		return "", false
	}
	expected := m.sign(parts[0])
	if subtle.ConstantTimeCompare([]byte(parts[1]), []byte(expected)) != 1 {
		return "", false
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return "", false
	}
	fields := strings.Split(string(raw), "|")
	if len(fields) != 2 {
		return "", false
	}
	var exp int64
	if _, err := fmt.Sscanf(fields[1], "%d", &exp); err != nil || time.Now().Unix() > exp {
		return "", false
	}
	return fields[0], true
}

func (m *Manager) sign(payload string) string {
	mac := hmac.New(sha256.New, m.secret)
	mac.Write([]byte(payload))
	return hex.EncodeToString(mac.Sum(nil))
}
