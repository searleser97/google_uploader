// Package gauth handles Google sign-in for the tools in this repo.
//
// The OAuth client (an "installed app" client; its secret is not confidential per Google) comes from,
// in order of priority:
//  1. the file named by GOOGLE_UPLOADER_CLIENT_JSON
//  2. ~/.google_uploader/client_secret.json
//  3. the client baked into the binary at build time (see Makefile, CLIENT_JSON=...)
//
// Sign-in opens the browser and a local loopback server receives the result: no code to paste.
// The token is kept in ~/.google_uploader/token.json and refreshed automatically.
package gauth

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"
)

// embeddedClient is a base64 client_secret JSON injected with -ldflags "-X .../gauth.embeddedClient=...".
var embeddedClient string

const configDir = ".google_uploader"

func ConfigDir() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("unable to determine home directory: %v", err)
	}
	return filepath.Join(home, configDir), nil
}

func clientJSON() ([]byte, error) {
	if p := os.Getenv("GOOGLE_UPLOADER_CLIENT_JSON"); p != "" {
		return os.ReadFile(p)
	}
	dir, err := ConfigDir()
	if err != nil {
		return nil, err
	}
	if b, err := os.ReadFile(filepath.Join(dir, "client_secret.json")); err == nil {
		return b, nil
	}
	if embeddedClient != "" {
		return base64.StdEncoding.DecodeString(embeddedClient)
	}
	return nil, fmt.Errorf("this build has no Google OAuth client; save your client JSON as %s or set GOOGLE_UPLOADER_CLIENT_JSON",
		filepath.Join(dir, "client_secret.json"))
}

// Client returns an authenticated HTTP client for the given scopes, signing in if needed.
func Client(ctx context.Context, scopes ...string) (*http.Client, error) {
	raw, err := clientJSON()
	if err != nil {
		return nil, err
	}
	config, err := google.ConfigFromJSON(raw, scopes...)
	if err != nil {
		return nil, fmt.Errorf("unable to parse OAuth client JSON: %v", err)
	}
	dir, err := ConfigDir()
	if err != nil {
		return nil, err
	}
	tokenFile := filepath.Join(dir, "token.json")

	token, err := tokenFromFile(tokenFile)
	if err != nil {
		if token, err = signIn(config); err != nil {
			return nil, err
		}
		return config.Client(ctx, token), saveToken(tokenFile, token)
	}
	if !token.Valid() {
		fmt.Println("Token expired, refreshing...")
		newToken, err := config.TokenSource(ctx, token).Token()
		if err != nil {
			fmt.Printf("Token refresh failed (%v). Signing in again...\n", err)
			if newToken, err = signIn(config); err != nil {
				return nil, err
			}
		}
		token = newToken
		if err := saveToken(tokenFile, token); err != nil {
			return nil, err
		}
	}
	return config.Client(ctx, token), nil
}

func signIn(config *oauth2.Config) (*oauth2.Token, error) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("unable to start local sign-in server: %v", err)
	}
	config.RedirectURL = fmt.Sprintf("http://127.0.0.1:%d", listener.Addr().(*net.TCPAddr).Port)
	state := fmt.Sprintf("gu-%d", time.Now().UnixNano())
	authURL := config.AuthCodeURL(state, oauth2.AccessTypeOffline)
	fmt.Printf("\nSign in with Google:\n\n%s\n\nWaiting for sign-in...\n", authURL)
	if os.Getenv("GOOGLE_UPLOADER_NO_BROWSER") == "" {
		_ = exec.Command(openCommand(), authURL).Start()
	}

	codeCh := make(chan string, 1)
	errCh := make(chan error, 1)
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("code") == "" && q.Get("error") == "" {
			http.NotFound(w, r)
			return
		}
		if q.Get("state") != state {
			http.Error(w, "state mismatch", http.StatusBadRequest)
			return
		}
		if e := q.Get("error"); e != "" {
			fmt.Fprintf(w, "Sign-in failed: %s. You can close this tab.", e)
			errCh <- fmt.Errorf("authorization error: %s", e)
			return
		}
		fmt.Fprint(w, "Signed in. You can close this tab.")
		codeCh <- q.Get("code")
	})}
	go srv.Serve(listener)
	defer srv.Close()

	select {
	case code := <-codeCh:
		token, err := config.Exchange(context.Background(), code)
		if err != nil {
			return nil, fmt.Errorf("unable to retrieve token: %v", err)
		}
		return token, nil
	case err := <-errCh:
		return nil, err
	case <-time.After(10 * time.Minute):
		return nil, fmt.Errorf("timed out waiting for sign-in")
	}
}

func openCommand() string {
	switch {
	case fileExists("/usr/bin/open"):
		return "open"
	case fileExists("/usr/bin/xdg-open"), fileExists("/usr/local/bin/xdg-open"):
		return "xdg-open"
	}
	return "xdg-open"
}

func fileExists(p string) bool { _, err := os.Stat(p); return err == nil }

func tokenFromFile(file string) (*oauth2.Token, error) {
	f, err := os.Open(file)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	token := &oauth2.Token{}
	return token, json.NewDecoder(f).Decode(token)
}

func saveToken(path string, token *oauth2.Token) error {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return fmt.Errorf("unable to create config directory: %v", err)
	}
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_TRUNC, 0600)
	if err != nil {
		return fmt.Errorf("unable to save token: %v", err)
	}
	defer f.Close()
	return json.NewEncoder(f).Encode(token)
}
