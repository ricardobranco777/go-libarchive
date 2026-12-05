/* SPDX-License-Identifier: BSD-2-Clause */

package archive

/*
#include <archive.h>
#include <archive_entry.h>
#include <errno.h>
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

// archive_set_error is variadic, which cgo cannot call directly.
static void my_set_error(struct archive *a, int code, const char *msg) {
	archive_set_error(a, code, "%s", msg);
}
*/
import "C"

import (
	"errors"
	"io"
	"io/fs"
	"runtime"
	"runtime/cgo"
	"strings"
	"time"
	"unsafe"
)

const (
	// readBufSize is the size of the buffer handed to libarchive by the read callback.
	readBufSize = 32 * 1024
	// maxEmptyReads is how many consecutive (0, nil) reads are tolerated
	// before giving up with io.ErrNoProgress (same limit as bufio).
	maxEmptyReads = 100
	// maxRetries bounds how often an operation returning ARCHIVE_RETRY is retried.
	maxRetries = 100
)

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
	a := h.a
	if a.c == nil {
		return 0, fs.ErrClosed
	}
	if len(p) == 0 {
		return 0, nil
	}
	defer runtime.KeepAlive(a)

	for range maxRetries {
		n := C.archive_read_data(a.c, unsafe.Pointer(&p[0]), C.size_t(len(p)))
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
			return 0, a.wrapError("archive_read_data")
		}
	}
	return 0, a.wrapError("archive_read_data")
}

// Skip entry by draining data for non-io.Seeker readers
func (h *Header) Skip() error {
	a := h.a
	if a.c == nil {
		return fs.ErrClosed
	}
	defer runtime.KeepAlive(a)

	if r := C.archive_read_data_skip(a.c); r != C.ARCHIVE_OK && r != C.ARCHIVE_WARN {
		return a.wrapError("archive_read_data_skip")
	}
	return nil
}

type readerState struct {
	r       io.Reader
	seeker  io.Seeker      // nil if r is not actually seekable
	buf     unsafe.Pointer // C memory, as libarchive keeps using it after the callback returns
	pending error          // error returned by r along with data, reported on the next read
	err     error          // last error from r, exposed through Error.Err
}

// Archive is an opened libarchive reader.
type Archive struct {
	c      *C.struct_archive
	handle cgo.Handle   // refers to rs, not to the Archive, so the finalizer can run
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

// wrapError builds an error from libarchive's error state, attaching
// the underlying reader's error if that is what caused the failure.
func (a *Archive) wrapError(message string) error {
	err := wrapArchiveError(a.c, message)
	if a.rs != nil && a.rs.err != nil {
		var e *Error
		if errors.As(err, &e) {
			e.Err = a.rs.err
		}
	}
	return err
}

// Next advances to the next entry in the archive.
// It returns io.EOF when there are no more entries.
func (a *Archive) Next() (*Header, error) {
	if a.c == nil {
		return nil, fs.ErrClosed
	}
	defer runtime.KeepAlive(a)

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
		return nil, a.wrapError("archive_read_next_header2")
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
// It is safe to call multiple times. Using the archive or any
// of its headers after Close returns fs.ErrClosed.
func (a *Archive) Close() error {
	if a.c == nil {
		return nil
	}
	runtime.SetFinalizer(a, nil)
	r := C.archive_read_free(a.c)
	a.c = nil
	if a.handle != 0 {
		a.handle.Delete()
		a.handle = 0
	}
	if a.rs != nil {
		C.free(a.rs.buf)
		a.rs.buf = nil
	}
	if r == C.ARCHIVE_OK || r == C.ARCHIVE_WARN {
		return nil
	}
	return errors.New("libarchive: archive_read_free failed")
}

// setError records err and reports it to libarchive.
func (rs *readerState) setError(a *C.struct_archive, err error) {
	rs.err = err
	msg := C.CString(err.Error())
	defer C.free(unsafe.Pointer(msg))
	C.my_set_error(a, C.EIO, msg)
}

// readResult converts a terminal reader error into a read callback result.
func (rs *readerState) readResult(a *C.struct_archive, err error) C.ssize_t {
	if err == io.EOF {
		return 0
	}
	rs.setError(a, err)
	return C.ARCHIVE_FATAL
}

//export goReadCallback
func goReadCallback(a *C.struct_archive, clientData C.uintptr_t, buf *unsafe.Pointer) C.ssize_t {
	rs := cgo.Handle(uintptr(clientData)).Value().(*readerState)

	if err := rs.pending; err != nil {
		rs.pending = nil
		return rs.readResult(a, err)
	}

	p := unsafe.Slice((*byte)(rs.buf), readBufSize)
	for range maxEmptyReads {
		n, err := rs.r.Read(p)
		if n > 0 {
			rs.pending = err
			*buf = rs.buf
			return C.ssize_t(n)
		}
		if err != nil {
			return rs.readResult(a, err)
		}
	}
	return rs.readResult(a, io.ErrNoProgress)
}

//export goSeekCallback
func goSeekCallback(a *C.struct_archive, clientData C.uintptr_t, offset C.int64_t, whence C.int) C.int64_t {
	rs := cgo.Handle(uintptr(clientData)).Value().(*readerState)

	// SEEK_SET, SEEK_CUR and SEEK_END match io.SeekStart, io.SeekCurrent and io.SeekEnd.
	n, err := rs.seeker.Seek(int64(offset), int(whence))
	if err != nil {
		rs.setError(a, err)
		return C.ARCHIVE_FATAL
	}
	rs.pending = nil
	return C.int64_t(n)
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
		buf: C.malloc(readBufSize),
	}
	if ar.rs.buf == nil {
		_ = ar.Close()
		return nil, errors.New("libarchive: out of memory")
	}

	// Only let libarchive seek if r really supports it: types like *os.File
	// implement io.Seeker even when they wrap a pipe.
	if s, ok := r.(io.Seeker); ok {
		if _, err := s.Seek(0, io.SeekCurrent); err == nil {
			ar.rs.seeker = s
		}
	}

	ar.handle = cgo.NewHandle(ar.rs)

	if ar.rs.seeker != nil {
		if C.archive_read_set_seek_callback(ar.c, C.seek_cb()) != C.ARCHIVE_OK {
			err := ar.wrapError("archive_read_set_seek_callback")
			_ = ar.Close()
			return nil, err
		}
	}

	if r := C.my_libarchive_open(ar.c, C.uintptr_t(ar.handle)); r != C.ARCHIVE_OK && r != C.ARCHIVE_WARN {
		err := ar.wrapError("archive_read_open")
		_ = ar.Close()
		return nil, err
	}

	return ar, nil
}
