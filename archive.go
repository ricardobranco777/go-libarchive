/* SPDX-License-Identifier: BSD-2-Clause */

package archive

/*
#include <archive.h>
#include <archive_entry.h>
#include <stdlib.h>
extern ssize_t goReadCallback(struct archive*, uintptr_t, void**);
extern int64_t goSeekCallback(struct archive*, uintptr_t, int64_t, int);
extern int goCloseCallback(struct archive*, uintptr_t);

static int my_libarchive_open(struct archive *a, uintptr_t client_data) {
	return archive_read_open(a, (void *)client_data, NULL,
		(archive_read_callback *)goReadCallback,
		(archive_close_callback *)goCloseCallback);
}

static archive_seek_callback *seek_cb() {
	return (archive_seek_callback *)goSeekCallback;
}
*/
import "C"

import (
	"errors"
	"io"
	"runtime"
	"runtime/cgo"
	"strings"
	"time"
	"unsafe"
)

// maxRetries bounds how often an operation returning ARCHIVE_RETRY is retried.
const maxRetries = 100

// Header represents a single entry (file, dir, symlink, ...) in an archive.
type Header struct {
	Pathname string    // Name of file entry
	Linkname string    // Target name of symlink or hardlink
	Uname    string    // User name of owner
	Gname    string    // Group name of owner
	Uid      int64     // User ID of owner
	Gid      int64     // Group ID of owner
	Modified time.Time // Modification time (zero if not set)
	UnixMode uint32    // Permission and mode bits
	a        *Archive
	size     int64 // Logical file size in bytes
}

// Read reads data from the current entry into p.
//
// It implements io.Reader. It returns 0, io.EOF when the entry is fully read.
func (h *Header) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}

	for range maxRetries {
		n := C.archive_read_data(h.a.c, unsafe.Pointer(&p[0]), C.size_t(len(p)))
		switch {
		case n > 0:
			return int(n), nil
		case n == 0:
			// End of entry data.
			return 0, io.EOF
		case n == C.ARCHIVE_RETRY || n == C.ARCHIVE_WARN:
			// Non-fatal: any data is still buffered, so just try again.
			continue
		default:
			return 0, wrapArchiveError(h.a.c, "archive_read_data")
		}
	}
	return 0, wrapArchiveError(h.a.c, "archive_read_data")
}

// Skip entry by draining data for non-io.Seeker readers
func (h *Header) Skip() error {
	if r := C.archive_read_data_skip(h.a.c); r != C.ARCHIVE_OK && r != C.ARCHIVE_WARN {
		return wrapArchiveError(h.a.c, "archive_read_data_skip")
	}
	return nil
}

type readerState struct {
	r   io.Reader
	buf []byte
}

// Archive is an opened libarchive reader.
type Archive struct {
	c      *C.struct_archive
	handle cgo.Handle
	rs     *readerState // streaming state for OpenReader
}

// newArchive creates a new libarchive reader and enables all filters/formats.
func newArchive() (*Archive, error) {
	a := C.archive_read_new()
	if a == nil {
		return nil, errors.New("libarchive: archive_read_new failed")
	}

	// Enable all filters and formats. You can restrict this later if desired.
	if C.archive_read_support_filter_all(a) != C.ARCHIVE_OK {
		err := wrapArchiveError(a, "archive_read_support_filter_all")
		C.archive_read_free(a)
		return nil, err
	}
	if C.archive_read_support_format_all(a) != C.ARCHIVE_OK {
		err := wrapArchiveError(a, "archive_read_support_format_all")
		C.archive_read_free(a)
		return nil, err
	}

	ar := &Archive{c: a}
	runtime.SetFinalizer(ar, func(ar *Archive) {
		_ = ar.Close()
	})
	return ar, nil
}

// Next advances to the next entry in the archive.
// It returns io.EOF when there are no more entries.
func (a *Archive) Next() (*Header, error) {
	entry := C.archive_entry_new()
	if entry == nil {
		return nil, errors.New("libarchive: archive_entry_new failed")
	}
	defer C.archive_entry_free(entry)

	var r C.int
	for range maxRetries {
		if r = C.archive_read_next_header2(a.c, entry); r != C.ARCHIVE_RETRY {
			break
		}
	}

	switch r {
	case C.ARCHIVE_EOF:
		return nil, io.EOF
	case C.ARCHIVE_OK, C.ARCHIVE_WARN:
		// ARCHIVE_WARN means the header was read but something non-critical
		// failed, e.g. a name could not be converted to the current locale.
		return a.newHeader(entry), nil
	default:
		return nil, wrapArchiveError(a.c, "archive_read_next_header2")
	}
}

