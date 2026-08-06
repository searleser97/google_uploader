package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"sort"

	"github.com/searleser97/media_workflow_tools/internal/tracker"
	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"
	"google.golang.org/api/option"
	"google.golang.org/api/youtube/v3"
)

const configDir = ".google_uploader"

func main() {
	name := flag.String("name", "", "Playlist name (required)")
	from := flag.String("from", "", "Start date folder inclusive, e.g. 2025_07_23 (required)")
	to := flag.String("to", "", "End date folder inclusive, e.g. 2025_08_05 (optional, defaults to no upper bound)")
	flag.Usage = func() {
		fmt.Fprintf(os.Stderr, `Usage: yt-playlist -name <playlist> -from <YYYY_MM_DD> [-to <YYYY_MM_DD>] <organized-dir>

Creates (or reuses) a YouTube playlist and adds all uploaded videos from
date folders in the given range. Reads video IDs from per-folder
.upload_status.json tracker files. Skips duplicates.

Arguments:
  organized-dir   Root directory containing YYYY_MM_DD date folders

Options:
`)
		flag.PrintDefaults()
	}
	flag.Parse()

	if *name == "" || *from == "" || flag.NArg() != 1 {
		flag.Usage()
		os.Exit(1)
	}

	rootDir := flag.Arg(0)

	// Collect video IDs from date folders in range
	videoIDs, err := collectVideos(rootDir, *from, *to)
	if err != nil {
		log.Fatalf("Error collecting videos: %v", err)
	}
	if len(videoIDs) == 0 {
		fmt.Println("No uploaded videos found in the specified date range.")
		return
	}
	fmt.Printf("Found %d uploaded video(s) across matching folders\n", len(videoIDs))

	// Auth + YouTube service
	ctx := context.Background()
	config, err := getOAuthConfig()
	if err != nil {
		log.Fatalf("Error loading credentials: %v", err)
	}
	httpClient := getClient(ctx, config)
	ytService, err := youtube.NewService(ctx, option.WithHTTPClient(httpClient))
	if err != nil {
		log.Fatalf("Error creating YouTube service: %v", err)
	}

	// Find or create playlist
	playlistID, created, err := findOrCreatePlaylist(ytService, *name)
	if err != nil {
		log.Fatalf("Error with playlist: %v", err)
	}
	if created {
		fmt.Printf("✓ Created playlist: %s (ID: %s)\n", *name, playlistID)
	} else {
		fmt.Printf("✓ Found existing playlist: %s (ID: %s)\n", *name, playlistID)
	}

	// Get existing playlist items to avoid duplicates
	existing, err := getPlaylistVideoIDs(ytService, playlistID)
	if err != nil {
		log.Fatalf("Error reading playlist items: %v", err)
	}
	if len(existing) > 0 {
		fmt.Printf("  Playlist already has %d video(s)\n", len(existing))
	}

	// Add new videos
	added := 0
	skipped := 0
	for _, vid := range videoIDs {
		if existing[vid.id] {
			skipped++
			continue
		}
		fmt.Printf("  Adding: %s (ID: %s)\n", vid.filename, vid.id)
		if err := addToPlaylist(ytService, playlistID, vid.id); err != nil {
			log.Printf("  ⚠ Failed to add %s: %v\n", vid.filename, err)
			continue
		}
		added++
	}

	fmt.Printf("\n✓ Done! Added %d video(s), skipped %d duplicate(s)\n", added, skipped)
}

type videoEntry struct {
	folder   string
	filename string
	id       string
}

// collectVideos scans date folders in [from, to] range and returns video IDs.
func collectVideos(rootDir, from, to string) ([]videoEntry, error) {
	entries, err := os.ReadDir(rootDir)
	if err != nil {
		return nil, err
	}

	var folders []string
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		name := e.Name()
		if !isDateFolder(name) {
			continue
		}
		if name < from {
			continue
		}
		if to != "" && name > to {
			continue
		}
		folders = append(folders, name)
	}
	sort.Strings(folders)

	var videos []videoEntry
	for _, folder := range folders {
		folderPath := filepath.Join(rootDir, folder)
		ft := tracker.LoadFolder(folderPath)
		if len(ft.UploadedVideos) == 0 {
			continue
		}
		fmt.Printf("  📁 %s — %d video(s)\n", folder, len(ft.UploadedVideos))

		// Sort filenames for deterministic playlist order
		filenames := make([]string, 0, len(ft.UploadedVideos))
		for f := range ft.UploadedVideos {
			filenames = append(filenames, f)
		}
		sort.Strings(filenames)

		for _, f := range filenames {
			videos = append(videos, videoEntry{folder: folder, filename: f, id: ft.UploadedVideos[f]})
		}
	}
	return videos, nil
}

func isDateFolder(name string) bool {
	return len(name) == 10 &&
		name[4] == '_' && name[7] == '_' &&
		isDigits(name[0:4]) && isDigits(name[5:7]) && isDigits(name[8:10])
}

