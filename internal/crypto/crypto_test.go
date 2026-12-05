package crypto

import (
	"bytes"
	"testing"
)

func TestRoundTrip(t *testing.T) {
	b, err := New(bytes.Repeat([]byte{7}, 32))
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := b.Seal([]byte("p@ss"), []byte("source:1"))
	if err != nil {
		t.Fatal(err)
	}
	got, err := b.Open(sealed, []byte("source:1"))
	if err != nil || string(got) != "p@ss" {
		t.Fatalf("Open = %q, %v", got, err)
	}
	if _, err := b.Open(sealed, []byte("source:2")); err == nil {
		t.Error("Open with different aad should fail")
	}
	if _, err := New([]byte("short")); err == nil {
		t.Error("New with short key should fail")
	}
}
