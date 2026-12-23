package eecontents

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/go-containerregistry/pkg/crane"
	"github.com/google/go-containerregistry/pkg/registry"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
)

func TestReadReportsALayerThatFails(t *testing.T) {
	var missing string
	reg := registry.New()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if missing != "" && strings.HasSuffix(r.URL.Path, missing) {
			http.NotFound(w, r)
			return
		}
		reg.ServeHTTP(w, r)
	}))
	defer srv.Close()
	layer, err := crane.Layer(map[string][]byte{"etc/ansible/ansible.cfg": []byte("[defaults]\n")})
	if err != nil {
		t.Fatal(err)
	}
	img, err := mutate.AppendLayers(empty.Image, layer)
	if err != nil {
		t.Fatal(err)
	}
	ref := strings.TrimPrefix(srv.URL, "http://") + "/ee/test:1"
	if err := crane.Push(img, ref); err != nil {
		t.Fatal(err)
	}
	if c, err := Read(context.Background(), ref, Registry{}); err != nil || c.AnsibleCfg != "[defaults]\n" {
		t.Fatalf("contents: %+v, %v", c, err)
	}
	digest, _ := layer.Digest()
	missing = digest.String()
	if c, err := Read(context.Background(), ref, Registry{}); err == nil {
		t.Fatalf("a layer that can't be downloaded gave %+v", c)
	}
}