// entryString prefers the UTF-8 form of a string, as is customary in Go,
// and falls back to the raw multibyte form if conversion fails.
func entryString(utf8, mbs *C.char) string {
	if utf8 != nil {
		return C.GoString(utf8)
	}
	return C.GoString(mbs)
}

func (a *Archive) newHeader(entry *C.struct_archive_entry) *Header {
	pathname := entryString(C.archive_entry_pathname_utf8(entry), C.archive_entry_pathname(entry))
	// Archive paths always use '/'. Keep "/" itself intact.
	if p := strings.TrimRight(pathname, "/"); p != "" {
		pathname = p
	}

	h := &Header{
		Pathname: pathname,
		UnixMode: uint32(C.archive_entry_mode(entry)),
		Uid:      int64(C.archive_entry_uid(entry)),
		Gid:      int64(C.archive_entry_gid(entry)),
		Uname:    entryString(C.archive_entry_uname_utf8(entry), C.archive_entry_uname(entry)),
		Gname:    entryString(C.archive_entry_gname_utf8(entry), C.archive_entry_gname(entry)),
		a:        a,
		size:     int64(C.archive_entry_size(entry)),
	}

	if C.archive_entry_mtime_is_set(entry) != 0 {
		h.Modified = time.Unix(int64(C.archive_entry_mtime(entry)), int64(C.archive_entry_mtime_nsec(entry)))
	}

	if C.archive_entry_filetype(entry) == C.AE_IFLNK {
		h.Linkname = entryString(C.archive_entry_symlink_utf8(entry), C.archive_entry_symlink(entry))
	} else if C.archive_entry_hardlink(entry) != nil {
		h.Linkname = entryString(C.archive_entry_hardlink_utf8(entry), C.archive_entry_hardlink(entry))
	}

	return h
}

// Close closes the archive and frees associated C resources.
// It is safe to call multiple times.
func (a *Archive) Close() error {
	if a.c == nil {
		return nil
	}
	r := C.archive_read_free(a.c)
	a.c = nil
	if a.handle != 0 {
		a.handle.Delete()
		a.handle = 0
	}
	if r == C.ARCHIVE_OK || r == C.ARCHIVE_WARN {
		return nil
	}
	return errors.New("libarchive: archive_read_free failed")
}

//export goReadCallback
func goReadCallback(a *C.struct_archive, clientData C.uintptr_t, buf *unsafe.Pointer) C.ssize_t {
	h := cgo.Handle(uintptr(clientData))
	ar := h.Value().(*Archive)

	n, err := ar.rs.r.Read(ar.rs.buf)
	if n > 0 {
		*buf = unsafe.Pointer(&ar.rs.buf[0])
		return C.ssize_t(n)
	}
	if err == io.EOF {
		return C.ssize_t(0)
	}
	return C.ssize_t(-1)
}

//export goSeekCallback
func goSeekCallback(a *C.struct_archive, clientData C.uintptr_t, offset C.int64_t, whence C.int) C.int64_t {
	h := cgo.Handle(uintptr(clientData))
	ar := h.Value().(*Archive)

	if s, ok := ar.rs.r.(io.Seeker); ok {
		n, err := s.Seek(int64(offset), int(whence))
		if err == nil {
			return C.int64_t(n)
		}
	}
	return C.int64_t(-1)
}

//export goCloseCallback
func goCloseCallback(a *C.struct_archive, clientData C.uintptr_t) C.int {
	return C.ARCHIVE_OK
}

// Returns an Archive for r or error
func OpenReader(r io.Reader) (*Archive, error) {
	ar, err := newArchive()
	if err != nil {
		return nil, err
	}

	ar.rs = &readerState{
		r:   r,
		buf: make([]byte, 32*1024),
	}

	ar.handle = cgo.NewHandle(ar)

	// If the underlying reader also implements io.Seeker,
	// tell libarchive it can try to seek.
	if _, ok := r.(io.Seeker); ok {
		if C.archive_read_set_seek_callback(ar.c, C.seek_cb()) != C.ARCHIVE_OK {
			err := wrapArchiveError(ar.c, "archive_read_set_seek_callback")
			_ = ar.Close()
			return nil, err
		}
	}

	if r := C.my_libarchive_open(ar.c, C.uintptr_t(ar.handle)); r != C.ARCHIVE_OK && r != C.ARCHIVE_WARN {
		err := wrapArchiveError(ar.c, "archive_read_open")
		_ = ar.Close()
		return nil, err
	}

	return ar, nil
}
