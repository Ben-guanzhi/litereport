package auth

import (
	"strings"
	"testing"
)

// TestNewManagerEmptySecretPanics locks in the empty-secret rejection: a
// hardcoded fallback secret would make every deployment share one JWT
// signing key. config.Validate is the primary interceptor; this panic is
// the defense-in-depth for callers that bypass it (found 2026-12-08 security
// audit, fixed per approved option A).
func TestNewManagerEmptySecretPanics(t *testing.T) {
	defer func() {
		r := recover()
		if r == nil {
			t.Fatal("NewManager with empty secret must panic, not fall back to a hardcoded key")
		}
		if msg, ok := r.(string); !ok || !strings.Contains(msg, "secret 为空") {
			t.Fatalf("panic message = %v, want empty-secret message", r)
		}
	}()
	_ = NewManager("", 24, nil, nil)
}

// TestNewManagerAcceptsConfiguredSecret ensures the guard did not overreach:
// a configured secret must construct normally.
func TestNewManagerAcceptsConfiguredSecret(t *testing.T) {
	m := NewManager("configured-test-secret-value", 24, nil, nil)
	if len(m.secret) != len("configured-test-secret-value") {
		t.Fatalf("secret not stored verbatim")
	}
}