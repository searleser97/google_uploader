package picksession

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestNewSortsImagesAndSetsCaptureRange(t *testing.T) {
	early := time.Date(2026, 3, 10, 8, 15, 30, 0, time.UTC)
	late := time.Date(2026, 3, 22, 19, 42, 5, 0, time.UTC)

	session := New([]Candidate{
		{Path: "/photos/late.jpg", CapturedAt: late},
		{Path: "/photos/early.orf", CapturedAt: early},
	}, nil)

	if session.Version != CurrentVersion {
		t.Fatalf("Version = %d, want %d", session.Version, CurrentVersion)
	}
	if got := session.Images[0].Path; got != "/photos/early.orf" {
		t.Fatalf("first image = %q, want earliest image", got)
	}
	for _, image := range session.Images {
		if !image.Favorite {
			t.Fatalf("new image %q was not selected by default", image.Path)
		}
	}
	if session.MediaDateStart != early.Format(time.RFC3339) {
		t.Fatalf("MediaDateStart = %q", session.MediaDateStart)
	}
	if session.MediaDateEnd != late.Format(time.RFC3339) {
		t.Fatalf("MediaDateEnd = %q", session.MediaDateEnd)
	}
}

func TestWriteGeneratedUsesCaptureRangeAndAvoidsOverwrite(t *testing.T) {
	dir := t.TempDir()
	session := New([]Candidate{
		{
			Path:       "/photos/image.jpg",
			CapturedAt: time.Date(2026, 3, 10, 8, 15, 30, 0, time.UTC),
		},
	}, nil)

	first, err := WriteGenerated(dir, session)
	if err != nil {
		t.Fatal(err)
	}
	second, err := WriteGenerated(dir, session)
	if err != nil {
		t.Fatal(err)
	}

	if got := filepath.Base(first); got != "pick-20260310T081530--20260310T081530.json" {
		t.Fatalf("first filename = %q", got)
	}
	if got := filepath.Base(second); got != "pick-20260310T081530--20260310T081530-2.json" {
		t.Fatalf("second filename = %q", got)
	}

	data, err := os.ReadFile(first)
	if err != nil {
		t.Fatal(err)
	}
	var decoded Session
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatalf("generated file is not valid JSON: %v", err)
	}
	if len(decoded.Images) != 1 || decoded.Images[0].Path != "/photos/image.jpg" {
		t.Fatalf("unexpected generated session: %+v", decoded)
	}
}
