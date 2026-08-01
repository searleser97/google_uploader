package main

import (
	"flag"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/searleser97/media_workflow_tools/internal/exif"
	"github.com/searleser97/media_workflow_tools/internal/fileutil"
	"github.com/searleser97/media_workflow_tools/internal/picksession"
	"github.com/searleser97/media_workflow_tools/internal/runmanifest"
)

func main() {
	session := flag.String("session", "", "Session name (deprecated, ignored)")
	collection := flag.String("collection", "", "Collection name (deprecated, ignored)")
	imagesOnly := flag.Bool("images-only", false, "Only process image files in copy-missing-files")
	skipCopy := flag.Bool("skip-copy", false, "Skip the copy-missing-files step")
	skipOrganize := flag.Bool("skip-organize", false, "Skip the organize-by-date step")
	skipUpload := flag.Bool("skip-upload", false, "Skip the google-uploader step")
	skipPickSession := flag.Bool("skip-pick-session", false, "Do not create a pick-images session for files handled by this run")
	flag.Usage = func() {
		fmt.Fprintf(os.Stderr, `Usage: media-workflow [options] <origin1> [origin2 ...] <target>

Runs the full media workflow pipeline:
  1. copy-missing-files  — copy new files from origin(s) to target
  2. organize-by-date    — sort files in target into YYYY_MM_DD folders
  3. google-uploader     — upload organized folders to Google Photos/YouTube

After organization, creates a pick-images session containing exactly the
new images handled by this run. Sessions are stored under:
  <target>/.media-workflow/sessions/

Arguments:
  origin(s)   Source folder(s) to copy from (e.g., SD card mount)
  target      Working directory where files are organized and uploaded from

Options:
`)
		flag.PrintDefaults()
	}
	flag.Parse()

	// Warn about deprecated flags
	if *session != "" {
		fmt.Fprintf(os.Stderr, "Warning: -session flag is deprecated and ignored (tracking is now global)\n")
	}
	if *collection != "" {
		fmt.Fprintf(os.Stderr, "Warning: -collection flag is deprecated and ignored\n")
	}

	args := flag.Args()
	if len(args) < 2 {
		flag.Usage()
		os.Exit(1)
	}

	target := args[len(args)-1]
	origins := args[:len(args)-1]

	var err error
	target, err = filepath.Abs(target)
	if err != nil {
		log.Fatalf("Error resolving target path: %v", err)
	}
	for i, o := range origins {
		origins[i], err = filepath.Abs(o)
		if err != nil {
			log.Fatalf("Error resolving origin path: %v", err)
		}
	}

	selfDir := filepath.Dir(selfPath())
	workflowDir := filepath.Join(target, ".media-workflow")
	runDir := filepath.Join(workflowDir, "runs")
	if err := os.MkdirAll(runDir, 0755); err != nil {
		log.Fatalf("Error creating workflow state directory: %v", err)
	}
	copiedManifest := filepath.Join(runDir, fmt.Sprintf("run-%d-copied.json", os.Getpid()))
	organizedManifest := filepath.Join(runDir, fmt.Sprintf("run-%d-organized.json", os.Getpid()))
	defer os.Remove(copiedManifest)
	defer os.Remove(organizedManifest)

	// Step 1: copy-missing-files
	if !*skipCopy {
		fmt.Println("═══════════════════════════════════════════")
		fmt.Println("  Step 1/3: Copying missing files")
		fmt.Println("═══════════════════════════════════════════")
		copyArgs := []string{}
		if *imagesOnly {
			copyArgs = append(copyArgs, "--images-only")
		}
		copyArgs = append(copyArgs, "--manifest", copiedManifest)
		copyArgs = append(copyArgs, origins...)
		copyArgs = append(copyArgs, target)

		if err := runTool(selfDir, "copy-missing-files", copyArgs...); err != nil {
			log.Fatalf("copy-missing-files failed: %v", err)
		}
		fmt.Println()

		// Auto-eject removable media origins
		ejectRemovableOrigins(origins)
	}

	// Step 2: organize-by-date
	if !*skipOrganize {
		fmt.Println("═══════════════════════════════════════════")
		fmt.Println("  Step 2/3: Organizing by date")
		fmt.Println("═══════════════════════════════════════════")
		missingDir := filepath.Join(target, "MISSING_FROM_ORIGIN")
		if _, err := os.Stat(missingDir); os.IsNotExist(err) {
			fmt.Println("No MISSING_FROM_ORIGIN folder found, skipping.")
			if err := runmanifest.Write(organizedManifest, runmanifest.Organized{Images: []picksession.Candidate{}}); err != nil {
				log.Fatalf("Error writing empty organized manifest: %v", err)
			}
		} else {
			organizeArgs := []string{"--output-manifest", organizedManifest}
			organizeArgs = append(organizeArgs, missingDir, target)
			if err := runTool(selfDir, "organize-by-date", organizeArgs...); err != nil {
				log.Fatalf("organize-by-date failed: %v", err)
			}
		}
		fmt.Println()
	}

	if !*skipPickSession {
		var candidates []picksession.Candidate
		switch {
		case !*skipOrganize:
			manifest, err := runmanifest.LoadOrganized(organizedManifest)
			if err != nil && !os.IsNotExist(err) {
				log.Fatalf("Error reading organized manifest: %v", err)
			}
			candidates = manifest.Images
		case !*skipCopy:
			manifest, err := runmanifest.LoadCopied(copiedManifest)
			if err != nil {
				log.Fatalf("Error reading copy manifest: %v", err)
			}
			candidates = candidatesFromPaths(manifest.Paths)
		}

		if len(candidates) > 0 {
			session := picksession.New(candidates, nil)
			sessionDir := filepath.Join(workflowDir, "sessions")
			sessionPath, err := picksession.WriteGenerated(sessionDir, session)
			if err != nil {
				log.Fatalf("Error creating pick-images session: %v", err)
			}
			fmt.Printf("Picker session created: %s\n\n", sessionPath)
		} else {
			fmt.Println("No newly handled images for a picker session.")
			fmt.Println()
		}
	}

	// Step 3: google-uploader
	if !*skipUpload {
		fmt.Println("═══════════════════════════════════════════")
		fmt.Println("  Step 3/3: Uploading")
		fmt.Println("═══════════════════════════════════════════")

		folders, err := getDateFolders(target)
		if err != nil {
			log.Fatalf("Error scanning target for date folders: %v", err)
		}
		if len(folders) == 0 {
			fmt.Println("No date folders found to upload.")
		} else {
			uploadArgs := folders

			if err := runTool(selfDir, "google-uploader", uploadArgs...); err != nil {
				log.Fatalf("google-uploader failed: %v", err)
			}
		}
		fmt.Println()
	}

	fmt.Println("═══════════════════════════════════════════")
	fmt.Println("  Workflow complete!")
	fmt.Println("═══════════════════════════════════════════")
}

