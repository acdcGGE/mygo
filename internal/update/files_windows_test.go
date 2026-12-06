package update

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// The list is hidden, and an update rewrites a hidden one.
func TestFileListHidden(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, FileList)
	for _, entries := range [][]string{{"a"}, {"b"}} {
		if err := WriteFileList(dir, entries); err != nil {
			t.Fatal(err)
		}
		if b, _ := os.ReadFile(path); string(b) != entries[0]+"\n" {
			t.Errorf("the list holds %q, want %q", b, entries[0]+"\n")
		}
		p, _ := syscall.UTF16PtrFromString(path)
		a, err := syscall.GetFileAttributes(p)
		if err != nil {
			t.Fatal(err)
		}
		if a&syscall.FILE_ATTRIBUTE_HIDDEN == 0 {
			t.Errorf("the list has the attributes %#x, not hidden", a)
		}
	}
}
