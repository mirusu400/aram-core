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
	first := "PT-L1800¿ÀÇÂ.jpg"
	second := "PT-L1800ºí·¢.jpg"
	if CaseKey(first) == CaseKey(second) {
		t.Fatal("different legacy-encoded names collapsed to one key")
	}
	if got, want := CaseKey(first), "pt-l1800¿ÀÇÂ.jpg"; got != want {
		t.Fatalf("legacy-encoded key = %q, want %q", got, want)
	}
}
