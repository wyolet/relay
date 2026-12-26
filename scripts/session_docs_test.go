package scripts

import (
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"uuid"

	v1 "github.com/wyolet/relay/sdk/v1"
)

var (
	sessionConfigMember = regexp.MustCompile(`"session_config":\s*`)
	// sessionIDLiterals find an id written out: in a Go SessionConfig, a session path, a query and a session header.
	sessionIDLiterals = []*regexp.Regexp{
		regexp.MustCompile("SessionConfig\\{[^}]*?\\bID:\\s*[\"`]([^\"`]*)[\"`]"),
		regexp.MustCompile("SessionConfig\\{[^}]*?\\bParentID:\\s*[\"`]([^\"`]*)[\"`]"),
		regexp.MustCompile("/sessions/[^/\\s\"`]+/([^/?\\s\"`)]+)"),
		regexp.MustCompile("\\b(?:session_id|parent_id)=([^&\\s\"`)]+)"),
		regexp.MustCompile("X-WR-(?:Parent-)?Session(?:: |\"\\s*:\\s*\")([^\"'\\s`]+)"),
	}
)

// Published examples are copied, and a copied id that is not unique makes two sessions one.
func TestPublishedSessionExamplesUseUUIDs(t *testing.T) {
	examples := 0
	for _, path := range publishedFiles(t) {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		text := string(raw)
		for _, at := range sessionConfigMember.FindAllStringIndex(text, -1) {
			var c v1.SessionConfig
			if err := json.NewDecoder(strings.NewReader(text[at[1]:])).Decode(&c); err != nil {
				t.Errorf("%s: session_config of an example: %v", path, err)
				continue
			}
			examples++
			wantUUID(t, path, c.ID)
			if c.ParentID != "" {
				wantUUID(t, path, c.ParentID)
			}
		}
		for _, literal := range sessionIDLiterals {
			for _, m := range literal.FindAllStringSubmatch(text, -1) {
				if placeholder := strings.ContainsAny(m[1][:min(1, len(m[1]))], "<{$"); !placeholder {
					wantUUID(t, path, m[1])
				}
			}
		}
	}
	if examples == 0 {
		t.Error("no session_config example found")
	}
}

func wantUUID(t *testing.T, path, id string) {
	t.Helper()
	if _, err := uuid.Parse(id); err != nil {
		t.Errorf("%s: session id %q in an example is not a UUID", path, id)
	}
}

// publishedFiles lists the documentation, and the SDK's code and examples without its other tests and internal packages.
func publishedFiles(t *testing.T) []string {
	t.Helper()
	files := []string{"../README.md"}
	for _, root := range []string{"../docs", "../sdk"} {
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			name := d.Name()
			if d.IsDir() && name == "internal" {
				return filepath.SkipDir
			}
			page := strings.HasSuffix(name, ".md") || strings.HasSuffix(name, ".mdx")
			code := strings.HasSuffix(name, ".go") && (!strings.HasSuffix(name, "_test.go") || strings.HasPrefix(name, "example"))
			if page || code {
				files = append(files, path)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	return files
}
