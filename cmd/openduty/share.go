package main

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"time"
	"unicode/utf8"
)

func runShare(command string, args []string, stdin io.Reader, stdout, stderr io.Writer, origin string) int {
	kind, page, limit, days, minViews, maxViews := "paste", "pastebin", 512<<10, 30, 0, 100
	if command == "send-file" {
		kind, page, limit, days, minViews, maxViews = "file", "send-file", 10<<20, 7, 1, 10
	}
	fs := flag.NewFlagSet(command, flag.ContinueOnError)
	fs.SetOutput(stderr)
	ttl := fs.Duration("ttl", 24*time.Hour, fmt.Sprintf("expiry from 1m to %dh", days*24))
	views := fs.Int("views", 1, fmt.Sprintf("allowed views (%d–%d)", minViews, maxViews))
	fs.Usage = func() {
		fmt.Fprintf(stderr, "Usage: openduty %s [options] [path | -]\nEncrypt locally and upload to openduty.com. Reads stdin by default. Keep the printed link private.\n", command)
		fs.PrintDefaults()
		if kind == "paste" {
			fmt.Fprintln(stderr, "Use --views 0 for unlimited views until expiry.")
		}
	}
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		return 2
	}
	if fs.NArg() > 1 || *views < minViews || *views > maxViews || *ttl < time.Minute || *ttl > time.Duration(days)*24*time.Hour || *ttl%time.Second != 0 {
		fs.Usage()
		return 2
	}
	name := ""
	if path := fs.Arg(0); path != "" && path != "-" {
		f, err := os.Open(path)
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		defer f.Close()
		stdin = f
		if kind == "file" {
			name = filepath.Base(path)
		}
	} else if kind == "file" {
		name = "stdin.log"
	}
	data, err := io.ReadAll(io.LimitReader(stdin, int64(limit)+1))
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	if len(data) == 0 || len(data) > limit {
		fmt.Fprintf(stderr, "Expected 1 to %d bytes. Nothing uploaded.\n", limit)
		return 1
	}
	if kind == "paste" && (!utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0) {
		fmt.Fprintln(stderr, "Expected UTF-8 text. Use openduty send-file for binary data.")
		return 1
	}
	link, err := uploadShare(origin, kind, page, name, data, int(*ttl/time.Second), *views)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	if _, err = fmt.Fprintln(stdout, link); err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	return 0
}

func uploadShare(origin, kind, page, name string, data []byte, ttl, views int) (string, error) {
	// The web vault decrypts a big-endian header length, JSON metadata and the original bytes.
	header, err := json.Marshal(map[string]string{"kind": kind, "name": name, "type": ""})
	if err != nil {
		return "", err
	}
	plain := binary.BigEndian.AppendUint32(nil, uint32(len(header)))
	plain = append(plain, header...)
	plain = append(plain, data...)
	key := make([]byte, 32)
	rand.Read(key)
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		return "", err
	}
	sealed := gcm.Seal(nil, nil, plain, nil)
	client := http.Client{Timeout: 30 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	endpoint := fmt.Sprintf("%s/api/share?kind=%s&ttl=%d&views=%d", origin, kind, ttl, views)
	resp, err := client.Post(endpoint, "application/octet-stream", bytes.NewReader(sealed))
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		return "", fmt.Errorf("share upload failed (HTTP %d)", resp.StatusCode)
	}
	var result struct {
		ID string `json:"id"`
	}
	if json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&result) != nil || !regexp.MustCompile(`^[A-Za-z0-9_-]{22}$`).MatchString(result.ID) {
		return "", fmt.Errorf("invalid share response")
	}
	return origin + "/tools/" + page + "#" + result.ID + "." + base64.RawURLEncoding.EncodeToString(key), nil
}
