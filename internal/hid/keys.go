package hid

import (
	"fmt"
	"strings"
)

// ASCII maps text to taps on an unmodified US keyboard. Validate the whole
// string first so that an unsupported character never leads to a partial paste.
func ASCII(text string) ([]string, error) {
	var taps []string
	const plain = "1234567890-=[]\\;',./`"
	const shifted = "!@#$%^&*()_+{}|:\"<>?~"
	for _, ch := range text {
		var key string
		switch {
		case ch == ' ':
			key = "SPACE"
		case ch == '\t':
			key = "TAB"
		case ch == '\n':
			key = "ENTER"
		case ch >= 'a' && ch <= 'z':
			key = strings.ToUpper(string(ch))
		case ch >= 'A' && ch <= 'Z':
			key = "SHIFT " + string(ch)
		case strings.ContainsRune(plain, ch):
			key = string(ch)
		case strings.ContainsRune(shifted, ch):
			key = "SHIFT " + string(plain[strings.IndexRune(shifted, ch)])
		default:
			return nil, fmt.Errorf("unsupported US keyboard character %U", ch)
		}
		taps = append(taps, "KEY "+key)
	}
	return taps, nil
}
