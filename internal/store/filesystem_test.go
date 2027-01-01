package store

import (
	"context"
	"strings"
	"testing"
)

func TestFileStorePutVerifiesDigestAndReadsBack(t *testing.T) {
	root := t.TempDir()
	fs, err := NewFileStore(root)
	if err != nil {
		t.Fatal(err)
	}
	digest := "sha256:" + "2cf24dba5fb0a30e26e83b2ac5b9e29e1b161e5c1fa7425e73043362938b9824"
	if err := fs.Put(context.Background(), digest, strings.NewReader("hello")); err != nil {
		t.Fatal(err)
	}
	ok, err := fs.Has(context.Background(), digest)
	if err != nil || !ok {
		t.Fatalf("has=%v err=%v", ok, err)
	}
	body, err := fs.Open(context.Background(), digest)
	if err != nil {
		t.Fatal(err)
	}
	defer body.Close()
	data := make([]byte, 5)
	if _, err := body.Read(data); err != nil {
		t.Fatal(err)
	}
	if string(data) != "hello" {
		t.Fatalf("got %q", data)
	}
}

func TestFileStoreRejectsDigestMismatch(t *testing.T) {
	fs, err := NewFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	err = fs.Put(context.Background(), "sha256:"+strings.Repeat("0", 64), strings.NewReader("hello"))
	if err == nil {
		t.Fatal("expected digest mismatch")
	}
}
