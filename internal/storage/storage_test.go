package storage_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"testing"

	"valisgo/internal/storage"

	"gocloud.dev/blob"
	_ "gocloud.dev/blob/memblob"
)

func TestBlobStorage(t *testing.T) {
	ctx := context.Background()
	bucket, err := blob.OpenBucket(ctx, "mem://")
	if err != nil {
		t.Fatalf("failed to open mem bucket: %v", err)
	}
	defer bucket.Close()

	store := storage.NewBlobStorage(bucket)

	key := "test-file.txt"
	content := []byte("hello world")

	err = store.Put(ctx, key, bytes.NewReader(content))
	if err != nil {
		t.Fatalf("Put failed: %v", err)
	}

	rc, err := store.Get(ctx, key)
	if err != nil {
		t.Fatalf("Get failed: %v", err)
	}
	defer rc.Close()

	got, err := io.ReadAll(rc)
	if err != nil {
		t.Fatalf("failed to read from Get: %v", err)
	}
	if !bytes.Equal(got, content) {
		t.Errorf("expected %q, got %q", content, got)
	}

	err = store.Delete(ctx, key)
	if err != nil {
		t.Fatalf("Delete failed: %v", err)
	}

	_, err = store.Get(ctx, key)
	if err == nil {
		t.Error("expected error getting deleted file, got nil")
	}
}

type failingReader struct {
	data []byte
	read bool
	err  error
}

func (r *failingReader) Read(p []byte) (int, error) {
	if !r.read {
		r.read = true
		n := copy(p, r.data)
		return n, nil
	}
	return 0, r.err
}

type cancelOnEOFReader struct {
	data   []byte
	cancel context.CancelFunc
}

func (r *cancelOnEOFReader) Read(p []byte) (int, error) {
	n := copy(p, r.data)
	r.cancel()
	return n, io.EOF
}

func TestBlobStoragePutAbortsOnReadError(t *testing.T) {
	ctx := context.Background()
	bucket, err := blob.OpenBucket(ctx, "mem://")
	if err != nil {
		t.Fatalf("failed to open mem bucket: %v", err)
	}
	defer bucket.Close()

	store := storage.NewBlobStorage(bucket)
	readErr := errors.New("stream interrupted")

	err = store.Put(ctx, "partial.txt", &failingReader{data: []byte("partial"), err: readErr})
	if !errors.Is(err, readErr) {
		t.Fatalf("expected error %v, got %v", readErr, err)
	}

	if _, err := store.Get(ctx, "partial.txt"); err == nil {
		t.Fatal("expected partial blob not to be committed after read error")
	}
}

func TestBlobStoragePutReturnsCloseError(t *testing.T) {
	bucket, err := blob.OpenBucket(context.Background(), "mem://")
	if err != nil {
		t.Fatalf("failed to open mem bucket: %v", err)
	}
	defer bucket.Close()

	store := storage.NewBlobStorage(bucket)

	ctx, cancel := context.WithCancel(context.Background())
	err = store.Put(ctx, "canceled.txt", &cancelOnEOFReader{data: []byte("hello"), cancel: cancel})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled from writer Close, got %v", err)
	}
}
