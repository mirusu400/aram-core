// Package zipname holds the ZIP member name sanitizer shared by the
// loader front-ends (zip-slip guard). The three per-loader copies were
// byte-identical; PHASE 4 consolidated them here (AUDIT §5 D11).
package zipname

import (
	"path"
	"strings"
	"unicode/utf8"

	"golang.org/x/text/encoding/korean"
)

func SafeName(name string) (string, bool) {
	name = strings.ReplaceAll(name, `\`, "/")
	if name == "" || strings.IndexByte(name, 0) >= 0 || strings.HasPrefix(name, "/") {
		return "", false
	}
	cleaned := path.Clean(name)
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") {
		return "", false
	}
	if strings.Contains(strings.Split(cleaned, "/")[0], ":") {
		return "", false
	}
	return cleaned, cleaned == name
}

// CaseKey folds ASCII letters without decoding or replacing the stored name.
// In CP949 an ASCII letter can also be the second byte of a Korean character.
// Only skip complete, decodable pairs, and prefer UTF-8 for valid UTF-8 names.
func CaseKey(name string) string {
	legacy := !utf8.ValidString(name)
	var folded []byte
	for i := 0; i < len(name); i++ {
		c := name[i]
		if legacy && c >= 0x81 && i+1 < len(name) && cp949Pair(c, name[i+1]) {
			i++
			continue
		}
		if c >= 'A' && c <= 'Z' {
			if folded == nil {
				folded = []byte(name)
			}
			folded[i] = c + 'a' - 'A'
		}
	}
	if folded == nil {
		return name
	}
	return string(folded)
}

func cp949Pair(lead, trail byte) bool {
	var dst [utf8.UTFMax]byte
	n, _, err := korean.EUCKR.NewDecoder().Transform(dst[:], []byte{lead, trail}, true)
	r, size := utf8.DecodeRune(dst[:n])
	return err == nil && r != utf8.RuneError && size == n
}

// Find uses the same equivalence as duplicate detection. Prefer a literal
// match, then choose deterministically even for formats allowing case aliases.
func Find(files map[string][]byte, requested string) (string, bool) {
	if _, ok := files[requested]; ok {
		return requested, true
	}
	key := CaseKey(requested)
	var found string
	for name := range files {
		if len(name) == len(requested) && CaseKey(name) == key && (found == "" || name < found) {
			found = name
		}
	}
	return found, found != ""
}
