package harnesskit

import (
	"errors"
	"strconv"
	"strings"
	"unicode"
)

// permBreak shows a line break inside a value, so two commands stay two on a phone.
const permBreak = '⏎'

// PermFlat is a value on one line: cleaned of hidden characters, each line break shown as
// " ⏎ ", and each run of space made one space. The second answer is true when nothing changed
// but the line breaks, so the line is the value exactly as given. A break mark typed into the
// value counts as a change, so it cannot pass for a real line break. So does a character the
// phone may draw as anything, which is a private-use or unknown one, and a right-to-left
// letter, since the phone may draw the words around it in another order. A character outside
// printable ASCII, tab and newline is never exact: look-alikes, marks and direction can make
// it read differently on a phone, and a list of those can never be complete.
func PermFlat(text string) (string, bool) {
	clean := PermClean(text)
	exact := clean == text && PermPlainASCII(text) && !strings.ContainsRune(text, permBreak) && !permOdd(text) && !permRightToLeft(text) && !permLooseMark(text)
	pieces := strings.Split(clean, "\n")
	for i, p := range pieces {
		pieces[i] = strings.Join(strings.Fields(p), " ")
		exact = exact && pieces[i] == p
	}
	joined := strings.Join(pieces, " "+string(permBreak)+" ")
	return strings.Join(strings.Fields(joined), " "), exact
}

// PermPlainASCII is true when every character is printable ASCII (space to tilde), a tab or a
// newline. Anything else may be drawn as something it is not, so it is never shown as exact.
func PermPlainASCII(text string) bool {
	for _, r := range text {
		if (r < ' ' || r > '~') && r != '\t' && r != '\n' {
			return false
		}
	}
	return true
}

// PermClean takes out the characters that show nothing, and marks the ones that flip the
// reading order. Without this a command could hide its end behind a run of them, or show
// its words in a different order than the shell runs them. A mark that sits on the same
// letter as another mark is dropped too: a stack of them draws on one spot and shows nothing
// new, but each one would use up room in the cut. Three marks stay on a letter, which is
// enough for Thai, Arabic and Vietnamese. A lone carriage return, vertical tab, form feed or
// next-line mark is a space, since some programs read it as one.
func PermClean(text string) string {
	marks := 0 // combining marks the last letter shown already has
	return strings.Map(func(r rune) rune {
		switch {
		case permIsBidi(r):
			marks = 0
			return unicode.ReplacementChar
		case r == '\r' || r == '\v' || r == '\f' || r == 0x85:
			marks = 0
			return ' '
		case permIsInvisible(r):
			// Gone from the text, so it must not part two marks: the attacker would put one
			// between every mark.
			return -1
		case unicode.In(r, unicode.Mn, unicode.Me):
			if marks >= permMarksMax {
				return -1
			}
			marks++
			return r
		}
		marks = 0
		return r
	}, strings.ReplaceAll(text, "\r\n", "\n"))
}

// permMarksMax is how many combining marks one letter keeps.
const permMarksMax = 3

// permIsInvisible is true for characters that draw nothing: zero-width marks, blank fillers,
// the blank braille cell and control codes. Tab and newline are only space, so they stay.
func permIsInvisible(r rune) bool {
	switch {
	case r == '\t' || r == '\n':
		return false
	case r == 0x2800:
		return true
	}
	return unicode.In(r, unicode.Cf, unicode.Cc, unicode.Variation_Selector, unicode.Other_Default_Ignorable_Code_Point)
}

// permIsBidi is true for the characters that change the direction text is read in.
func permIsBidi(r rune) bool {
	return r >= 0x202A && r <= 0x202E || r >= 0x2066 && r <= 0x2069 ||
		r == 0x200E || r == 0x200F || r == 0x061C
}

// PermFormats is true when text holds a character WhatsApp reads as formatting: a backtick,
// star, underscore or tilde. The phone draws the text between two of them in bold, italic,
// strike-through or code and leaves the marks out, so the line would not read as it was given.
func PermFormats(text string) bool { return strings.ContainsAny(text, "`*_~") }

