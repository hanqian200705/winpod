//go:build !windows

package main

// 8.3 short names are an NTFS artifact; other filesystems have no second
// spelling for the same file.
func platformLongPath(path string) string { return path }
