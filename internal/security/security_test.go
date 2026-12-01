package security

import "testing"

func TestGuardIPACLAndRateLimit(t *testing.T) {
	g := NewGuard(Config{
		AllowIPs:       []string{"10.0.0.0/8", "127.0.0.1"},
		DenyIPs:        []string{"10.0.0.99"},
		RateLimitRPS:   2,
		RateLimitBurst: 2,
	})

	if ok, reason := g.Allow("10.0.0.99:1234"); ok || reason != "ip_denied" {
		t.Fatalf("expected ip_denied, got ok=%v reason=%q", ok, reason)
	}
	if ok, reason := g.Allow("192.168.1.5:1234"); ok || reason != "ip_not_allowed" {
		t.Fatalf("expected ip_not_allowed, got ok=%v reason=%q", ok, reason)
	}
	if ok, _ := g.Allow("127.0.0.1:1000"); !ok {
		t.Fatal("expected 1st request allowed")
	}
	if ok, _ := g.Allow("127.0.0.1:1001"); !ok {
		t.Fatal("expected 2nd request allowed (burst=2)")
	}
	if ok, reason := g.Allow("127.0.0.1:1002"); ok || reason != "rate_limited" {
		t.Fatalf("expected rate_limited on 3rd request, got ok=%v reason=%q", ok, reason)
	}
}
