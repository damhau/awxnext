package crypto

import (
	"crypto/cipher"
	"strings"
	"testing"
)

func testBox(t *testing.T) *Box {
	t.Helper()
	aead, err := newAEAD(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	b := &Box{active: "k1", markKey: newMarkKey()}
	b.keys = map[string]cipher.AEAD{"k1": aead}
	return b
}

func TestCiphertextOpensOnlyAtItsPlace(t *testing.T) {
	b := testBox(t)
	home := At("credentials", "inputs", 1)
	enc, err := b.Encrypt("s3cret")
	if err != nil {
		t.Fatal(err)
	}
	if p, err := b.Decrypt(enc); err != nil || p != "s3cret" {
		t.Fatalf("in memory: %q, %v", p, err)
	}
	stored, err := Store(b, home, map[string]any{"password": enc})
	if err != nil {
		t.Fatal(err)
	}
	ct := stored["password"].(string)
	if strings.Contains(ct, "@") || ct == Bare(enc) {
		t.Fatalf("stored: %q", ct)
	}
	if p, err := b.Decrypt(Load(b, home, ct)); err != nil || p != "s3cret" {
		t.Fatalf("at its place: %q, %v", p, err)
	}
	for _, p := range []Place{At("credentials", "inputs", 2), At("credentials", "description", 1), At("schedules", "inputs", 1)} {
		_, err := b.Decrypt(Load(b, p, ct))
		if err == nil || !strings.Contains(err.Error(), p.String()) || !strings.Contains(err.Error(), "encrypted for another field or object") {
			t.Errorf("at %s: %v", p, err)
		}
	}
	if _, err := b.Decrypt(ct); err == nil {
		t.Error("opened without its place")
	}
}

func TestStoreMovesOnlyWhatTheServerRead(t *testing.T) {
	b := testBox(t)
	from, to := At("unified_jobs", "extra_vars", 1), At("schedules", "extra_data", 2)
	enc, _ := b.Encrypt("s3cret")
	ct, _ := Store(b, from, enc)

	text := `{"a": "` + Load(b, from, ct) + `", "b": 1}`
	moved, err := Store(b, to, text)
	if err != nil || strings.Contains(moved, "@") || strings.Contains(moved, ct) {
		t.Fatalf("moved: %s, %v", moved, err)
	}
	got := strings.Split(moved, `"`)[3]
	if p, err := b.Decrypt(Load(b, to, got)); err != nil || p != "s3cret" {
		t.Errorf("after the move: %q, %v", p, err)
	}
	same, _ := Store(b, from, Load(b, from, ct))
	if same != ct {
		t.Error("a ciphertext written back where it was changed")
	}

	other := testBox(t)
	for name, forged := range map[string]string{"bare": ct, "claims its place": ct + "@" + from.String() + "~AAAAAAAAAAAAAAAAAAAAAA", "another process's": Load(other, from, ct)} {
		out, err := Store(b, to, forged)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := b.Decrypt(Load(b, to, out)); err == nil {
			t.Errorf("%s: moved", name)
		}
		if _, err := b.Decrypt(forged); err == nil {
			t.Errorf("%s: opened", name)
		}
	}
}

func TestSealAt(t *testing.T) {
	b := testBox(t)
	s, err := b.SealAt(At("cookie", "value", "a"), "state")
	if err != nil {
		t.Fatal(err)
	}
	if p, err := b.OpenAt(At("cookie", "value", "a"), s); err != nil || p != "state" {
		t.Errorf("%q, %v", p, err)
	}
	if _, err := b.OpenAt(At("cookie", "value", "b"), s); err == nil {
		t.Error("opened for another purpose")
	}
}
