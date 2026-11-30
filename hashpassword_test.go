package main

import (
	"bytes"
	"io"
	"strings"
	"testing"

	"golang.org/x/crypto/bcrypt"
)

func TestRunHashPassword(t *testing.T) {
	var out bytes.Buffer
	if err := runHashPassword(strings.NewReader("s3cret pass\n"), &out, io.Discard); err != nil {
		t.Fatal(err)
	}
	hash := strings.TrimSpace(out.String())
	if err := bcrypt.CompareHashAndPassword([]byte(hash), []byte("s3cret pass")); err != nil {
		t.Fatalf("hash %q does not verify: %v", hash, err)
	}
	if err := runHashPassword(strings.NewReader("\n"), &out, io.Discard); err == nil {
		t.Fatal("empty password accepted")
	}
	if err := runHashPassword(strings.NewReader("short\n"), &out, io.Discard); err == nil || !strings.Contains(err.Error(), "至少") {
		t.Fatalf("short password: err = %v, want a Chinese length error", err)
	}
}
