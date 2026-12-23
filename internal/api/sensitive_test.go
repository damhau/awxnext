package api

import (
	"reflect"
	"strings"
	"testing"
)

func TestProblemsFindsWhatAResourceForgets(t *testing.T) {
	associate := func(c *Ctx, parent, child int64) error { return nil }
	Register(&Resource{Name: "forgetful_items", Type: "forgetful_item", Table: "x", NoName: true, NoTimestamps: true,
		Fields: []*Field{{Name: "inputs", Type: TJSON, Redact: func(v any) any { return v }}, {Name: "token", Type: TSecret},
			{Name: "parent", Type: TFK, Ref: "forgetful_items"}},
		SearchFields: []string{"token"},
		SubLists:     []*SubList{{Name: "children", Target: "forgetful_items", Associate: associate}}})
	Register(&Resource{Name: "forgetful_owned", Type: "forgetful_owned", Table: "x", ContentType: "forgetful", OrgColumn: "organization_id",
		FolderColumn: "folder_id", NoName: true, NoTimestamps: true})
	got := strings.Join(append(Lookup("forgetful_items").Problems(), Lookup("forgetful_owned").Problems()...), "\n")
	for _, want := range []string{"field inputs holds secrets", "foreign key parent declares no Owner", "searches token", "sublist children declares no ChildPerm",
		"no field holds its organization", "no field holds its folder"} {
		if !strings.Contains(got, want) {
			t.Errorf("not reported: %s\n%s", want, got)
		}
	}
	if n := strings.Count(got, "\n") + 1; n != 6 {
		t.Errorf("%d problems, want 6:\n%s", n, got)
	}
}

func TestCiphertextIsRefusedInAFieldThatIsNotSensitive(t *testing.T) {
	const sealed = "$encrypted$v1$1$abc="
	c := &Ctx{}
	for _, v := range []any{sealed, map[string]any{"a": []any{sealed}}} {
		if _, err := c.dbValue(&Field{Name: "x", Type: TJSON}, v); err == nil {
			t.Errorf("%v was stored", v)
		}
		if _, err := c.dbValue(&Field{Name: "x", Type: TJSON, Sensitive: true}, v); err != nil {
			t.Error(err)
		}
	}
}

func TestMask(t *testing.T) {
	const sealed = "$encrypted$v1$1$abc="
	f := &Field{Name: "x", Type: TJSON, Sensitive: true}
	got := f.Mask(map[string]any{"a": []any{sealed, "clear"}, "b": `{"p": "` + sealed + `", "q": 1}`, "c": 3})
	if want := map[string]any{"a": []any{"$encrypted$", "clear"}, "b": `{"p": "$encrypted$", "q": 1}`, "c": 3}; !reflect.DeepEqual(got, want) {
		t.Errorf("%v, want %v", got, want)
	}
	if got := (&Field{Type: TString, WriteOnly: true, Sensitive: true}).Mask("hash"); got != "$encrypted$" {
		t.Errorf("a write-only value shows as %v", got)
	}
}
