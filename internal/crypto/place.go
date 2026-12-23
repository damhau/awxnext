package crypto

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// Place is where a ciphertext is stored: a table, a column and a row. It is
// authenticated with the ciphertext, so renaming a table or a column that
// holds secrets makes them unreadable unless they are sealed again.
type Place struct {
	Table, Column, Row string
}

// At is the place of a column of a row, given its id or key.
func At(table, column string, row any) Place {
	return Place{table, column, fmt.Sprint(row)}
}

func (p Place) String() string { return p.Table + "/" + p.Column + "/" + p.Row }

// inMemory is the place of a ciphertext that isn't stored yet.
const inMemory = "memory"

// errMoved is a ciphertext that doesn't open at its place.
var errMoved = errors.New("it was encrypted for another field or object, or was changed since")

// A ciphertext in memory is followed by the place it was read from and a
// MAC under a key of this process: Decrypt and Store trust that place, so
// text that only looks like one, as a playbook can print, must not pass.
var ciphertextRe = regexp.MustCompile(`\$encrypted\$v1\$([0-9A-Za-z_-]+)\$([0-9A-Za-z+/=]*)(?:@([0-9A-Za-z_./-]+)~([0-9A-Za-z_-]+))?`)

type sealed struct {
	key, data, place, mac string
}

func (s sealed) stored() string { return prefix + s.key + "$" + s.data }

func newMarkKey() []byte {
	k := make([]byte, 32)
	if _, err := rand.Read(k); err != nil {
		panic(err)
	}
	return k
}

func (b *Box) mac(s sealed) string {
	h := hmac.New(sha256.New, b.markKey)
	h.Write([]byte(s.stored() + "@" + s.place))
	return base64.RawURLEncoding.EncodeToString(h.Sum(nil)[:16])
}

func (b *Box) mark(s sealed, place string) string {
	s.place = place
	return s.stored() + "@" + place + "~" + b.mac(s)
}

func (b *Box) marked(s sealed) bool {
	return s.place != "" && hmac.Equal([]byte(s.mac), []byte(b.mac(s)))
}

func parse(s string) (sealed, bool) {
	m := ciphertextRe.FindStringSubmatch(s)
	if m == nil || m[0] != s {
		return sealed{}, false
	}
	return sealed{m[1], m[2], m[3], m[4]}, true
}

func aad(key, place string) []byte { return []byte(key + "\n" + place) }

func (b *Box) seal(place, plain string) (sealed, error) {
	b.mu.RLock()
	id, aead := b.active, b.keys[b.active]
	b.mu.RUnlock()
	if aead == nil {
		return sealed{}, errors.New("no active data key")
	}
	nonce := make([]byte, aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return sealed{}, err
	}
	ct := aead.Seal(nonce, nonce, []byte(plain), aad(id, place))
	return sealed{key: id, data: base64.StdEncoding.EncodeToString(ct)}, nil
}

func (b *Box) open(place string, s sealed) (string, error) {
	b.mu.RLock()
	aead := b.keys[s.key]
	b.mu.RUnlock()
	if aead == nil && b.db != nil {
		// Another replica may have rotated keys since we loaded the keyring.
		if err := b.load(context.Background()); err != nil {
			return "", fmt.Errorf("loading the data keys: %w", err)
		}
		b.mu.RLock()
		aead = b.keys[s.key]
		b.mu.RUnlock()
	}
	if aead == nil {
		return "", fmt.Errorf("%w: its data key %s is unknown", errMoved, s.key)
	}
	raw, err := base64.StdEncoding.DecodeString(s.data)
	if err != nil || len(raw) < aead.NonceSize() {
		return "", fmt.Errorf("%w: it is malformed", errMoved)
	}
	ns := aead.NonceSize()
	pt, err := aead.Open(nil, raw[:ns], raw[ns:], aad(s.key, place))
	if err != nil {
		return "", errMoved
	}
	return string(pt), nil
}

// Encrypt encrypts plain with the active data key, to be written with Store.
// Empty and already-encrypted values are returned as-is.
func (b *Box) Encrypt(plain string) (string, error) {
	if plain == "" || IsEncrypted(plain) {
		return plain, nil
	}
	s, err := b.seal(inMemory, plain)
	if err != nil {
		return "", err
	}
	return b.mark(s, inMemory), nil
}

