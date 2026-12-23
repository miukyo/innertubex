//go:build windows

package models

import (
	"syscall"
	"unsafe"
)

var (
	kernel32                 = syscall.NewLazyDLL("kernel32.dll")
	procGetUserDefaultLocale = kernel32.NewProc("GetUserDefaultLocaleName")
)

// DefaultYouTubeLocale reads the system locale from Windows GetUserDefaultLocaleName.
func DefaultYouTubeLocale() YouTubeLocale {
	const localeNameMaxLength = 85
	buf := make([]uint16, localeNameMaxLength)
	ret, _, _ := procGetUserDefaultLocale.Call(uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
	if ret == 0 {
		return YouTubeLocale{}
	}
	return ParseLocaleTag(syscall.UTF16ToString(buf))
}
