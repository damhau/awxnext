package api

import (
	"errors"

	"github.com/damhau/awxnext/internal/crypto"
)

var errForeignCiphertext = errors.New("An encrypted value is accepted only where it is stored: give the value in clear, or $encrypted$ to keep the stored one.")

// WithSealed returns a Ctx that also accepts the ciphertexts found in v,
// for values the server itself moves: a copy, a revert, a workflow's outputs.
func (c *Ctx) WithSealed(v any) *Ctx {
	cc := *c
	cc.sealed = map[string]bool{}
	for s := range c.sealed {
		cc.sealed[s] = true
	}
	collectSealed(v, cc.sealed)
	return &cc
}

func collectSealed(v any, into map[string]bool) {
	switch x := v.(type) {
	case string:
		if crypto.IsEncrypted(x) {
			into[x] = true
		}
	case map[string]any:
		for _, y := range x {
			collectSealed(y, into)
		}
	case []any:
		for _, y := range x {
			collectSealed(y, into)
		}
	}
}

// Sealed reports whether v is a ciphertext the server passed with WithSealed.
func (c *Ctx) Sealed(v any) bool {
	s, ok := v.(string)
	return ok && c.sealed[s]
}

// CheckSealed refuses a ciphertext that isn't the one stored where v goes: a
// caller could otherwise have a secret they only saw encrypted decrypted in
// an object of theirs.
func (c *Ctx) CheckSealed(v, stored any) error {
	if s, ok := v.(string); ok && crypto.IsEncrypted(s) && v != stored && !c.sealed[s] {
		return errForeignCiphertext
	}
	return nil
}

// Seal encrypts a secret a request gives. The placeholder keeps the stored one.
func (c *Ctx) Seal(s, stored string) (string, error) {
	if s == crypto.Placeholder {
		return stored, nil
	}
	if err := c.CheckSealed(s, stored); err != nil {
		return "", err
	}
	return c.App.Crypto.Encrypt(s)
}
