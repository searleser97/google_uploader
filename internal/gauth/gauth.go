// Package gauth handles Google sign-in for the tools in this repo.
//
// The OAuth client (an "installed app" client; its secret is not confidential per Google) comes from,
// in order of priority:
//  1. the file named by GOOGLE_UPLOADER_CLIENT_JSON
//  2. ~/.google_uploader/client_secret.json
//  3. the client baked into the binary at build time (see Makefile, CLIENT_JSON=...)
//
// Access control: the baked-in client belongs to the project owner, so a build that uses it only works for
// the Google accounts whose SHA-256 (of the lowercase email) is in allowedHashes. Anyone who brings their own
// OAuth client (options 1 or 2) is not restricted. This is a guard in the program, not a server-side lock.
//
// Sign-in opens the browser and a local loopback server receives the result: no code to paste.
// The token is kept in ~/.google_uploader/token.json and refreshed automatically.
package gauth

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"
)

// embeddedClient is a base64 client_secret JSON injected with -ldflags "-X .../gauth.embeddedClient=...".
var embeddedClient string

const configDir = ".google_uploader"

// allowedHashes are SHA-256 hashes of the lowercase emails allowed to use the baked-in client.
// Override at build time with -ldflags "-X .../gauth.allowedHashesCSV=hash1,hash2".
var allowedHashesCSV = "0cb4221a0b172fceb657382471e4e62075b31ab19b16a7d7c3b23af8d33d709e"

func allowedHashes() []string {
	var out []string
	for _, h := range strings.Split(allowedHashesCSV, ",") {
		if h = strings.TrimSpace(strings.ToLower(h)); h != "" {
			out = append(out, h)
		}
	}
	return out
}

func emailAllowed(email string) bool {
	sum := sha256.Sum256([]byte(strings.ToLower(strings.TrimSpace(email))))
	h := hex.EncodeToString(sum[:])
	for _, a := range allowedHashes() {
		if a == h {
			return true
		}
	}
	return false
}

// checkOwner verifies the signed-in account when the baked-in client is in use.
func checkOwner(client *http.Client) error {
	resp, err := client.Get("https://openidconnect.googleapis.com/v1/userinfo")
	if err != nil {
		return fmt.Errorf("unable to verify the signed-in account: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return errNeedsEmailScope
	}
	var info struct {
		Email         string `json:"email"`
		EmailVerified bool   `json:"email_verified"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&info); err != nil || info.Email == "" || !info.EmailVerified {
		return fmt.Errorf("unable to verify the signed-in account")
	}
	if !emailAllowed(info.Email) {
		return fmt.Errorf("this build uses a private Google OAuth client and only works for its owner; to use your own Google project, save your client JSON as ~/.google_uploader/client_secret.json")
	}
	return nil
}

var errNeedsEmailScope = fmt.Errorf("token lacks the email scope")

func ConfigDir() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("unable to determine home directory: %v", err)
	}
	return filepath.Join(home, configDir), nil
}

// clientJSON returns the client JSON and whether it is the baked-in (owner-only) client.
func clientJSON() ([]byte, bool, error) {
	if p := os.Getenv("GOOGLE_UPLOADER_CLIENT_JSON"); p != "" {
		b, err := os.ReadFile(p)
		return b, false, err
	}
	dir, err := ConfigDir()
	if err != nil {
		return nil, false, err
	}
	if b, err := os.ReadFile(filepath.Join(dir, "client_secret.json")); err == nil {
		return b, false, nil
	}
	if embeddedClient != "" {
		b, err := base64.StdEncoding.DecodeString(embeddedClient)
		return b, true, err
	}
	return nil, false, fmt.Errorf("this build has no Google OAuth client; save your client JSON as %s or set GOOGLE_UPLOADER_CLIENT_JSON",
		filepath.Join(dir, "client_secret.json"))
}

// Client returns an authenticated HTTP client for the given scopes, signing in if needed.
func Client(ctx context.Context, scopes ...string) (*http.Client, error) {
	raw, owned, err := clientJSON()
	if err != nil {
		return nil, err
	}
	if owned {
		scopes = append(append([]string{}, scopes...), "openid", "email")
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

	c, err := authed(ctx, config, tokenFile)
	if err != nil || !owned {
		return c, err
	}
	if err := checkOwner(c); err != nil {
		if err == errNeedsEmailScope { // old token without the email scope: sign in again once
			_ = os.Remove(tokenFile)
			if c, err = authed(ctx, config, tokenFile); err != nil {
				return nil, err
			}
			err = checkOwner(c)
		}
		if err != nil {
			_ = os.Remove(tokenFile)
			return nil, err
		}
	}
	return c, nil
}

func authed(ctx context.Context, config *oauth2.Config, tokenFile string) (*http.Client, error) {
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
