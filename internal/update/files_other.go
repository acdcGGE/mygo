//go:build !windows

package update

// hide does nothing: the dot of a name hides the file.
func hide(string) {}
