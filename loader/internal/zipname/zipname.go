// Package zipname holds the ZIP member name sanitizer shared by the
// loader front-ends (zip-slip guard). The three per-loader copies were
// byte-identical; PHASE 4 consolidated them here (AUDIT §5 D11).
package zipname

import (
	"path"
	"strings"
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

// CaseKey is the key under which two member names that differ only by letter
// case collide. It folds ASCII letters and keeps every other byte: a ZIP made
// on a handset-era PC stores names in a legacy code page such as CP949, and
// strings.ToLower turns each byte that is not valid UTF-8 into the same
// replacement character, so two different Korean names of equal length became
// one key and the archive was refused as holding duplicates.
func CaseKey(name string) string {
	for index := 0; index < len(name); index++ {
		if c := name[index]; c >= 'A' && c <= 'Z' {
			folded := []byte(name)
			for ; index < len(folded); index++ {
				if c := folded[index]; c >= 'A' && c <= 'Z' {
					folded[index] = c + 'a' - 'A'
				}
			}
			return string(folded)
		}
	}
	return name
}
