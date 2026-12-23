package jobs

import (
	"fmt"
	"regexp"
	"strings"
)

const redacted = "**********"

var urlPassword = regexp.MustCompile(`(://[^/\s:@]*:)[^/\s@]+@`)

// RedactEnv returns env with what its names or a URL's password show to be
// secret replaced. Migration 0058 applies the same rules in SQL.
func RedactEnv[V any](env map[string]V) map[string]any {
	out := make(map[string]any, len(env))
	for k, v := range env {
		switch x := any(v).(type) {
		case string:
			out[k] = urlPassword.ReplaceAllString(x, "${1}"+redacted+"@")
		default:
			out[k] = x
		}
		if secretEnvName(k) {
			out[k] = redacted
		}
	}
	return out
}

func secretEnvName(name string) bool {
	u := strings.ToUpper(name)
	for _, s := range []string{"PASS", "SECRET", "TOKEN"} {
		if strings.Contains(u, s) {
			return true
		}
	}
	return strings.Contains(u, "KEY") && !strings.HasSuffix(u, "_KEY_FILE")
}

// RedactEnv is the package's RedactEnv, with the job's own secrets masked
// too: a custom credential type can put one under any name.
func (o *Output) RedactEnv(env map[string]string) map[string]any {
	out := RedactEnv(env)
	r := o.replacer.Load()
	if r == nil {
		return out
	}
	for k, v := range out {
		if v != redacted {
			out[k] = r.Replace(fmt.Sprint(v))
		}
	}
	return out
}
