package config

import (
	"crypto/rand"
	"encoding/base64"
	"errors"
	"os"
	"strings"

	"golang.org/x/crypto/nacl/secretbox"

	"github.com/goragodwiriya/filebridge/internal/i18n"
)

// Crypto seals secrets with NaCl secretbox (XSalsa20-Poly1305, the same
// construction as libsodium's crypto_secretbox): "v1:" + base64(nonce || box).
type Crypto struct {
	key [32]byte
}

// LoadCrypto reads the key file, creating one (0600) on first run.
func LoadCrypto(file string) (*Crypto, error) {
	if raw, err := os.ReadFile(file); err == nil {
		if key, ok := decodeKey(string(raw)); ok {
			return &Crypto{key: key}, nil
		}
		return nil, errors.New(i18n.T("err.secret_key"))
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	c := &Crypto{}
	if _, err := rand.Read(c.key[:]); err != nil {
		return nil, err
	}
	content := base64.StdEncoding.EncodeToString(c.key[:]) + "\n"
	if err := WriteFileAtomic(file, []byte(content), 0o600); err != nil {
		return nil, errors.New(i18n.T("err.write_key", map[string]any{"file": file}))
	}
	return c, nil
}

// decodeKey reads the base64 key file.
func decodeKey(text string) ([32]byte, bool) {
	var key [32]byte
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(text))
	if err != nil || len(raw) != 32 {
		return key, false
	}
	copy(key[:], raw)
	return key, true
}

// Encrypt seals plain; an empty secret stays empty.
func (c *Crypto) Encrypt(plain string) (string, error) {
	if plain == "" {
		return "", nil
	}
	var nonce [24]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return "", err
	}
	box := secretbox.Seal(nonce[:], []byte(plain), &nonce, &c.key)
	return "v1:" + base64.StdEncoding.EncodeToString(box), nil
}

// Decrypt opens a "v1:" payload; anything else is a hand-written plain value.
func (c *Crypto) Decrypt(payload string) (string, error) {
	if payload == "" {
		return "", nil
	}
	if !strings.HasPrefix(payload, "v1:") {
		return payload, nil
	}
	raw, err := base64.StdEncoding.DecodeString(payload[3:])
	if err != nil || len(raw) < 24+secretbox.Overhead {
		return "", errors.New(i18n.T("err.secret_corrupt"))
	}
	var nonce [24]byte
	copy(nonce[:], raw[:24])
	plain, ok := secretbox.Open(nil, raw[24:], &nonce, &c.key)
	if !ok {
		return "", errors.New(i18n.T("err.secret_key"))
	}
	return string(plain), nil
}
