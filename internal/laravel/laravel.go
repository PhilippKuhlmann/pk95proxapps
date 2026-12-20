// Package laravel reads and writes what PK95 ProxApps 1.x (Laravel) left in its database and in the
// browsers: values encrypted with the APP_KEY and the "Angemeldet bleiben" cookie. New values are
// written in the same format, so going back to 1.x stays possible.
package laravel

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// RememberCookie is the name Laravel gives the "Angemeldet bleiben" cookie of the web guard.
const RememberCookie = "remember_web_59ba36addc2b2f9401580f014c7f58ea4e30989d"

// ErrDecrypt says that a value was not encrypted with this key or was changed. It names no details.
var ErrDecrypt = errors.New("der Wert lässt sich mit diesem Schlüssel nicht entschlüsseln")

// Crypt is Laravel's encrypter: AES-256-CBC, authenticated with HMAC-SHA256.
type Crypt struct {
	key    []byte
	appKey string // as configured: Laravel uses the text itself for the hash in the remember cookie
}

// NewCrypt takes the APP_KEY as Core stores it: "base64:" and 32 bytes.
func NewCrypt(appKey string) (*Crypt, error) {
	appKey = strings.TrimSpace(appKey)
	key := []byte(appKey)
	if encoded, ok := strings.CutPrefix(appKey, "base64:"); ok {
		decoded, err := base64.StdEncoding.DecodeString(encoded)
		if err != nil {
			return nil, errors.New("APP_KEY ist kein gültiges Base64")
		}
		key = decoded
	}
	if len(key) != 32 {
		return nil, fmt.Errorf("APP_KEY muss 32 Byte lang sein, nicht %d", len(key))
	}
	return &Crypt{key: key, appKey: appKey}, nil
}

// NewAppKey creates an APP_KEY.
func NewAppKey() string {
	key := make([]byte, 32)
	rand.Read(key) // never fails
	return "base64:" + base64.StdEncoding.EncodeToString(key)
}

// Derive returns a key for another purpose, so that no signature can stand in for another.
func (c *Crypt) Derive(purpose string) []byte {
	mac := hmac.New(sha256.New, c.key)
	mac.Write([]byte("pk95proxapps:" + purpose))
	return mac.Sum(nil)
}

type payload struct {
	IV    string `json:"iv"`
	Value string `json:"value"`
	MAC   string `json:"mac"`
	Tag   string `json:"tag"`
}

func (c *Crypt) mac(p payload) string {
	mac := hmac.New(sha256.New, c.key)
	mac.Write([]byte(p.IV + p.Value))
	return hex.EncodeToString(mac.Sum(nil))
}

// Encrypt is Crypt::encryptString.
func (c *Crypt) Encrypt(plain string) (string, error) {
	block, err := aes.NewCipher(c.key)
	if err != nil {
		return "", err
	}
	iv := make([]byte, aes.BlockSize)
	rand.Read(iv)
	pad := aes.BlockSize - len(plain)%aes.BlockSize
	data := append([]byte(plain), bytes.Repeat([]byte{byte(pad)}, pad)...)
	cipher.NewCBCEncrypter(block, iv).CryptBlocks(data, data)

	p := payload{IV: base64.StdEncoding.EncodeToString(iv), Value: base64.StdEncoding.EncodeToString(data)}
	p.MAC = c.mac(p)
	encoded, err := json.Marshal(p)
	if err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(encoded), nil
}

// Decrypt is Crypt::decryptString.
func (c *Crypt) Decrypt(value string) (string, error) {
	raw, err := base64.StdEncoding.DecodeString(value)
	if err != nil {
		return "", ErrDecrypt
	}
	var p payload
	if json.Unmarshal(raw, &p) != nil || !hmac.Equal([]byte(c.mac(p)), []byte(p.MAC)) {
		return "", ErrDecrypt
	}
	iv, err1 := base64.StdEncoding.DecodeString(p.IV)
	data, err2 := base64.StdEncoding.DecodeString(p.Value)
	if err1 != nil || err2 != nil || len(iv) != aes.BlockSize || len(data) == 0 || len(data)%aes.BlockSize != 0 {
		return "", ErrDecrypt
	}
	block, err := aes.NewCipher(c.key)
	if err != nil {
		return "", err
	}
	cipher.NewCBCDecrypter(block, iv).CryptBlocks(data, data)
	pad := int(data[len(data)-1])
	if pad == 0 || pad > aes.BlockSize || !bytes.HasSuffix(data, bytes.Repeat([]byte{byte(pad)}, pad)) {
		return "", ErrDecrypt
	}
	return string(data[:len(data)-pad]), nil
}

func (c *Crypt) cookiePrefix(name string) string {
	mac := hmac.New(sha1.New, c.key)
	mac.Write([]byte(name + "v2"))
	return hex.EncodeToString(mac.Sum(nil)) + "|"
}

// EncryptCookie binds the value to the cookie's name, like Laravel's EncryptCookies.
func (c *Crypt) EncryptCookie(name, value string) (string, error) {
	return c.Encrypt(c.cookiePrefix(name) + value)
}

// DecryptCookie refuses a value that belongs to another cookie.
func (c *Crypt) DecryptCookie(name, value string) (string, error) {
	plain, err := c.Decrypt(value)
	if err != nil {
		return "", err
	}
	plain, ok := strings.CutPrefix(plain, c.cookiePrefix(name))
	if !ok {
		return "", ErrDecrypt
	}
	return plain, nil
}

// Recaller is the content of the "Angemeldet bleiben" cookie: "id|token|hash of the password hash".
// The hash ends the cookie when the password changes.
type Recaller struct {
	UserID int64
	token  string
	hash   string
}

func (c *Crypt) passwordHashForCookie(passwordHash string) string {
	mac := hmac.New(sha256.New, []byte(c.appKey))
	mac.Write([]byte(passwordHash))
	return hex.EncodeToString(mac.Sum(nil))
}

// NewRecaller is the encrypted cookie for a user.
func (c *Crypt) NewRecaller(userID int64, rememberToken, passwordHash string) (string, error) {
	return c.EncryptCookie(RememberCookie,
		strconv.FormatInt(userID, 10)+"|"+rememberToken+"|"+c.passwordHashForCookie(passwordHash))
}

// ReadRecaller takes the cookie apart; whether it is valid only Matches says.
func (c *Crypt) ReadRecaller(cookie string) (Recaller, bool) {
	value, err := c.DecryptCookie(RememberCookie, cookie)
	if err != nil {
		return Recaller{}, false
	}
	parts := strings.SplitN(value, "|", 3)
	if len(parts) != 3 || parts[1] == "" || parts[2] == "" {
		return Recaller{}, false
	}
	id, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil || id <= 0 {
		return Recaller{}, false
	}
	return Recaller{UserID: id, token: parts[1], hash: parts[2]}, true
}

// Matches compares with the user's current remember_token and password hash.
func (c *Crypt) Matches(r Recaller, rememberToken, passwordHash string) bool {
	if rememberToken == "" || passwordHash == "" {
		return false
	}
	token := hmac.Equal([]byte(r.token), []byte(rememberToken))
	hash := hmac.Equal([]byte(r.hash), []byte(c.passwordHashForCookie(passwordHash)))
	return token && hash
}
