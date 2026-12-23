package api

import (
	"fmt"
	"regexp"

	"github.com/damhau/awxnext/internal/crypto"
)

// NoOwner is the Owner of a foreign key that names an object without
// belonging to it.
const NoOwner = "none"

var ciphertextRe = regexp.MustCompile(`\$encrypted\$v1\$[^"'\s\\]*`)

// MaskSecrets copies v with the ciphertexts it holds, at any depth and within
// texts, replaced by the placeholder.
func MaskSecrets(v any) any {
	switch x := v.(type) {
	case string:
		return ciphertextRe.ReplaceAllLiteralString(x, crypto.Placeholder)
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, y := range x {
			out[k] = MaskSecrets(y)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, y := range x {
			out[i] = MaskSecrets(y)
		}
		return out
	}
	return v
}

// Mask is v as anyone may see it, in the API, the activity stream and history.
func (f *Field) Mask(v any) any {
	if !f.Sensitive {
		return v
	}
	if f.Type == TSecret || f.WriteOnly {
		if s, ok := v.(string); ok && s != "" {
			return crypto.Placeholder
		}
		return v
	}
	if f.Redact != nil {
		v = f.Redact(v)
	}
	return MaskSecrets(v)
}

func holdsCiphertext(v any) bool {
	found := map[string]bool{}
	collectSealed(v, found)
	return len(found) > 0
}

// Problems lists the security decisions r leaves out: what a registry test
// refuses, so that a new resource can't forget one.
func (r *Resource) Problems() []string {
	var out []string
	add := func(format string, args ...any) { out = append(out, r.Name+": "+fmt.Sprintf(format, args...)) }
	for _, f := range r.Fields {
		if (f.Type == TSecret || f.WriteOnly || f.Redact != nil) && !f.Sensitive {
			add("field %s holds secrets but isn't Sensitive", f.Name)
		}
		if f.Sensitive && !f.NoFilter {
			add("field %s is Sensitive but can be filtered on", f.Name)
		}
		movable := f.Type == TFK && !f.ReadOnly && !f.CreateOnly && !f.Virtual && !r.ReadOnly && !r.NoUpdate
		if movable && r.ContentType == "" && f.Owner == "" {
			add("foreign key %s declares no Owner: the permission a move takes on the object it names, or NoOwner", f.Name)
		}
	}
	for _, name := range r.SearchFields {
		if f := r.field(name); f == nil || f.Sensitive {
			add("searches %s, which is Sensitive or no field", name)
		}
	}
	for _, s := range r.SubLists {
		if s.Associate != nil && !s.ReadOnly && s.ChildPerm == "" {
			add("sublist %s declares no ChildPerm", s.Name)
		}
	}
	if r.ContentType != "" && r.OrgColumn != "" && r.orgField() == nil {
		add("no field holds its organization (%s): a move can't be checked", r.OrgColumn)
	}
	if r.ContentType != "" && r.FolderColumn != "" && r.FolderColumn != "id" && r.folderField() == nil {
		add("no field holds its folder (%s): a move can't be checked", r.FolderColumn)
	}
	return out
}
