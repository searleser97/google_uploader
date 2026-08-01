package picksession

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"time"
)

const CurrentVersion = 2

type Image struct {
	Path     string `json:"path"`
	Favorite bool   `json:"favorite"`
}

type Session struct {
	Version        int      `json:"version"`
	CreatedAt      string   `json:"created_at,omitempty"`
	MediaDateStart string   `json:"media_date_start,omitempty"`
	MediaDateEnd   string   `json:"media_date_end,omitempty"`
	Folders        []string `json:"folders,omitempty"`
	Position       int      `json:"position"`
	Images         []Image  `json:"images"`
}

type Candidate struct {
	Path       string    `json:"path"`
	CapturedAt time.Time `json:"captured_at"`
}

func New(candidates []Candidate, folders []string) Session {
	sorted := append([]Candidate(nil), candidates...)
	sort.SliceStable(sorted, func(i, j int) bool {
		if sorted[i].CapturedAt.Equal(sorted[j].CapturedAt) {
			return sorted[i].Path < sorted[j].Path
		}
		return sorted[i].CapturedAt.Before(sorted[j].CapturedAt)
	})

	session := Session{
		Version:   CurrentVersion,
		CreatedAt: time.Now().Format(time.RFC3339),
		Folders:   append([]string(nil), folders...),
		Images:    make([]Image, 0, len(sorted)),
	}

	var start, end time.Time
	for _, candidate := range sorted {
		session.Images = append(session.Images, Image{
			Path:     candidate.Path,
			Favorite: true,
		})
		if candidate.CapturedAt.IsZero() {
			continue
		}
		if start.IsZero() || candidate.CapturedAt.Before(start) {
			start = candidate.CapturedAt
		}
		if end.IsZero() || candidate.CapturedAt.After(end) {
			end = candidate.CapturedAt
		}
	}
	if !start.IsZero() {
		session.MediaDateStart = start.Format(time.RFC3339)
		session.MediaDateEnd = end.Format(time.RFC3339)
	}
	return session
}

func Write(path string, session Session) error {
	data, err := json.MarshalIndent(session, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')

	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-pick-session-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)

	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, path)
}

func WriteGenerated(dir string, session Session) (string, error) {
	if len(session.Images) == 0 {
		return "", fmt.Errorf("cannot create a picker session without images")
	}

	start, err := time.Parse(time.RFC3339, session.MediaDateStart)
	if err != nil {
		return "", fmt.Errorf("session has no valid start capture time: %w", err)
	}
	end, err := time.Parse(time.RFC3339, session.MediaDateEnd)
	if err != nil {
		return "", fmt.Errorf("session has no valid end capture time: %w", err)
	}

	base := fmt.Sprintf("pick-%s--%s", start.Format("20060102T150405"), end.Format("20060102T150405"))
	if err := os.MkdirAll(dir, 0755); err != nil {
		return "", err
	}
	for suffix := 1; ; suffix++ {
		name := base + ".json"
		if suffix > 1 {
			name = fmt.Sprintf("%s-%d.json", base, suffix)
		}
		path := filepath.Join(dir, name)
		reservation, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if errors.Is(err, os.ErrExist) {
			continue
		}
		if err != nil {
			return "", err
		}
		if err := reservation.Close(); err != nil {
			os.Remove(path)
			return "", err
		}
		if err := Write(path, session); err != nil {
			os.Remove(path)
			return "", err
		}
		return path, nil
	}
}
