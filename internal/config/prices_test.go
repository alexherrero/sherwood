package config

import (
	"strings"
	"testing"
)

func TestPriceKeysLoad(t *testing.T) {
	data := validSettings + `
prices:
  tiingo_token: "example-tiingo-token"
  twelvedata_api_key: "example-twelvedata-key"
`
	s, err := ParseSettings([]byte(data))
	if err != nil {
		t.Fatal(err)
	}
	if s.Prices.TiingoToken.Reveal() != "example-tiingo-token" || s.Prices.TwelveDataAPIKey.Reveal() != "example-twelvedata-key" {
		t.Error("price keys did not load")
	}
}

func TestPriceKeysOptional(t *testing.T) {
	s, err := ParseSettings([]byte(validSettings))
	if err != nil {
		t.Fatal(err)
	}
	if !s.Prices.TiingoToken.IsZero() || !s.Prices.TwelveDataAPIKey.IsZero() {
		t.Error("absent price keys should be zero")
	}
}

func TestPriceKeyBadTypeNotEchoed(t *testing.T) {
	data := validSettings + `
prices:
  tiingo_token: [planted-value-123]
`
	_, err := ParseSettings([]byte(data))
	if err == nil {
		t.Fatal("a list for a token should be refused")
	}
	if strings.Contains(err.Error(), "planted-value-123") {
		t.Errorf("error repeats the value: %v", err)
	}
}

func TestRetiredStooqKeySaysWhatToDo(t *testing.T) {
	data := validSettings + `
prices:
  tiingo_token: "example-tiingo-token"
  stooq_api_key: "planted-value-456"
`
	_, err := ParseSettings([]byte(data))
	if err == nil {
		t.Fatal("a leftover stooq_api_key should be refused")
	}
	msg := err.Error()
	if !strings.Contains(msg, "prices.stooq_api_key is no longer used") || !strings.Contains(msg, "prices.twelvedata_api_key") {
		t.Errorf("error does not say what to do: %v", err)
	}
	if strings.Contains(msg, "planted-value-456") {
		t.Errorf("error repeats the value: %v", err)
	}
}
