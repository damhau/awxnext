package resources

import (
	"fmt"
	"regexp"
	"strings"
)

// refNameBad is what git check-ref-format refuses in a ref name, but the "*"
// a refspec may hold.
var refNameBad = regexp.MustCompile(`^[-/]|[/.]$|//|\.\.|@\{|(^|/)\.|\.lock(/|$)|[\x00-\x20\x7f~^:?\[\\]|\*.*\*`)

// CheckRefspec refuses a project's scm_refspec unless each of its words is a
// refspec git fetch takes. They are put on git's command line, where another
// word could be read as an option.
func CheckRefspec(refspec string) error {
	for _, word := range strings.Fields(refspec) {
		src, dst, both := strings.Cut(strings.TrimPrefix(word, "+"), ":")
		negative := !both && strings.HasPrefix(src, "^")
		if negative {
			src = src[1:]
		}
		valid := src != "" && !refNameBad.MatchString(src) && !refNameBad.MatchString(dst)
		if !negative && strings.Contains(src, "*") != strings.Contains(dst, "*") {
			valid = false
		}
		if !valid {
			return fmt.Errorf("Invalid refspec %q: use source:destination, such as refs/pull/*:refs/remotes/origin/pull/*.", word)
		}
	}
	return nil
}
