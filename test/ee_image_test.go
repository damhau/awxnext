package test

import (
	"fmt"
	"testing"
)

func TestOptionLikeExecutionEnvironmentImageRefused(t *testing.T) {
	a := adminClient(t)
	id := must(t, a.post("execution_environments/", map[string]any{"name": uniq("ee"), "image": "quay.io/ansible/awx-ee:latest"}), 201).id()
	for _, image := range []string{"--privileged", "--volume=/:/host", "ee:1 --privileged"} {
		if r := a.post("execution_environments/", map[string]any{"name": uniq("ee"), "image": image}); r.Status != 400 || r.Body["image"] == nil {
			t.Errorf("create with %q: %d %s", image, r.Status, r.Raw)
		}
		if r := a.patch(fmt.Sprintf("execution_environments/%d/", id), map[string]any{"image": image}); r.Status != 400 || r.Body["image"] == nil {
			t.Errorf("change to %q: %d %s", image, r.Status, r.Raw)
		}
	}
}