func isDigits(s string) bool {
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

// findOrCreatePlaylist finds a playlist by exact title or creates one.
func findOrCreatePlaylist(service *youtube.Service, title string) (id string, created bool, err error) {
	// Search through user's playlists
	nextPageToken := ""
	for {
		call := service.Playlists.List([]string{"snippet"}).Mine(true).MaxResults(50)
		if nextPageToken != "" {
			call = call.PageToken(nextPageToken)
		}
		resp, err := call.Do()
		if err != nil {
			return "", false, fmt.Errorf("listing playlists: %w", err)
		}
		for _, pl := range resp.Items {
			if pl.Snippet.Title == title {
				return pl.Id, false, nil
			}
		}
		if resp.NextPageToken == "" {
			break
		}
		nextPageToken = resp.NextPageToken
	}

	// Not found — create it
	playlist := &youtube.Playlist{
		Snippet: &youtube.PlaylistSnippet{
			Title: title,
		},
		Status: &youtube.PlaylistStatus{
			PrivacyStatus: "unlisted",
		},
	}
	resp, err := service.Playlists.Insert([]string{"snippet", "status"}, playlist).Do()
	if err != nil {
		return "", false, fmt.Errorf("creating playlist: %w", err)
	}
	return resp.Id, true, nil
}

// getPlaylistVideoIDs returns a set of video IDs already in the playlist.
func getPlaylistVideoIDs(service *youtube.Service, playlistID string) (map[string]bool, error) {
	existing := make(map[string]bool)
	nextPageToken := ""
	for {
		call := service.PlaylistItems.List([]string{"contentDetails"}).
			PlaylistId(playlistID).MaxResults(50)
		if nextPageToken != "" {
			call = call.PageToken(nextPageToken)
		}
		resp, err := call.Do()
		if err != nil {
			return nil, fmt.Errorf("listing playlist items: %w", err)
		}
		for _, item := range resp.Items {
			existing[item.ContentDetails.VideoId] = true
		}
		if resp.NextPageToken == "" {
			break
		}
		nextPageToken = resp.NextPageToken
	}
	return existing, nil
}

// addToPlaylist inserts a video into a playlist.
func addToPlaylist(service *youtube.Service, playlistID, videoID string) error {
	item := &youtube.PlaylistItem{
		Snippet: &youtube.PlaylistItemSnippet{
			PlaylistId: playlistID,
			ResourceId: &youtube.ResourceId{
				Kind:    "youtube#video",
				VideoId: videoID,
			},
		},
	}
	_, err := service.PlaylistItems.Insert([]string{"snippet"}, item).Do()
	return err
}

// ── OAuth & Auth (shared config with google-uploader) ──

func configDirPath() string {
	home, err := os.UserHomeDir()
	if err != nil {
		log.Fatalf("Unable to determine home directory: %v", err)
	}
	return filepath.Join(home, configDir)
}

func getOAuthConfig() (*oauth2.Config, error) {
	credFile := filepath.Join(configDirPath(), "client_secret.json")
	credentials, err := os.ReadFile(credFile)
	if err != nil {
		return nil, fmt.Errorf("unable to read client secret file: %v\nPlease download your OAuth2 credentials from Google Cloud Console and save as '%s'", err, credFile)
	}
	config, err := google.ConfigFromJSON(credentials,
		youtube.YoutubeScope,
	)
	if err != nil {
		return nil, fmt.Errorf("unable to parse client secret file to config: %v", err)
	}
	return config, nil
}

func getClient(ctx context.Context, config *oauth2.Config) *http.Client {
	tokenFile := filepath.Join(configDirPath(), "token.json")
	token, err := tokenFromFile(tokenFile)
	if err != nil {
		token = getTokenFromWeb(config)
		saveToken(tokenFile, token)
		return config.Client(ctx, token)
	}
	if !token.Valid() {
		fmt.Println("Token expired, attempting to refresh...")
		tokenSource := config.TokenSource(ctx, token)
		newToken, err := tokenSource.Token()
		if err != nil {
			fmt.Printf("Token refresh failed: %v\nRe-authenticating...\n", err)
			token = getTokenFromWeb(config)
		} else {
			fmt.Println("Token refreshed successfully.")
			token = newToken
		}
		saveToken(tokenFile, token)
	}
	return config.Client(ctx, token)
}

func getTokenFromWeb(config *oauth2.Config) *oauth2.Token {
	authURL := config.AuthCodeURL("state-token", oauth2.AccessTypeOffline)
	fmt.Printf("\nAuthorization required!\n")
	fmt.Printf("Visit this URL to authorize the application:\n\n%s\n\n", authURL)
	fmt.Print("Enter the authorization code: ")
	var authCode string
	if _, err := fmt.Scan(&authCode); err != nil {
		log.Fatalf("Unable to read authorization code: %v", err)
	}
	token, err := config.Exchange(context.TODO(), authCode)
	if err != nil {
		log.Fatalf("Unable to retrieve token from web: %v", err)
	}
	return token
}

func tokenFromFile(file string) (*oauth2.Token, error) {
	f, err := os.Open(file)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	token := &oauth2.Token{}
	err = json.NewDecoder(f).Decode(token)
	return token, err
}

func saveToken(path string, token *oauth2.Token) {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		log.Fatalf("Unable to create config directory: %v", err)
	}
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_TRUNC, 0600)
	if err != nil {
		log.Fatalf("Unable to cache oauth token: %v", err)
	}
	defer f.Close()
	json.NewEncoder(f).Encode(token)
}
