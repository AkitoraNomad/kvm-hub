// Package codeview extracts visible Java declaration candidates from OCR lines.
// It has no access to the target filesystem, capture device or input session.
package codeview

import (
	"regexp"
	"strings"
)

type Declaration struct {
	Kind      string
	Name      string
	Signature string
}

const (
	id        = `[\pL_$][\pL\pN_$]*`
	qualified = id + `(?:\s*\.\s*` + id + `)*`
	modifiers = `(?:(?:public|private|protected|abstract|static|final|synchronized|native|strictfp|default|volatile|transient|sealed|non-sealed)\s+)*`
	typ       = qualified + `(?:\s*<[^;={}()]+>)?(?:\s*\[\])*`
)

var (
	identifier = regexp.MustCompile(`^` + id + `$`)
	filename   = regexp.MustCompile(`^` + id + `\.java$`)
	annotation = regexp.MustCompile(`^@` + qualified + `(?:\([^()]*\))?\s+`)
	typeDecl   = regexp.MustCompile(`^` + modifiers + `(?:class|interface|enum|record|@interface)\s+(` + id + `)(?:[\s<(]|$)`)
	method     = regexp.MustCompile(`^` + modifiers + `(?:<[^;={}()]+>\s+)?(` + typ + `)\s+(` + id + `)\s*\([^;{}]*\)(?:\s+throws\s+[\pL\pN_$.,\s]+)?$`)
	field      = regexp.MustCompile(`^(?:public|protected|private|static|final)\s+` + modifiers + `(` + typ + `)\s+(` + id + `)$`)
	importDecl = regexp.MustCompile(`^import\s+(?:static\s+)?(` + qualified + `(?:\s*\.\s*\*)?)$`)
	dotSpace   = regexp.MustCompile(`\s*\.\s*`)
)

func ValidTarget(kind, name string) bool {
	if len(name) > 256 {
		return false
	}
	switch kind {
	case "file":
		return filename.MatchString(name)
	case "type", "method":
		return identifier.MatchString(name)
	}
	return false
}

// Java accepts one complete horizontal declaration. Keep original spelling;
// do not turn references, calls or fuzzy OCR guesses into navigation evidence.
func Java(line string) Declaration {
	if len(line) > 2048 || strings.ContainsAny(line, "\r\n") {
		return Declaration{}
	}
	s := strings.TrimSpace(line)
	if filename.MatchString(s) {
		return Declaration{"file", s, s}
	}
	for {
		a := annotation.FindString(s)
		if a == "" || strings.HasPrefix(s, "@interface ") {
			break
		}
		s = strings.TrimSpace(s[len(a):])
	}
	if i := strings.Index(s, "//"); i >= 0 {
		s = s[:i]
	}
	if i := strings.IndexAny(s, "{;"); i >= 0 {
		s = s[:i]
	}
	s = strings.TrimSpace(s)
	if m := typeDecl.FindStringSubmatch(s); m != nil {
		return Declaration{"type", m[1], s}
	}
	if m := importDecl.FindStringSubmatch(s); m != nil {
		return Declaration{"import", dotSpace.ReplaceAllString(m[1], "."), dotSpace.ReplaceAllString(s, ".")}
	}
	if m := method.FindStringSubmatch(s); m != nil {
		switch m[1] {
		case "return", "throw", "new", "yield", "case", "assert", "if", "while", "switch", "for", "else", "do", "try", "catch", "public", "private", "protected", "static", "final", "default":
			return Declaration{}
		}
		return Declaration{"method", m[2], s}
	}
	// Omit field values, including string literals, from compact results.
	if head, _, ok := strings.Cut(s, "="); ok {
		s = strings.TrimSpace(head)
	}
	if m := field.FindStringSubmatch(s); m != nil {
		return Declaration{"field", m[2], s}
	}
	return Declaration{}
}
