package auth

import (
	"testing"
	"time"
)

func TestAuthAuthenticateAndVerify(t *testing.T) {
	m := NewManager("admin", "secret123", "fixed-test-secret", time.Hour)

	if _, err := m.Authenticate("admin", "wrong"); err == nil {
		t.Fatal("expected error for wrong password")
	}

	tok, err := m.Authenticate("admin", "secret123")
	if err != nil {
		t.Fatalf("unexpected auth error: %v", err)
	}
	user, ok := m.Verify(tok)
	if !ok || user != "admin" {
		t.Fatalf("expected valid admin token, got ok=%v user=%q", ok, user)
	}
	if _, ok := m.Verify(tok + "tamper"); ok {
		t.Fatal("expected tampered token to fail")
	}
}
