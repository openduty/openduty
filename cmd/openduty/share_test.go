package main

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestShareBrowserFormat(t *testing.T) {
	path := filepath.Join(t.TempDir(), "example.log")
	data := "private log 🚀\n"
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		command                 string
		args                    []string
		query, page, kind, name string
	}{
		{"paste", nil, "kind=paste&ttl=86400&views=1", "pastebin", "paste", ""},
		{"paste", []string{"--ttl", "15m", "--views", "0", path}, "kind=paste&ttl=900&views=0", "pastebin", "paste", ""},
		{"send-file", []string{path}, "kind=file&ttl=86400&views=1", "send-file", "file", "example.log"},
	} {
		t.Run(tc.command, func(t *testing.T) {
			const id = "abcdefghijklmnopqrstuv"
			upload := make(chan []byte, 1)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				b, err := io.ReadAll(r.Body)
				if err != nil || r.Method != "POST" || r.URL.RequestURI() != "/api/share?"+tc.query || r.ContentLength != int64(len(b)) || r.Header.Get("Content-Type") != "application/octet-stream" || bytes.Contains(b, []byte(data)) || bytes.Contains(b, []byte("example.log")) {
					t.Error("unexpected upload")
				}
				upload <- b
				w.WriteHeader(201)
				json.NewEncoder(w).Encode(map[string]string{"id": id})
			}))
			defer srv.Close()
			var out, errs bytes.Buffer
			input := ""
			if tc.args == nil {
				input = data
			}
			if runShare(tc.command, tc.args, strings.NewReader(input), &out, &errs, srv.URL) != 0 {
				t.Fatal(errs.String())
			}
			encoded, ok := strings.CutPrefix(strings.TrimSuffix(out.String(), "\n"), srv.URL+"/tools/"+tc.page+"#"+id+".")
			key, err := base64.RawURLEncoding.DecodeString(encoded)
			if !ok || err != nil || len(key) != 32 {
				t.Fatal("invalid link")
			}
			block, _ := aes.NewCipher(key)
			gcm, _ := cipher.NewGCM(block)
			b := <-upload
			plain, err := gcm.Open(nil, b[:12], b[12:], nil)
			if err != nil {
				t.Fatal(err)
			}
			n := 4 + binary.BigEndian.Uint32(plain)
			var header struct{ Kind, Name string }
			if json.Unmarshal(plain[4:n], &header) != nil || header.Kind != tc.kind || header.Name != tc.name || string(plain[n:]) != data {
				t.Fatal("invalid vault payload")
			}
		})
	}
}

func TestShareRejectsInvalidInput(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("unexpected upload") }))
	defer srv.Close()
	for _, tc := range []struct {
		cmd, data string
		args      []string
	}{
		{"paste", "", nil}, {"paste", "\xff", nil}, {"paste", strings.Repeat("x", 512*1024+1), nil}, {"paste", "x", []string{"--ttl", "59s"}}, {"send-file", "x", []string{"--views", "0"}}, {"send-file", "x", []string{"--ttl", "169h"}},
	} {
		var out bytes.Buffer
		if runShare(tc.cmd, tc.args, strings.NewReader(tc.data), &out, io.Discard, srv.URL) == 0 || out.Len() != 0 {
			t.Error("invalid input accepted")
		}
	}
}
