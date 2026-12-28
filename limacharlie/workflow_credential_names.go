package limacharlie

import (
	"regexp"
	"strings"
	"unicode"
)

// Which names are those of credentials, by the rule of the service. It decides which fields of an outside answer a
// step does not get, and which ones a policy cannot name for people to read.
var (
	// workflowCredentialSuffix is the end of the name of a credential: its last words, in lower case and without what
	// separates them.
	workflowCredentialSuffix = regexp.MustCompile(`(?:password|passwd|passphrase|secret|authorization|token|jwt|apikey|accesskey|privatekey|secretkey)s?$`)
	// workflowPageMark is what stands before "token" in the name of a mark that says where a list goes on
	// (nextPageToken) or which version a write changes (LockToken).
	workflowPageMark = regexp.MustCompile(`^(?:new)?(?:next|page|pagination|continuation|sync|skip|delta|resume|start|change|forward|backward|lock|update)+$`)
)

// workflowNameWords cuts a name into lower-case words: at separators, where a lower-case letter or a digit meets an
// upper-case one, and before the last capital of an acronym that a word follows (APIToken is API and Token).
func workflowNameWords(name string) (words []string) {
	r := []rune(name)
	start := -1
	add := func(end int) {
		if start >= 0 {
			words = append(words, strings.ToLower(string(r[start:end])))
		}
	}
	for i, c := range r {
		switch {
		case !unicode.IsLetter(c) && !unicode.IsDigit(c):
			add(i)
			start = -1
		case start < 0:
			start = i
		case unicode.IsUpper(c) && (unicode.IsLower(r[i-1]) || unicode.IsDigit(r[i-1]) ||
			unicode.IsUpper(r[i-1]) && i+1 < len(r) && unicode.IsLower(r[i+1])):
			add(i)
			start = i
		}
	}
	add(len(r))
	return words
}

// workflowCredentialName reports whether a text under this name is a credential.
func workflowCredentialName(name string) bool {
	words := workflowNameWords(name)
	joined := strings.Join(words, "")
	if !workflowCredentialSuffix.MatchString(joined) {
		return false
	}
	if !strings.HasSuffix(strings.TrimSuffix(joined, "s"), "token") {
		return true
	}
	last := strings.TrimSuffix(strings.TrimSuffix(words[len(words)-1], "s"), "token")
	if last == "" && len(words) > 1 {
		last = words[len(words)-2]
	}
	return !workflowPageMark.MatchString(last)
}

// workflowCredentialPath is workflowCredentialName for the last name of a place such as step.json.token. An item of a
// list has the name of the list.
func workflowCredentialPath(at string) bool {
	for {
		cut := strings.LastIndex(at, ".")
		if name := at[cut+1:]; cut <= 0 || strings.Trim(name, "0123456789") != "" {
			return workflowCredentialName(name)
		}
		at = at[:cut]
	}
}
