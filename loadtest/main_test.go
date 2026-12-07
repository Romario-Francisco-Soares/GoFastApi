package main

import (
	"bytes"
	"io"
	"mime"
	"mime/multipart"
	"os"
	"path/filepath"
	"testing"
)

func TestBuildMultipartBody(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "payload.bin")
	if err := os.WriteFile(path, []byte("hello multipart"), 0o600); err != nil {
		t.Fatal(err)
	}

	body, contentType, err := buildMultipartBody(config{
		upload:      path,
		uploadField: "file",
		uploadType:  "text/plain",
	})
	if err != nil {
		t.Fatal(err)
	}

	mediaType, params, err := mime.ParseMediaType(contentType)
	if err != nil {
		t.Fatal(err)
	}
	if mediaType != "multipart/form-data" || params["boundary"] == "" {
		t.Fatalf("content-type=%q params=%v", contentType, params)
	}

	reader := multipart.NewReader(bytes.NewReader(body), params["boundary"])
	part, err := reader.NextPart()
	if err != nil {
		t.Fatal(err)
	}
	if part.FormName() != "file" {
		t.Fatalf("form name=%q", part.FormName())
	}
	if part.FileName() != "payload.bin" {
		t.Fatalf("filename=%q", part.FileName())
	}
	if got := part.Header.Get("Content-Type"); got != "text/plain" {
		t.Fatalf("part content-type=%q", got)
	}
	data, err := io.ReadAll(part)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "hello multipart" {
		t.Fatalf("conteúdo=%q", data)
	}
	if _, err := reader.NextPart(); err != io.EOF {
		t.Fatalf("esperava fim do multipart, err=%v", err)
	}
}

func TestBuildMultipartBodyMissingFile(t *testing.T) {
	if _, _, err := buildMultipartBody(config{upload: filepath.Join(t.TempDir(), "nope")}); err == nil {
		t.Fatal("esperava erro para arquivo inexistente")
	}
}

func TestParseHeaders(t *testing.T) {
	headers, err := parseHeaders([]string{"Content-Type: text/plain", "X-Test: value"})
	if err != nil {
		t.Fatal(err)
	}
	if headers.Get("Content-Type") != "text/plain" || headers.Get("X-Test") != "value" {
		t.Fatalf("headers=%v", headers)
	}
	if _, err := parseHeaders([]string{"invalid"}); err == nil {
		t.Fatal("esperava erro para header inválido")
	}
}
