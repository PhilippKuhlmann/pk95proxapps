package laravel

import (
	"errors"
	"testing"
)

// Values written by Laravel itself are tested in internal/store (compat_test.go).
func TestEncryption(t *testing.T) {
	c, err := NewCrypt(NewAppKey())
	if err != nil {
		t.Fatal(err)
	}
	for _, plain := range []string{"", "Straße äöü", "sechzehn Zeichen", string(make([]byte, 5000))} {
		secret, err := c.Encrypt(plain)
		if err != nil {
			t.Fatal(err)
		}
		if again, err := c.Decrypt(secret); err != nil || again != plain {
			t.Fatalf("%d Zeichen: %v", len(plain), err)
		}
	}
	secret, _ := c.Encrypt("geheim")
	other, _ := NewCrypt(NewAppKey())
	if _, err := other.Decrypt(secret); !errors.Is(err, ErrDecrypt) {
		t.Fatalf("fremder Schlüssel: %v", err)
	}
	for _, broken := range []string{"", "x", secret[:len(secret)-8], "e30="} {
		if _, err := c.Decrypt(broken); err == nil {
			t.Fatalf("%q angenommen", broken)
		}
	}
}

func TestCookieIsBoundToItsName(t *testing.T) {
	c, _ := NewCrypt(NewAppKey())
	v, err := c.EncryptCookie("a", "wert")
	if err != nil {
		t.Fatal(err)
	}
	if plain, err := c.DecryptCookie("a", v); err != nil || plain != "wert" {
		t.Fatalf("%q, %v", plain, err)
	}
	if _, err := c.DecryptCookie("b", v); err == nil {
		t.Fatal("unter anderem Namen angenommen")
	}
}

func TestKeyMustFit(t *testing.T) {
	for _, key := range []string{"", "base64:", "base64:!!", "zu-kurz"} {
		if _, err := NewCrypt(key); err == nil {
			t.Fatalf("%q angenommen", key)
		}
	}
}
