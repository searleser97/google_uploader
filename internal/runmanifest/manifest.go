package runmanifest

import (
	"encoding/json"
	"os"
	"path/filepath"

	"github.com/searleser97/media_workflow_tools/internal/picksession"
)

type Copied struct {
	Paths []string `json:"paths"`
}

type Organized struct {
	Images []picksession.Candidate `json:"images"`
}

func LoadCopied(path string) (Copied, error) {
	var manifest Copied
	data, err := os.ReadFile(path)
	if err != nil {
		return manifest, err
	}
	err = json.Unmarshal(data, &manifest)
	return manifest, err
}

func LoadOrganized(path string) (Organized, error) {
	var manifest Organized
	data, err := os.ReadFile(path)
	if err != nil {
		return manifest, err
	}
	err = json.Unmarshal(data, &manifest)
	return manifest, err
}

func Write(path string, value any) error {
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')

	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-run-manifest-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)

	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, path)
}