// permLooseMark is true when a combining mark sits on something that is not a letter or a digit,
// or starts the text. A mark on a space or a symbol is drawn over it, so a slash mark on a space
// can make two arguments read as one path. Marks on letters and digits are real writing (Thai,
// Vietnamese) and stay whole. A mark after another mark has the same base as that mark.
func permLooseMark(text string) bool {
	onLetter := false // the last character that is not a mark was a letter or a digit
	for _, r := range text {
		if unicode.In(r, unicode.Mn, unicode.Me) {
			if !onLetter {
				return true
			}
			continue
		}
		onLetter = unicode.IsLetter(r) || unicode.IsDigit(r)
	}
	return false
}

// permMusicalNull is the musical null notehead. It is a symbol, so the tables call it known,
// but the phone draws nothing for it.
const permMusicalNull = 0x1D159

// permOdd is true when text holds a character the phone may draw as anything or as nothing: a
// private-use character, one that has no meaning in the Unicode tables we know, or the musical
// null notehead, which has a meaning but draws as nothing.
func permOdd(text string) bool {
	for _, r := range text {
		if r == permMusicalNull {
			return true
		}
		// Go's C table holds the unassigned and private-use characters too, so the ones that
		// mean something are named one by one.
		if !unicode.In(r, unicode.L, unicode.M, unicode.N, unicode.P, unicode.S, unicode.Z, unicode.Cc, unicode.Cf) {
			return true
		}
	}
	return false
}

// permRightToLeft is true when text holds a letter of a script that is read from right to left
// (Hebrew, Arabic, Syriac, Thaana, NKo, Samaritan and more, with their presentation forms). The
// phone puts such letters in their own order, so a command like "cat a > b" can be drawn as
// "cat b < a". The ranges are whole blocks, so a few characters that are not letters count too.
// That only adds a warning.
func permRightToLeft(text string) bool {
	for _, r := range text {
		switch {
		case r >= 0x0590 && r <= 0x08FF, // Hebrew to Arabic Extended-A, with Syriac, Thaana, NKo
			r >= 0xFB1D && r <= 0xFDFF,   // Hebrew and Arabic presentation forms A
			r >= 0xFE70 && r <= 0xFEFF,   // Arabic presentation forms B
			r >= 0x10800 && r <= 0x10FFF, // Cypriot, Phoenician and the other old right-to-left scripts
			r >= 0x1E800 && r <= 0x1EFFF: // Mende Kikakui, Adlam, Arabic mathematical letters
			return true
		}
	}
	return false
}

// PermLooksTyped is true for a string that reads like a value of another kind once it is on the
// phone: true, false, null, a number, a list or an object. On a line the string 42 and the number
// 42 look the same, so the line would not say which one the call held. A number too big for Go
// is still a number to the phone reader, so Go's out of range answer counts too.
func PermLooksTyped(text string) bool {
	if text == "true" || text == "false" || text == "null" || strings.HasPrefix(text, "[") || strings.HasPrefix(text, "{") {
		return true
	}
	_, err := strconv.ParseFloat(text, 64)
	return err == nil || errors.Is(err, strconv.ErrRange)
}

// PermKeyPlain is true for a key made only of ASCII letters, digits, underscore, hyphen and dot.
// Any other character in a key (a colon, a space, a look-alike of a colon, a line break, a
// letter from another script) could make the line read as if the label ended early and the rest
// were the value. A list of such characters can never be complete, so only plain keys are exact.
func PermKeyPlain(key string) bool {
	if key == "" {
		return false // an empty key shows as a bare "arg", so it is not exact on purpose
	}
	for _, r := range key {
		plain := r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' ||
			r == '_' || r == '-' || r == '.'
		if !plain {
			return false
		}
	}
	return true
}

// PermNameFormats is true when a server or tool name holds a character WhatsApp reads as
// formatting. Underscores inside a word are common in names and draw as they are, so an
// underscore counts only at the edge of a word.
func PermNameFormats(name string) bool {
	if strings.ContainsAny(name, "`*~") {
		return true
	}
	for _, word := range strings.Fields(name) {
		if strings.HasPrefix(word, "_") || strings.HasSuffix(word, "_") {
			return true
		}
	}
	return false
}