func selfPath() string {
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	resolved, err := filepath.EvalSymlinks(exe)
	if err != nil {
		return exe
	}
	return resolved
}

func findTool(selfDir, name string) string {
	candidate := filepath.Join(selfDir, name)
	if _, err := os.Stat(candidate); err == nil {
		return candidate
	}
	p, err := exec.LookPath(name)
	if err == nil {
		return p
	}
	return name
}

func runTool(selfDir, name string, args ...string) error {
	toolPath := findTool(selfDir, name)
	fmt.Printf("Running: %s %s\n\n", name, strings.Join(args, " "))
	cmd := exec.Command(toolPath, args...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	return cmd.Run()
}

func candidatesFromPaths(paths []string) []picksession.Candidate {
	candidates := make([]picksession.Candidate, 0, len(paths))
	for _, path := range paths {
		if !fileutil.IsImageFile(path) {
			continue
		}
		capturedAt, err := exif.GetCreationDate(path)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Warning: skipping picker session entry %s: %v\n", path, err)
			continue
		}
		candidates = append(candidates, picksession.Candidate{
			Path:       path,
			CapturedAt: capturedAt,
		})
	}
	return candidates
}

func getDateFolders(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var folders []string
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		name := e.Name()
		if len(name) == 10 &&
			name[4] == '_' && name[7] == '_' &&
			isDigits(name[0:4]) && isDigits(name[5:7]) && isDigits(name[8:10]) {
			folders = append(folders, filepath.Join(dir, name))
		}
	}
	return folders, nil
}

func isDigits(s string) bool {
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

// ejectRemovableOrigins detects which origins are on removable media and unmounts them.
func ejectRemovableOrigins(origins []string) {
	seen := make(map[string]bool)
	for _, origin := range origins {
		mountpoint, device, err := resolveMount(origin)
		if err != nil {
			continue
		}
		if seen[mountpoint] {
			continue
		}
		seen[mountpoint] = true

		removable, err := isRemovable(device)
		if err != nil || !removable {
			continue
		}

		fmt.Printf("\n🔌 Ejecting removable media: %s (%s)\n", mountpoint, device)
		cmd := exec.Command("umount", mountpoint)
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr
		if err := cmd.Run(); err != nil {
			fmt.Fprintf(os.Stderr, "⚠ Warning: failed to unmount %s: %v\n", mountpoint, err)
		} else {
			fmt.Printf("✔ %s safely unmounted — you can remove the device\n\n", mountpoint)
		}
	}
}

// resolveMount returns the mount point and source device for a given path.
func resolveMount(path string) (mountpoint, device string, err error) {
	out, err := exec.Command("findmnt", "-n", "--pairs", "-o", "TARGET,SOURCE", "--target", path).Output()
	if err != nil {
		return "", "", err
	}
	// --pairs output format: TARGET="/media/user/My Drive" SOURCE="/dev/sdc1"
	pairs := parsePairs(string(out))
	target, ok1 := pairs["TARGET"]
	source, ok2 := pairs["SOURCE"]
	if !ok1 || !ok2 {
		return "", "", fmt.Errorf("unexpected findmnt output: %s", string(out))
	}
	return target, source, nil
}

// parsePairs parses KEY="VALUE" pairs from findmnt --pairs output.
func parsePairs(s string) map[string]string {
	result := make(map[string]string)
	s = strings.TrimSpace(s)
	for len(s) > 0 {
		eq := strings.Index(s, "=")
		if eq < 0 {
			break
		}
		key := s[:eq]
		s = s[eq+1:]
		var value string
		if len(s) > 0 && s[0] == '"' {
			// Quoted value
			end := strings.Index(s[1:], "\"")
			if end < 0 {
				break
			}
			value = s[1 : end+1]
			s = s[end+2:]
		} else {
			// Unquoted value (up to next space)
			end := strings.IndexByte(s, ' ')
			if end < 0 {
				value = s
				s = ""
			} else {
				value = s[:end]
				s = s[end:]
			}
		}
		result[key] = value
		s = strings.TrimLeft(s, " ")
	}
	return result
}

// isRemovable checks whether a block device is removable (e.g., SD card, USB).
func isRemovable(device string) (bool, error) {
	out, err := exec.Command("lsblk", "-dn", "-o", "RM", device).Output()
	if err != nil {
		return false, err
	}
	return strings.TrimSpace(string(out)) == "1", nil
}
