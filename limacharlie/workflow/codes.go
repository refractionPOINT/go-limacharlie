package workflow

import (
	"regexp"
	"strings"
)

// openCodes are the definitions of codes that only explain a reply. No request
// has one. SDK addition: not part of the copied engine contract.
var openCodes = map[string]bool{"reason": true, "output_omitted": true}

var openCodeRe = regexp.MustCompile(`^[A-Za-z][A-Za-z_]{0,63}$`)

// openCode reports whether v is a code of an open definition, also one that
// this version does not list: a later service may send it, and the rest of the
// reply is still good. States and other enums stay closed, because callers
// decide by them.
func openCode(ref string, v any) bool {
	s, ok := v.(string)
	return ok && openCodes[strings.TrimPrefix(ref, "#/$defs/")] && openCodeRe.MatchString(s)
}
