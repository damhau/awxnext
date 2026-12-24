package agent

import "testing"

func TestValidIdent(t *testing.T) {
	for ident, want := range map[string]bool{
		"7": true, "docs-7": true, "a.b": true,
		"": false, ".": false, "..": false, "../7": false, "a/b": false, `a\b`: false,
	} {
		if got := validIdent(ident); got != want {
			t.Errorf("validIdent(%q) = %v, want %v", ident, got, want)
		}
	}
}
