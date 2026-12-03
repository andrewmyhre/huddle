// Package secretbox seals small secrets, such as provider API keys, for
// storage at rest with AES-256-GCM.
//
// A sealed value is the 12-byte nonce followed by the GCM ciphertext and
// its 16-byte tag. The nonce is fresh from crypto/rand for every Seal. The
// caller passes additional authenticated data (the owning row's id), which
// is not stored but must be given again to Open, so a ciphertext copied onto
// another row does not decrypt there.
//
// Nothing in this package ever puts a key, a plaintext or a ciphertext into
// an error message.
package secretbox

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"strings"
)

// KeySize is the key length AES-256 needs, in bytes.
const KeySize = 32

// ErrKeyLength is returned for a key that is not KeySize bytes.
var ErrKeyLength = fmt.Errorf("secretbox: key must be %d bytes", KeySize)

// ErrKeyEncoding is returned for a key that is not valid standard base64.
var ErrKeyEncoding = errors.New("secretbox: key is not valid base64")

// ErrOpen is returned by Open for every failure: a wrong key, a tampered or
// truncated ciphertext, or the wrong additional data. It never says which,
// and never carries any of the bytes involved.
var ErrOpen = errors.New("secretbox: cannot decrypt: wrong key, tampered ciphertext or wrong row")

// Box seals and opens values under one key.
type Box struct {
	aead cipher.AEAD
	// rand is where nonces come from: crypto/rand, except in a test that
	// proves a failing source fails the seal.
	rand io.Reader
}

// New returns a Box over key, which must be exactly KeySize bytes.
func New(key []byte) (*Box, error) {
	if len(key) != KeySize {
		return nil, ErrKeyLength
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		// Unreachable for a 32-byte key; the error names only the length.
		return nil, fmt.Errorf("secretbox: %w", err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("secretbox: %w", err)
	}
	return &Box{aead: aead, rand: rand.Reader}, nil
}

// FromBase64 decodes a standard base64 key (surrounding whitespace is
// ignored) and returns a Box over it. Neither error quotes the input.
func FromBase64(encoded string) (*Box, error) {
	key, err := base64.StdEncoding.DecodeString(strings.TrimSpace(encoded))
	if err != nil {
		return nil, ErrKeyEncoding
	}
	return New(key)
}

// Seal encrypts plaintext bound to aad and returns nonce || ciphertext.
func (b *Box) Seal(plaintext, aad []byte) ([]byte, error) {
	nonce := make([]byte, b.aead.NonceSize(), b.aead.NonceSize()+len(plaintext)+b.aead.Overhead())
	if _, err := io.ReadFull(b.rand, nonce); err != nil {
		return nil, errors.New("secretbox: cannot read a random nonce")
	}
	return b.aead.Seal(nonce, nonce, plaintext, aad), nil
}

// Open decrypts a value Seal returned for the same aad. Any failure is
// ErrOpen; it never returns unauthenticated bytes.
func (b *Box) Open(sealed, aad []byte) ([]byte, error) {
	n := b.aead.NonceSize()
	if len(sealed) < n+b.aead.Overhead() {
		return nil, ErrOpen
	}
	plaintext, err := b.aead.Open(nil, sealed[:n], sealed[n:], aad)
	if err != nil {
		return nil, ErrOpen
	}
	return plaintext, nil
}

// String keeps a Box out of logs: it never prints key material.
func (b *Box) String() string { return "secretbox.Box{[REDACTED]}" }

// GoString is String, for %#v.
func (b *Box) GoString() string { return b.String() }
