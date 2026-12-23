package api

import (
	"context"
	"encoding/json"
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
	if s, ok := v.(string); ok && crypto.IsEncrypted(s) && !isStored(s, stored) && !c.sealed[s] {
		return errForeignCiphertext
	}
	return nil
}

// isStored reports whether s is the ciphertext stored, as it is in the
// database or as the server read it.
func isStored(s string, stored any) bool {
	old, ok := stored.(string)
	return ok && crypto.Bare(s) == crypto.Bare(old)
}

// Seal encrypts a secret a request gives. The placeholder keeps the stored one.
func (c *Ctx) Seal(s, stored string) (string, error) {
	if s == crypto.Placeholder || crypto.IsEncrypted(s) && isStored(s, stored) {
		return stored, nil
	}
	if err := c.CheckSealed(s, stored); err != nil {
		return "", err
	}
	return c.App.Crypto.Encrypt(s)
}

// ReserveID takes the id of a row to insert, for the secrets it holds to be
// sealed for that row.
func ReserveID(ctx context.Context, db DBTX, table string) (id int64, err error) {
	err = db.QueryRow(ctx, "SELECT nextval(pg_get_serial_sequence($1, 'id'))", table).Scan(&id)
	return id, err
}

// MoveSecrets seals again, for their new place, the secrets SQL copied as
// they were from one row's column to another's.
func MoveSecrets(c *Ctx, from, to crypto.Place) error {
	var text string
	col := quoteIdent(to.Column)
	if err := c.DB().QueryRow(c, "SELECT coalesce("+col+"::text, '') FROM "+to.Table+" WHERE id = $1::bigint", to.Row).Scan(&text); err != nil {
		return err
	}
	if !crypto.Holds(text) {
		return nil
	}
	moved, err := crypto.Store(c.App.Crypto, to, crypto.Load(c.App.Crypto, from, text))
	if err != nil {
		return err
	}
	_, err = c.DB().Exec(c, "UPDATE "+to.Table+" SET "+col+" = $2 WHERE id = $1::bigint", to.Row, moved)
	return err
}

func (r *Resource) place(f *Field, id any) crypto.Place {
	return crypto.At(r.Table, f.column(), id)
}

// loadSecrets notes where the secrets of o, a row of r or its snapshot, are stored.
func (r *Resource) loadSecrets(c *Ctx, id any, o Obj) Obj {
	for _, f := range r.Fields {
		if v, ok := o[f.Name]; ok && f.Sensitive && !f.Virtual {
			o[f.Name] = crypto.Load(c.App.Crypto, r.place(f, id), v)
		}
	}
	return o
}

// ReadSnapshot decodes a version of the object id of r. Its secrets stay
// sealed for the object's own fields, which a revert writes them to.
func ReadSnapshot(c *Ctx, r *Resource, id int64, data []byte) (Obj, error) {
	var snap Obj
	if err := json.Unmarshal(data, &snap); err != nil {
		return nil, err
	}
	return r.loadSecrets(c, id, snap), nil
}
