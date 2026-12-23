package resources

import "testing"

func TestCheckRefspec(t *testing.T) {
	for _, ok := range []string{
		"", "main", "v1.2", "0123456789abcdef0123456789abcdef01234567",
		"refs/pull/*:refs/remotes/origin/pull/*", "+refs/pull/*/head:refs/remotes/origin/pr/*",
		"refs/heads/a:refs/heads/b refs/changes/*:refs/remotes/origin/changes/*", "refs/heads/*:refs/x/* ^refs/heads/tmp-*",
	} {
		if err := CheckRefspec(ok); err != nil {
			t.Errorf("%q: %v", ok, err)
		}
	}
	for _, bad := range []string{
		"--upload-pack=touch", "-u", "main --depth=1", "+--multiple", "^-x", "a:-b",
		"+", ":", ":refs/heads/x", "refs/pull/*", "refs/pull/*:refs/x", "refs/x:refs/pull/*", "refs/*/*:refs/*/*",
		"a..b", "a:b:c", "refs//x", "/x", "x/", "x.", "refs/.x", "x.lock", "a@{1}", "a~1", "a?b", "a[b", `a\b`, "a\x01b",
	} {
		if CheckRefspec(bad) == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}
