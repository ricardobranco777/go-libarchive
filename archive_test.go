/* SPDX-License-Identifier: BSD-2-Clause */

package archive

import (
	"archive/tar"
	"bytes"
	"io"
	"io/fs"
	"testing"
	"time"
)

const bigSize = 200_000 // larger than libarchive's 64 KiB seek-to-skip threshold

func makeTar(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	mtime := time.Unix(1700000000, 0)
	add := func(h *tar.Header, data []byte) {
		h.ModTime = mtime
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	add(&tar.Header{Name: "/", Typeflag: tar.TypeDir, Mode: 0o755}, nil)
	add(&tar.Header{Name: "big", Typeflag: tar.TypeReg, Mode: 0o644, Size: bigSize}, bytes.Repeat([]byte{'x'}, bigSize))
	add(&tar.Header{Name: "small", Typeflag: tar.TypeReg, Mode: 0o4755, Size: 3}, []byte("hi\n"))
	add(&tar.Header{Name: "hard", Typeflag: tar.TypeLink, Linkname: "small"}, nil)
	add(&tar.Header{Name: "sym", Typeflag: tar.TypeSymlink, Linkname: "small", Mode: 0o777}, nil)
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func readAll(t *testing.T, r io.Reader, skip bool) map[string]*Header {
	t.Helper()
	got := map[string]*Header{}
	err := Walk(r, func(h *Header) error {
		got[h.Name()] = h
		if skip {
			return h.Skip()
		}
		return nil
	})
	if err != nil {
		t.Fatalf("Walk: %v", err)
	}
	return got
}

func TestHeaders(t *testing.T) {
	got := readAll(t, bytes.NewReader(makeTar(t)), false)

	if h := got["/"]; h == nil || !h.IsDir() {
		t.Errorf(`"/" entry missing or not a dir: %+v`, h)
	}
	if h := got["big"]; h == nil || h.Size() != bigSize {
		t.Errorf("big: %+v", h)
	}
	if h := got["small"]; h == nil {
		t.Error("small missing")
	} else {
		if want := fs.FileMode(0o755) | fs.ModeSetuid; h.Mode() != want {
			t.Errorf("small mode = %v, want %v", h.Mode(), want)
		}
		if !h.ModTime().Equal(time.Unix(1700000000, 0)) {
			t.Errorf("small mtime = %v", h.ModTime())
		}
	}
	if h := got["hard"]; h == nil || h.Linkname != "small" {
		t.Errorf("hardlink: %+v", h)
	}
	if h := got["sym"]; h == nil || h.Linkname != "small" || h.Mode()&fs.ModeSymlink == 0 {
		t.Errorf("symlink: %+v", h)
	}
}
