/* SPDX-License-Identifier: BSD-2-Clause */

package archive

/*
#include <archive.h>
*/
import "C"

import (
	"fmt"
)

// Error wraps libarchive's error state for an archive.
type Error struct {
	Code int
	Msg  string
	Err  error // underlying reader error that caused the failure, if any
}

// Unwrap returns the underlying reader error, if any.
func (e *Error) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

func (e *Error) Error() string {
	if e == nil {
		return "<nil>"
	}
	if e.Msg != "" {
		return e.Msg
	}
	return fmt.Sprintf("libarchive error code %d", e.Code)
}

// wrapArchiveError reads errno and error string from the archive
// and returns a Go error.
func wrapArchiveError(a *C.struct_archive, message string) error {
	if a == nil {
		return &Error{
			Code: 0,
			Msg:  message,
		}
	}
	code := int(C.archive_errno(a))
	msg := C.archive_error_string(a)
	if msg == nil {
		return &Error{
			Code: code,
			Msg:  message,
		}
	}
	return &Error{
		Code: code,
		Msg:  fmt.Sprintf("%s: %s", message, C.GoString(msg)),
	}
}
