// Package outside makes text from outside safe to hand to a model: a release's name, a file's, anything fetched from a service anyone can write to.
//
// What cannot be seen is the easiest place to hide an instruction, so Text takes out the characters that do not show or that change how the rest
// shows, and cuts what is left to a length. It does not judge the words: what is left is still a stranger's, data and not instructions.
//
// Clean what is read, not what is handed back: a path or an id a later call takes must go back as it came, or it no longer finds the thing it names.
// A server's own words for what went wrong are from outside too and may quote an address with the server's own key on it; BlankAddresses is for
// those, not for a link a caller is to follow.
package outside

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/katbyte/go-kt/internal/addresses"
)

// cut is what text cut short ends with, inside the limit it was cut to.
const cut = "…"

// BlankAddresses blanks what each address in text may carry a credential in: who it signs in as, every value after its "?", and what follows its "#".
// Host, path and parameter names stay. It is for a server's words about what went wrong, which quote the address it called with its key on the end;
// not for a link a caller is to use. An address inside brackets keeps its closing bracket; any other mark against its end goes with the value. A
// secret in the path has no rule to find it and is left.
func BlankAddresses(text string) string { return addresses.Blank(text, nil) }

// Text is s with what does not show taken out and cut to limit characters, ending in an ellipsis where cut; 0 or less is no limit. Out go the control
// characters (a tab or line break becomes a space), the format characters that are zero-width or steer the direction of text, the tag characters and
// variation selectors a message can hide in, and the fillers that show as nothing. Letters, marks and spaces of every script stay; an emoji loses the
// selector for its coloured form.
func Text(s string, limit int) string {
	// most text has nothing to take out and fits, and goes back as it came
	if asIs(s, limit) {
		return s
	}

	var b strings.Builder
	b.Grow(len(s))

	// kept is where a cut falls: after all but the last character the limit allows, which the ellipsis takes
	n, kept := 0, 0
	for _, r := range s {
		switch {
		case breaks(r):
			r = ' '
		case hidden(r):
			continue
		}

		if n == limit-1 {
			kept = b.Len()
		}
		b.WriteRune(r)
		n++

		if limit > 0 && n > limit {
			return b.String()[:kept] + cut
		}
	}

	return b.String()
}

// asIs reports whether Text would hand s back unchanged: nothing to take out, no byte that is not text, and no more characters than the limit.
func asIs(s string, limit int) bool {
	n := 0
	for i, r := range s {
		if breaks(r) || hidden(r) {
			return false
		}

		// a byte that is not text is swapped for the mark for one; the mark itself, written properly, stays
		if r == utf8.RuneError && !strings.HasPrefix(s[i:], string(utf8.RuneError)) {
			return false
		}

		n++
		if limit > 0 && n > limit {
			return false
		}
	}

	return true
}

// breaks reports whether a character ends a line or stands where a gap does, and so is read as a space: a tab, the line breaks among the control
// characters, and the line and paragraph separators.
func breaks(r rune) bool {
	switch r {
	case '\t', '\n', '\v', '\f', '\r', 0x85, 0x2028, 0x2029:
		return true
	}

	return false
}

// hidden reports whether a character does not show, or changes how what is around it is shown.
func hidden(r rune) bool {
	switch {
	case r < utf8.RuneSelf:
		// in ASCII only the controls and DEL, which keeps the common case off the tables below
		return r < ' ' || r == 0x7f
	case unicode.Is(unicode.Cc, r):
		// the C0 and C1 control characters and DEL
		return true
	case unicode.Is(unicode.Cf, r) && !unicode.Is(unicode.Prepended_Concatenation_Mark, r):
		// the format characters, all but the few that are signs written before a number, which show
		return true
	case unicode.Is(unicode.Variation_Selector, r), unicode.Is(unicode.Other_Default_Ignorable_Code_Point, r):
		// the variation selectors, and what else Unicode says is to show as nothing: the fillers and the like
		return true
	}

	return false
}
