package config

import (
	"strings"
	"testing"
)

func TestSECContactLoads(t *testing.T) {
	s, err := ParseSettings([]byte(validSettings + "research:\n  sec_contact: \"Example Name someone@example.com\"\n"))
	if err != nil {
		t.Fatal(err)
	}
	if s.Research.SECContact != "Example Name someone@example.com" {
		t.Errorf("contact = %q", s.Research.SECContact)
	}
	s, err = ParseSettings([]byte(validSettings))
	if err != nil || s.Research.SECContact != "" {
		t.Errorf("an absent contact should load empty: %v", err)
	}
}

func TestBadSECContactIsRefusedWithoutItsValue(t *testing.T) {
	for _, bad := range []string{
		"planted-no-address",
		"planted@nodot",
		"planted\\tname x@example.com",
		strings.Repeat("planted", 40) + " x@example.com",
	} {
		_, err := ParseSettings([]byte(validSettings + "research:\n  sec_contact: \"" + bad + "\"\n"))
		if err == nil {
			t.Errorf("%q was accepted", bad)
			continue
		}
		if !strings.Contains(err.Error(), "research.sec_contact") || strings.Contains(err.Error(), "planted") {
			t.Errorf("error for %q: %v", bad, err)
		}
	}
}
