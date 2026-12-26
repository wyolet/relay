package scripts

import (
	"os"
	"path/filepath"
	"testing"

	"gopkg.in/yaml.v3"
)

type workflowStep struct {
	ID, If, Run, Uses string
	With              map[string]any
}

type workflowFile struct {
	path string
	text string
	Jobs map[string]struct{ Steps []workflowStep }
}

func readWorkflows(t *testing.T) []workflowFile {
	t.Helper()
	paths, err := filepath.Glob("../.github/workflows/*.yml")
	if err != nil {
		t.Fatal(err)
	}
	var workflows []workflowFile
	for _, path := range paths {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		workflow := workflowFile{path: path, text: string(raw)}
		if err := yaml.Unmarshal(raw, &workflow); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		workflows = append(workflows, workflow)
	}
	return workflows
}
