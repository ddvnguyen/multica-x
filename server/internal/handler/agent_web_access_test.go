package handler

import (
	"os"
	"strings"
	"testing"
)

func TestNormalizeHostStrict(t *testing.T) {
	cases := []struct {
		in   string
		ok   bool
		want string
	}{
		{"dsh-z", true, "dsh-z"},
		{"DSH-Z.DDVNGUYEN.COM", true, "dsh-z.ddvnguyen.com"},
		{"https://dsh-z.ddvnguyen.com/", false, ""},
		{"dsh-z.ddvnguyen.com:8443", false, ""},
		{"dsh-z.ddvnguyen.com/path", false, ""},
		{"user@dsh-z.ddvnguyen.com", false, ""},
		{"dsh-z.evil.com", true, "dsh-z.evil.com"},
		{"", false, ""},
	}
	for _, c := range cases {
		got, ok := normalizeHost(c.in)
		if ok != c.ok || got != c.want {
			t.Errorf("normalizeHost(%q) = (%q,%v), want (%q,%v)", c.in, got, ok, c.want, c.ok)
		}
	}
}

func TestIsHostAllowedStrict(t *testing.T) {
	os.Setenv("MULTICA_AGENT_WEB_ACCESS_ALLOWLIST", "dsh-z,basalt")
	defer os.Unsetenv("MULTICA_AGENT_WEB_ACCESS_ALLOWLIST")
	os.Setenv("MULTICA_AGENT_WEB_ACCESS_BASE_DOMAIN", "ddvnguyen.com")
	defer os.Unsetenv("MULTICA_AGENT_WEB_ACCESS_BASE_DOMAIN")

	if !isHostAllowed("dsh-z") {
		t.Error("short allowlisted host should be allowed")
	}
	if !isHostAllowed("dsh-z.ddvnguyen.com") {
		t.Error("allowlisted full host should be allowed")
	}
	if isHostAllowed("dsh-z.evil.com") {
		t.Error("suffix bypass must be rejected")
	}
	if isHostAllowed("basalt.evil.com") {
		t.Error("suffix bypass must be rejected")
	}
	if isHostAllowed("evil.com") {
		t.Error("non-allowlisted host must be rejected")
	}
	// base domain unset -> full hostnames not allowed
	os.Unsetenv("MULTICA_AGENT_WEB_ACCESS_BASE_DOMAIN")
	if isHostAllowed("dsh-z.ddvnguyen.com") {
		t.Error("without base domain, full hostname must be rejected (fail closed)")
	}
	if !isHostAllowed("dsh-z") {
		t.Error("short name still allowed")
	}
	_ = strings.ToLower
}
