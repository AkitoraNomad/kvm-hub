package codeview

import (
	"strings"
	"unicode"
)

// Distance gives the ordinary and OCR-folded Levenshtein distances. It never
// rewrites the declaration or changes the spelling shown to the caller.
type Distance struct {
	Raw    int `json:"raw"`
	Folded int `json:"folded"`
}

func fold(r rune) rune {
	r = unicode.ToLower(r)
	switch r {
	case 'm', 'n':
		return 'n'
	case '0', 'o':
		return 'o'
	case '1', 'i', 'l':
		return 'l'
	}
	return r
}

func edits(a, b []rune) int {
	row := make([]int, len(b)+1)
	for j := range row {
		row[j] = j
	}
	for i, x := range a {
		prev := row[0]
		row[0] = i + 1
		for j, y := range b {
			cost := 1
			if x == y {
				cost = 0
			}
			prev, row[j+1] = row[j+1], min(row[j]+1, row[j+1]+1, prev+cost)
		}
	}
	return row[len(b)]
}

// Candidate compares names of the same declaration kind. Exact matching is
// handled separately. Short labels and suffix-only matches are too ambiguous.
func Candidate(kind, want, got string) (Distance, bool) {
	if kind == "file" {
		want, got = strings.TrimSuffix(want, ".java"), strings.TrimSuffix(got, ".java")
	}
	a, b := []rune(want), []rune(got)
	n := len(a)
	budget := min(3, max(1, n/10))
	if n < 6 || len(b) < 6 || len(b) > n+budget || n > len(b)+budget || got == want {
		return Distance{}, false
	}
	d := Distance{Raw: edits(a, b)}
	if d.Raw > min(6, max(1, n/5)) {
		return Distance{}, false
	}
	for i, r := range a {
		a[i] = fold(r)
	}
	for i, r := range b {
		b[i] = fold(r)
	}
	d.Folded = edits(a, b)
	return d, d.Folded <= budget
}
