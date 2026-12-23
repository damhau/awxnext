package jobs

import (
	"reflect"
	"testing"
)

func TestRedactEnv(t *testing.T) {
	o := &Output{}
	o.Mask("s3cr3t-value")
	got := o.RedactEnv(map[string]string{
		"AWS_SECRET_ACCESS_KEY": "a", "K8S_AUTH_API_KEY": "b", "ANSIBLE_NET_AUTH_PASS": "c", "my_token": "d",
		"SSH_KEY_FILE": "/run/key", "HTTPS_PROXY": "http://user:pw@proxy.example.com:3128",
		"MYCLOUD_LOGIN": "me:s3cr3t-value", "REGION": "eu-west-1",
	})
	want := map[string]any{
		"AWS_SECRET_ACCESS_KEY": redacted, "K8S_AUTH_API_KEY": redacted, "ANSIBLE_NET_AUTH_PASS": redacted, "my_token": redacted,
		"SSH_KEY_FILE": "/run/key", "HTTPS_PROXY": "http://user:" + redacted + "@proxy.example.com:3128",
		"MYCLOUD_LOGIN": "me:" + Masked, "REGION": "eu-west-1",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got  %v\nwant %v", got, want)
	}
}
