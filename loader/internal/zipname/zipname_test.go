package zipname

import "testing"

func TestCaseKeyFoldsOnlyASCIILetters(t *testing.T) {
	if CaseKey("Dir/File.PNG") != CaseKey("dir/file.png") {
		t.Fatal("names that differ only by ASCII case must share a key")
	}
	if got := CaseKey("already/lower.png"); got != "already/lower.png" {
		t.Fatalf("lower-case name changed to %q", got)
	}
	// Two different CP949 names of the same length. Neither is valid UTF-8.
	first := "PT-L1800\xbf\xc0\xc7\xc2.jpg"
	second := "PT-L1800\xba\xed\xb7\xa2.jpg"
	if CaseKey(first) == CaseKey(second) {
		t.Fatal("different legacy-encoded names collapsed to one key")
	}
	if got, want := CaseKey(first), "pt-l1800\xbf\xc0\xc7\xc2.jpg"; got != want {
		t.Fatalf("legacy-encoded key = %q, want %q", got, want)
	}
}

func TestCaseKeyPreservesCP949Trails(t *testing.T) {
	if CaseKey("\x81A.PNG") == CaseKey("\x81a.png") {
		t.Fatal("case-folded a double-byte character")
	}
	for _, pair := range [][2]string{
		{"DIR/\x81AZ.PNG", "dir/\x81Az.png"},
		{"DIR/\xbf\xc0\xc7\xc2.MOD", "dir/\xbf\xc0\xc7\xc2.mod"},
		{"한글A.SGS", "한글a.sgs"},
		{"\xffA", "\xffa"},
	} {
		if got := CaseKey(pair[0]); got != pair[1] {
			t.Errorf("CaseKey(%q) = %q, want %q", pair[0], got, pair[1])
		}
	}
}

func TestFindUsesStoredBytesAndPrefersExactName(t *testing.T) {
	files := map[string][]byte{"\xbf\xc0\xc7\xc2.MOD": nil, "\xba\xed\xb7\xa2.mod": nil, "Game.MOD": nil, "game.mod": nil}
	if name, ok := Find(files, "\xbf\xc0\xc7\xc2.mod"); !ok || name != "\xbf\xc0\xc7\xc2.MOD" {
		t.Fatalf("matched %q, %t", name, ok)
	}
	if name, ok := Find(files, "game.mod"); !ok || name != "game.mod" {
		t.Fatalf("matched %q, %t", name, ok)
	}
}
