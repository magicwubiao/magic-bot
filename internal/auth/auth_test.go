package auth

import (
	"strings"
	"testing"
)

func TestPasswordHashAndVerify(t *testing.T) {
	h, err := HashPassword("correct horse battery")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(h, "pbkdf2-sha256$") {
		t.Fatalf("hash = %q", h)
	}
	if !VerifyPassword("correct horse battery", h) {
		t.Fatal("correct password rejected")
	}
	if VerifyPassword("wrong password", h) {
		t.Fatal("wrong password accepted")
	}
	h2, _ := HashPassword("correct horse battery")
	if h == h2 {
		t.Fatal("hashes should use unique salts")
	}
	for _, bad := range []string{"", "x", "pbkdf2-sha256$abc$xx$yy", "md5$1$2$3"} {
		if VerifyPassword("x", bad) {
			t.Fatalf("malformed hash %q accepted", bad)
		}
	}
}

func TestPasswordPolicy(t *testing.T) {
	if ValidatePassword("short") == nil {
		t.Fatal("short password accepted")
	}
	if ValidatePassword(strings.Repeat("a", 129)) == nil {
		t.Fatal("long password accepted")
	}
	if err := ValidatePassword("longenough"); err != nil {
		t.Fatal(err)
	}
}

func TestTokenAndAPIKey(t *testing.T) {
	tok, err := NewToken(32)
	if err != nil || len(tok) < 40 {
		t.Fatalf("token = %q err=%v", tok, err)
	}
	tok2, _ := NewToken(32)
	if tok == tok2 {
		t.Fatal("tokens should be unique")
	}
	key, prefix, hash, err := GenerateAPIKey()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(key, "mb_") || !strings.HasPrefix(key, prefix) || len(prefix) != len("mb_")+8 {
		t.Fatalf("key=%q prefix=%q", key, prefix)
	}
	if hash != HashToken(key) || len(hash) != 64 {
		t.Fatalf("hash = %q", hash)
	}
	if !IsUserAPIKey(key) || IsUserAPIKey("mb_short") || IsUserAPIKey("sk-other") {
		t.Fatal("IsUserAPIKey classification wrong")
	}
	k2, _, _, _ := GenerateAPIKey()
	if k2 == key {
		t.Fatal("api keys should be unique")
	}
}

func TestEmailHelpers(t *testing.T) {
	if NormalizeEmail("  Alice@Example.COM ") != "alice@example.com" {
		t.Fatal("normalize failed")
	}
	for _, ok := range []string{"a@b.co", "first.last+tag@sub.example.com"} {
		if !ValidEmail(ok) {
			t.Fatalf("%q should be valid", ok)
		}
	}
	for _, bad := range []string{"", "a", "a@b", "@b.com", "a@b@c.com", "a b@c.com", "a@b.com\n"} {
		if ValidEmail(bad) {
			t.Fatalf("%q should be invalid", bad)
		}
	}
}
