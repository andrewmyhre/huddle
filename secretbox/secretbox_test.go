package secretbox

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"testing"
)

func newKey(t *testing.T) []byte {
	t.Helper()
	key := make([]byte, KeySize)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}
	return key
}

func newBox(t *testing.T) *Box {
	t.Helper()
	b, err := New(newKey(t))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestSealOpenRoundTrip(t *testing.T) {
	b := newBox(t)
	plain := []byte("sk-ant-api03-round-trip")
	sealed, err := b.Seal(plain, []byte("row-1"))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(sealed, plain) {
		t.Fatal("sealed value contains the plaintext")
	}
	if want := 12 + len(plain) + 16; len(sealed) != want {
		t.Fatalf("sealed length = %d, want nonce + plaintext + tag = %d", len(sealed), want)
	}
	got, err := b.Open(sealed, []byte("row-1"))
	if err != nil || !bytes.Equal(got, plain) {
		t.Fatalf("Open = %q, %v; want %q", got, err, plain)
	}
}

// TestNoncesAreFresh: the same plaintext under the same aad seals to a
// different value each time, because the nonce differs.
func TestNoncesAreFresh(t *testing.T) {
	b := newBox(t)
	seen := map[string]bool{}
	for range 64 {
		sealed, err := b.Seal([]byte("same"), []byte("row"))
		if err != nil {
			t.Fatal(err)
		}
		nonce := string(sealed[:12])
		if seen[nonce] {
			t.Fatal("a nonce repeated")
		}
		seen[nonce] = true
	}
}

// TestNonceComesFromTheRandSource: New wires crypto/rand, and a failing
// source fails the seal rather than sealing with a zero nonce.
func TestNonceComesFromTheRandSource(t *testing.T) {
	b := newBox(t)
	if b.rand != rand.Reader {
		t.Fatal("New does not read nonces from crypto/rand")
	}
	b.rand = bytes.NewReader(nil)
	if _, err := b.Seal([]byte("x"), nil); err == nil {
		t.Fatal("Seal with an empty random source succeeded")
	}
}

// TestOpenFailsClosed: a wrong key, every single-bit flip, truncation and
// the wrong aad all fail with ErrOpen and return no bytes.
func TestOpenFailsClosed(t *testing.T) {
	b := newBox(t)
	plain := []byte("sk-secret-value")
	aad := []byte("11111111-1111-4111-8111-111111111111")
	sealed, err := b.Seal(plain, aad)
	if err != nil {
		t.Fatal(err)
	}
	check := func(name string, box *Box, data, aad []byte) {
		t.Helper()
		got, err := box.Open(data, aad)
		if !errors.Is(err, ErrOpen) || got != nil {
			t.Errorf("%s: Open = %q, %v; want nil, ErrOpen", name, got, err)
		}
	}
	check("wrong key", newBox(t), sealed, aad)
	check("wrong aad", b, sealed, []byte("22222222-2222-4222-8222-222222222222"))
	check("no aad", b, sealed, nil)
	check("truncated", b, sealed[:len(sealed)-1], aad)
	check("too short", b, sealed[:10], aad)
	check("empty", b, nil, aad)
	for i := range len(sealed) * 8 {
		tampered := bytes.Clone(sealed)
		tampered[i/8] ^= 1 << (i % 8)
		check(fmt.Sprintf("bit %d flipped", i), b, tampered, aad)
	}
}

func TestKeyLengthIsValidated(t *testing.T) {
	for _, n := range []int{0, 16, 24, 31, 33, 64} {
		if _, err := New(make([]byte, n)); !errors.Is(err, ErrKeyLength) {
			t.Errorf("New(%d bytes) = %v, want ErrKeyLength", n, err)
		}
	}
	short := base64.StdEncoding.EncodeToString(make([]byte, 16))
	if _, err := FromBase64(short); !errors.Is(err, ErrKeyLength) {
		t.Errorf("FromBase64(16 bytes) = %v, want ErrKeyLength", err)
	}
	if _, err := FromBase64(" " + base64.StdEncoding.EncodeToString(newKey(t)) + "\n"); err != nil {
		t.Errorf("FromBase64(32 bytes, padded with whitespace) = %v", err)
	}
}

// TestErrorsNeverQuoteTheKey: a key that is not base64, or is the wrong
// length, is refused without the error repeating it.
func TestErrorsNeverQuoteTheKey(t *testing.T) {
	for _, in := range []string{"not*base64*key-material-XYZ", base64.StdEncoding.EncodeToString([]byte("sixteen-byte-key"))} {
		_, err := FromBase64(in)
		if err == nil {
			t.Fatalf("FromBase64(%d chars) succeeded", len(in))
		}
		if strings.Contains(err.Error(), in) || strings.Contains(err.Error(), "sixteen") || strings.Contains(err.Error(), "XYZ") {
			t.Fatalf("error quotes the key: %v", err)
		}
	}
	b := newBox(t)
	for _, s := range []string{b.String(), fmt.Sprintf("%v %+v %#v %s", b, b, b, b)} {
		if !strings.Contains(s, "REDACTED") {
			t.Fatalf("Box formats as %q", s)
		}
	}
}