// Decrypt opens a value that Encrypt returned or that was read with Load.
// Values that are not encrypted are returned as-is.
func (b *Box) Decrypt(s string) (string, error) {
	if !IsEncrypted(s) {
		return s, nil
	}
	c, ok := parse(s)
	if !ok {
		return "", errors.New("malformed ciphertext")
	}
	if !b.marked(c) {
		return "", errors.New("the encrypted value can't be decrypted: where it is stored isn't known")
	}
	plain, err := b.open(c.place, c)
	if err != nil {
		return "", fmt.Errorf("the encrypted value of %s can't be decrypted: %w", c.place, err)
	}
	return plain, nil
}

// SealAt encrypts a value kept outside the database, for OpenAt.
func (b *Box) SealAt(p Place, plain string) (string, error) {
	s, err := b.seal(p.String(), plain)
	return s.stored(), err
}

// OpenAt opens what SealAt returned for the same place.
func (b *Box) OpenAt(p Place, s string) (string, error) {
	return b.Decrypt(Load(b, p, s))
}

// Load notes in the ciphertexts v holds, at any depth and within texts, that
// they were read from p. They open only if they were stored there.
func Load[T any](b *Box, p Place, v T) T {
	place := p.String()
	out, _ := rewrite(v, func(s sealed) (string, error) { return b.mark(s, place), nil })
	return out
}

// Store seals the ciphertexts v holds for p, where the caller writes them.
// One that isn't the server's own stays as it is, and never opens.
func Store[T any](b *Box, p Place, v T) (T, error) {
	place := p.String()
	return rewrite(v, func(s sealed) (string, error) {
		if s.place == place || !b.marked(s) {
			return s.stored(), nil
		}
		plain, err := b.open(s.place, s)
		if errors.Is(err, errMoved) {
			return s.stored(), nil
		}
		if err != nil {
			return "", err
		}
		s, err = b.seal(place, plain)
		return s.stored(), err
	})
}

// Bare is v with its ciphertexts as they are stored, for what leaves the
// server: it can't pass them back as the server's own.
func Bare[T any](v T) T {
	out, _ := rewrite(v, func(s sealed) (string, error) { return s.stored(), nil })
	return out
}

// Holds reports whether v holds a ciphertext, at any depth or within a text.
func Holds(v any) bool {
	found := false
	rewrite(v, func(s sealed) (string, error) { found = true; return "", nil })
	return found
}

func rewrite[T any](v T, f func(sealed) (string, error)) (T, error) {
	out, err := rewriteAny(v, f)
	if err != nil || out == nil {
		var zero T
		return zero, err
	}
	return out.(T), nil
}

func rewriteAny(v any, f func(sealed) (string, error)) (any, error) {
	switch x := v.(type) {
	case string:
		return rewriteText(x, f)
	case []byte:
		if x == nil {
			return x, nil
		}
		s, err := rewriteText(string(x), f)
		return []byte(s), err
	case json.RawMessage:
		if x == nil {
			return x, nil
		}
		s, err := rewriteText(string(x), f)
		return json.RawMessage(s), err
	case map[string]any:
		if x == nil {
			return x, nil
		}
		out := make(map[string]any, len(x))
		for k, y := range x {
			z, err := rewriteAny(y, f)
			if err != nil {
				return nil, err
			}
			out[k] = z
		}
		return out, nil
	case []any:
		if x == nil {
			return x, nil
		}
		out := make([]any, len(x))
		for i, y := range x {
			z, err := rewriteAny(y, f)
			if err != nil {
				return nil, err
			}
			out[i] = z
		}
		return out, nil
	case []map[string]any:
		if x == nil {
			return x, nil
		}
		out := make([]map[string]any, len(x))
		for i, y := range x {
			z, err := rewriteAny(y, f)
			if err != nil {
				return nil, err
			}
			out[i], _ = z.(map[string]any)
		}
		return out, nil
	}
	return v, nil
}

func rewriteText(s string, f func(sealed) (string, error)) (string, error) {
	if !strings.Contains(s, prefix) {
		return s, nil
	}
	var failed error
	out := ciphertextRe.ReplaceAllStringFunc(s, func(m string) string {
		c, ok := parse(m)
		if !ok {
			return m
		}
		r, err := f(c)
		if err != nil {
			failed = err
		}
		return r
	})
	return out, failed
}
