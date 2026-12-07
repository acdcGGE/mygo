package update

import "syscall"

// hide sets the hidden attribute of the file at path, if it can: a shown
// file works the same.
func hide(path string) {
	p, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return
	}
	if a, err := syscall.GetFileAttributes(p); err == nil {
		_ = syscall.SetFileAttributes(p, a|syscall.FILE_ATTRIBUTE_HIDDEN)
	}
}
