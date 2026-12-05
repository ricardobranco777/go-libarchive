//go:build !windows
// +build !windows

package archive

/*
#cgo freebsd CFLAGS: -I/usr/local/include
#cgo freebsd LDFLAGS: -L/usr/local/lib -larchive

#cgo linux pkg-config: libarchive

// Homebrew's libarchive is keg-only: /opt/homebrew on Apple Silicon, /usr/local on Intel.
#cgo darwin CFLAGS: -I/opt/homebrew/opt/libarchive/include -I/usr/local/opt/libarchive/include -I/opt/homebrew/include -I/usr/local/include
#cgo darwin LDFLAGS: -L/opt/homebrew/opt/libarchive/lib -L/usr/local/opt/libarchive/lib -L/opt/homebrew/lib -L/usr/local/lib -larchive
*/
import "C"
