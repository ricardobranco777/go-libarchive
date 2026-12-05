/* SPDX-License-Identifier: BSD-2-Clause */

package archive

import (
	"archive/tar"
	"bytes"
	"errors"
	"io"
	"io/fs"
	"os"
	"runtime"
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

// A pipe is an *os.File, which implements io.Seeker but cannot seek.
func TestPipe(t *testing.T) {
	data := makeTar(t)
	for _, skip := range []bool{false, true} {
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		go func() {
			_, _ = w.Write(data)
			_ = w.Close()
		}()
		if got := readAll(t, r, skip); len(got) != 5 {
			t.Errorf("skip=%v: got %d entries, want 5", skip, len(got))
		}
		_ = r.Close()
	}
}

// emptyReader returns (0, nil) between every chunk of data.
type emptyReader struct {
	r     io.Reader
	empty bool
}

func (e *emptyReader) Read(p []byte) (int, error) {
	e.empty = !e.empty
	if e.empty {
		return 0, nil
	}
	return e.r.Read(p[:min(len(p), 512)])
}

func TestEmptyReads(t *testing.T) {
	if got := readAll(t, &emptyReader{r: bytes.NewReader(makeTar(t))}, false); len(got) != 5 {
		t.Errorf("got %d entries, want 5", len(got))
	}
}

var errBoom = errors.New("boom")

type failReader struct{ r io.Reader }

func (f *failReader) Read(p []byte) (int, error) {
	n, err := f.r.Read(p)
	if err == io.EOF {
		return n, errBoom
	}
	return n, err
}

func TestReaderError(t *testing.T) {
	data := makeTar(t)
	err := Walk(&failReader{r: bytes.NewReader(data[:1024])}, func(h *Header) error {
		_, err := io.Copy(io.Discard, h)
		return err
	})
	if !errors.Is(err, errBoom) {
		t.Fatalf("got %v, want %v", err, errBoom)
	}
}

func TestUseAfterClose(t *testing.T) {
	ar, err := OpenReader(bytes.NewReader(makeTar(t)))
	if err != nil {
		t.Fatal(err)
	}
	h, err := ar.Next()
	if err != nil {
		t.Fatal(err)
	}
	if err := ar.Close(); err != nil {
		t.Fatal(err)
	}
	if err := ar.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
	if _, err := ar.Next(); !errors.Is(err, fs.ErrClosed) {
		t.Errorf("Next: %v", err)
	}
	if _, err := h.Read(make([]byte, 1)); !errors.Is(err, fs.ErrClosed) {
		t.Errorf("Read: %v", err)
	}
	if err := h.Skip(); !errors.Is(err, fs.ErrClosed) {
		t.Errorf("Skip: %v", err)
	}
}

func TestFinalizer(t *testing.T) {
	done := make(chan struct{})
	func() {
		ar, err := OpenReader(bytes.NewReader(makeTar(t)))
		if err != nil {
			t.Fatal(err)
		}
		runtime.AddCleanup(ar, func(struct{}) { close(done) }, struct{}{})
	}()
	for range 10 {
		runtime.GC()
		select {
		case <-done:
			return
		case <-time.After(10 * time.Millisecond):
		}
	}
	t.Fatal("unreferenced Archive was never collected")
}
