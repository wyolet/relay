// Package clientprofiletest reads the requests recorded from real clients in pkg/clientprofile/testdata.
package clientprofiletest

import (
	"bufio"
	"net/http"
	"os"
	"strings"
	"testing"
)

// Posts returns the headers of each POST request recorded in the file at path.
func Posts(t *testing.T, path string) []http.Header {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var posts []http.Header
	var current http.Header
	lines := bufio.NewScanner(f)
	lines.Buffer(nil, 1<<20)
	for lines.Scan() {
		line := lines.Text()
		switch request, isRequest := strings.CutPrefix(line, "=== "); {
		case isRequest:
			current = nil
			if strings.HasPrefix(request, "POST ") {
				current = http.Header{}
				posts = append(posts, current)
			}
		case line == "" || strings.HasPrefix(line, "--- body"):
			current = nil
		case current != nil:
			name, value, _ := strings.Cut(line, ": ")
			current.Add(name, value)
		}
	}
	if err := lines.Err(); err != nil {
		t.Fatal(err)
	}
	return posts
}
