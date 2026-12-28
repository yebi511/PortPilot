package transfers

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"testing"
)

type limitedWriter struct {
	buf    []byte
	max    int
	failAt int64
}

func (w *limitedWriter) WriteAt(b []byte, off int64) (int, error) {
	n := min(len(b), w.max)
	if w.failAt >= 0 {
		n = min(n, int(w.failAt-off))
	}
	copy(w.buf[int(off):], b[:n])
	if w.failAt >= 0 && off+int64(n) == w.failAt {
		return n, io.ErrClosedPipe
	}
	return n, nil
}

func TestStreamPartialWrites(t *testing.T) {
	payload := []byte("a moderately sized payload")
	w := &limitedWriter{buf: make([]byte, len(payload)), max: 3, failAt: -1}
	offset, err := CopyBytes(context.Background(), bytes.NewReader(payload), w, 0, int64(len(payload)), nil)
	if err != nil || offset != int64(len(payload)) || !bytes.Equal(w.buf, payload) {
		t.Fatalf("stream: %d %v", offset, err)
	}
	w = &limitedWriter{buf: make([]byte, len(payload)), max: 4, failAt: 10}
	last := int64(0)
	offset, err = CopyBytes(context.Background(), bytes.NewReader(payload), w, 0, int64(len(payload)), func(n int64) error { last = n; return nil })
	if !errors.Is(err, io.ErrClosedPipe) || offset != 10 || last != 10 || !bytes.Equal(w.buf[:10], payload[:10]) {
		t.Fatalf("partial progress %d %d %v", offset, last, err)
	}
	w.failAt = -1
	offset, err = CopyBytes(context.Background(), bytes.NewReader(payload), w, offset, int64(len(payload)), nil)
	if err != nil || !bytes.Equal(w.buf, payload) {
		t.Fatalf("resume %d %v", offset, err)
	}
}

func TestStreamingDigestChecksWrittenBytes(t *testing.T) {
	ctx := context.Background()
	payload := []byte("a moderately sized payload")
	w := &limitedWriter{buf: make([]byte, len(payload)), max: 3, failAt: -1}
	hash := sha256.New()
	if _, err := copyBytes(ctx, bytes.NewReader(payload), w, 0, int64(len(payload)), nil, hash); err != nil {
		t.Fatal(err)
	}
	want := sha256.Sum256(payload)
	if !bytes.Equal(hash.Sum(nil), want[:]) {
		t.Fatal("incorrect digest for partial writes")
	}
}
