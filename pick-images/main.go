package main

import (
	"bytes"
	"crypto/md5"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/searleser97/media_workflow_tools/internal/picksession"
	"golang.org/x/term"
)

var supportedFormats = map[string]bool{
	".jpg": true, ".jpeg": true, ".png": true, ".bmp": true,
	".tiff": true, ".tif": true, ".webp": true, ".orf": true,
	".heic": true, ".heif": true, ".avif": true,
	".cr2": true, ".cr3": true, ".nef": true, ".arw": true,
	".dng": true, ".rw2": true, ".raf": true, ".srw": true,
	".pef": true,
}

var rawFormats = map[string]bool{
	".orf": true, ".cr2": true, ".cr3": true, ".nef": true,
	".arw": true, ".dng": true, ".rw2": true, ".raf": true,
	".srw": true, ".pef": true,
}

const (
	sessionVersion = picksession.CurrentVersion
	statusBarLines = 3
	topMarginLines = 2
)

type sessionImage = picksession.Image
type sessionFile = picksession.Session

type legacySession struct {
	Folders   []string `json:"folders"`
	Position  int      `json:"position"`
	Favorites []string `json:"favorites"`
}

type options struct {
	folders    []string
	output     string
	selectAll  bool
	autoScroll bool
	refresh    bool
}

type cellDimensions struct {
	height int
	width  int
}

type imageDimensions struct {
	width  int
	height int
}

type terminal struct {
	fd       int
	original *term.State
}

type picker struct {
	session   sessionFile
	output    string
	cacheDir  string
	current   int
	hq        bool
	cellSize  *cellDimensions
	dimsCache map[string]*imageDimensions
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintf(os.Stderr, "\n✗ Error: %v\n", err)
		os.Exit(1)
	}
}

func run() error {
	opts, help, err := parseArgs(os.Args[1:])
	if err != nil {
		return err
	}
	if help {
		printUsage()
		return nil
	}

	for _, dependency := range []string{"exiftool", "ffmpeg", "ffprobe"} {
		if _, err := exec.LookPath(dependency); err != nil {
			return fmt.Errorf("%q is not installed or not in PATH", dependency)
		}
	}

	session, isResume, err := loadOrCreateSession(opts)
	if err != nil {
		return err
	}
	if len(session.Images) == 0 {
		return errors.New("session contains no images")
	}

	p := &picker{
		session:   session,
		output:    opts.output,
		current:   clampPosition(session.Position, len(session.Images)),
		dimsCache: make(map[string]*imageDimensions),
	}
	p.session.Position = p.current

	outputAbs, err := filepath.Abs(opts.output)
	if err != nil {
		return fmt.Errorf("resolve output path: %w", err)
	}
	cacheSum := md5.Sum([]byte(outputAbs))
	home, err := os.UserHomeDir()
	if err != nil {
		return fmt.Errorf("find home directory: %w", err)
	}
	p.cacheDir = filepath.Join(home, ".cache", "pick-images", hex.EncodeToString(cacheSum[:])[:12])
	if err := os.MkdirAll(p.cacheDir, 0755); err != nil {
		return fmt.Errorf("create cache directory: %w", err)
	}

	if err := p.save(); err != nil {
		return err
	}

	favoriteCount := p.favoriteCount()
	switch {
	case isResume:
		fmt.Printf("Resuming session: %d favorite(s), position %d/%d\n", favoriteCount, p.current+1, len(p.session.Images))
	case opts.selectAll:
		fmt.Printf("All %d images selected. Press f/space to deselect.\n", len(p.session.Images))
	}

	term, err := makeRawTerminal()
	if err != nil {
		return err
	}
	defer term.restore()

	input := make(chan string, 32)
	inputErr := make(chan error, 1)
	go readInput(input, inputErr)

	var inputPrefix string
	p.cellSize, inputPrefix = queryCellPixelSize(input)
	if err := p.showCurrent(); err != nil {
		return err
	}

	resizes := make(chan os.Signal, 1)
	signal.Notify(resizes, syscall.SIGWINCH)
	defer signal.Stop(resizes)

	var auto <-chan time.Time
	var ticker *time.Ticker
	if opts.autoScroll {
		ticker = time.NewTicker(time.Millisecond)
		defer ticker.Stop()
		auto = ticker.C
	}

	if inputPrefix != "" {
		input <- inputPrefix
	}

	for {
		select {
		case key := <-input:
			quit, err := p.handleInput(key)
			if err != nil {
				return err
			}
			if quit {
				term.restore()
				clearScreen()
				fmt.Printf("\n✓ Saved %d favorite(s) to %s\n", p.favoriteCount(), p.output)
				fmt.Printf("  Cache: %s\n", p.cacheDir)
				return nil
			}
		case err := <-inputErr:
			return fmt.Errorf("read keyboard input: %w", err)
		case <-resizes:
			if err := p.showCurrent(); err != nil {
				return err
			}
		case <-auto:
			if p.current < len(p.session.Images)-1 {
				p.current++
			} else {
				p.current = 0
				ticker.Stop()
				auto = nil
			}
			if err := p.save(); err != nil {
				return err
			}
			if err := p.showCurrent(); err != nil {
				return err
			}
		}
	}
}

func printUsage() {
	fmt.Printf(`
Usage: pick-images <folder1> [folder2 ...] -o <output-file>
       pick-images -o <existing-session-file>   (resume previous session)

Browse images from one or more folders and pick favorites.
New sessions save an explicit version 2 image list; resumed sessions do not
rescan unless --refresh is supplied.

Required:
  -o, --output <file>   Session/output file (JSON)

Options:
  <folders...>          Directories to scan when creating a session
  --select-all          Start a new session with all images selected
  --auto-scroll         Warm the preview cache, then return to the first image
  --refresh             Rescan saved folders and add newly discovered images

Keyboard Controls:
  →  / l / n            Next image
  ←  / h / p            Previous image
  f  / Space            Toggle favorite ★
  e                     Toggle preview quality (fast/HQ)
  q  / Esc              Quit and save

Supported formats: .jpg, .jpeg, .png, .bmp, .tiff, .tif, .webp,
                   .heic, .heif, .avif,
                   .orf, .cr2, .cr3, .nef, .arw, .dng, .rw2,
                   .raf, .srw, .pef
RAW formats use embedded previews via exiftool and HQ decoding via dcraw_emu.
`)
}

func parseArgs(args []string) (options, bool, error) {
	var opts options
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "-h", "--help":
			return opts, true, nil
		case "-o", "--output":
			i++
			if i >= len(args) || args[i] == "" {
				return opts, false, errors.New("missing value for -o / --output")
			}
			opts.output = args[i]
		case "--select-all":
			opts.selectAll = true
		case "--auto-scroll":
			opts.autoScroll = true
		case "--refresh":
			opts.refresh = true
		default:
			if strings.HasPrefix(args[i], "-") {
				return opts, false, fmt.Errorf("unknown option: %s", args[i])
			}
			opts.folders = append(opts.folders, args[i])
		}
	}
	if opts.output == "" {
		return opts, false, errors.New("missing required option: -o / --output <file>")
	}
	return opts, false, nil
}

func loadOrCreateSession(opts options) (sessionFile, bool, error) {
	outputAbs, err := filepath.Abs(opts.output)
	if err != nil {
		return sessionFile{}, false, fmt.Errorf("resolve output path: %w", err)
	}
	opts.output = outputAbs

	data, err := os.ReadFile(opts.output)
	if errors.Is(err, os.ErrNotExist) {
		if opts.refresh {
			return sessionFile{}, false, errors.New("--refresh requires an existing session")
		}
		folders, err := resolveFolders(opts.folders)
		if err != nil {
			return sessionFile{}, false, err
		}
		if len(folders) == 0 {
			return sessionFile{}, false, errors.New("no folders provided. Provide at least one folder to scan")
		}
		paths, err := scanFolders(folders)
		if err != nil {
			return sessionFile{}, false, err
		}
		if len(paths) == 0 {
			return sessionFile{}, false, errors.New("no supported images found in the provided folders")
		}
		images := make([]sessionImage, len(paths))
		for i, path := range paths {
			images[i] = sessionImage{Path: path, Favorite: opts.selectAll}
		}
		return sessionFile{
			Version:   sessionVersion,
			CreatedAt: time.Now().UTC().Format(time.RFC3339),
			Folders:   folders,
			Images:    images,
		}, false, nil
	}
	if err != nil {
		return sessionFile{}, false, fmt.Errorf("read session: %w", err)
	}

	var probe struct {
		Version int             `json:"version"`
		Images  json.RawMessage `json:"images"`
	}
	if err := json.Unmarshal(data, &probe); err != nil {
		return sessionFile{}, false, fmt.Errorf("output file exists but is not valid JSON: %s", opts.output)
	}

	var session sessionFile
	if probe.Version == sessionVersion || probe.Images != nil {
		if err := json.Unmarshal(data, &session); err != nil {
			return sessionFile{}, false, fmt.Errorf("load version 2 session: %w", err)
		}
		if session.Version != sessionVersion {
			return sessionFile{}, false, fmt.Errorf("unsupported session version: %d", session.Version)
		}
	} else {
		var legacy legacySession
		if err := json.Unmarshal(data, &legacy); err != nil {
			return sessionFile{}, false, fmt.Errorf("load legacy session: %w", err)
		}
		folders, err := resolveFolders(legacy.Folders)
		if err != nil {
			return sessionFile{}, false, fmt.Errorf("migrate legacy session: %w", err)
		}
		if len(folders) == 0 {
			return sessionFile{}, false, errors.New("legacy session has no folders to scan")
		}
		paths, err := scanFolders(folders)
		if err != nil {
			return sessionFile{}, false, fmt.Errorf("migrate legacy session: %w", err)
		}
		if len(paths) == 0 {
			return sessionFile{}, false, errors.New("migrate legacy session: no supported images found in the saved folders")
		}
		favorites := make(map[string]bool, len(legacy.Favorites))
		for _, path := range legacy.Favorites {
			favorites[path] = true
		}
		images := make([]sessionImage, len(paths))
		for i, path := range paths {
			images[i] = sessionImage{Path: path, Favorite: favorites[path]}
		}
		session = sessionFile{
			Version:   sessionVersion,
			CreatedAt: time.Now().UTC().Format(time.RFC3339),
			Folders:   folders,
			Position:  legacy.Position,
			Images:    images,
		}
	}

	if len(opts.folders) > 0 {
		additional, err := resolveFolders(opts.folders)
		if err != nil {
			return sessionFile{}, false, err
		}
		session.Folders = mergeStrings(session.Folders, additional)
	}

	if opts.refresh {
		if len(session.Folders) == 0 {
			return sessionFile{}, false, errors.New("session has no saved folders to refresh")
		}
		folders, err := resolveFolders(session.Folders)
		if err != nil {
			return sessionFile{}, false, fmt.Errorf("refresh session: %w", err)
		}
		session.Folders = folders
		discovered, err := scanFolders(folders)
		if err != nil {
			return sessionFile{}, false, fmt.Errorf("refresh session: %w", err)
		}
		existing := make(map[string]bool, len(session.Images))
		for _, image := range session.Images {
			existing[image.Path] = true
		}
		for _, path := range discovered {
			if !existing[path] {
				session.Images = append(session.Images, sessionImage{Path: path})
				existing[path] = true
			}
		}
	}

	session.Position = clampPosition(session.Position, len(session.Images))
	return session, true, nil
}

func resolveFolders(folders []string) ([]string, error) {
	resolved := make([]string, 0, len(folders))
	seen := make(map[string]bool)
	for _, folder := range folders {
		abs, err := filepath.Abs(folder)
		if err != nil {
			return nil, fmt.Errorf("resolve folder %q: %w", folder, err)
		}
		info, err := os.Stat(abs)
		if err != nil || !info.IsDir() {
			return nil, fmt.Errorf("not a valid directory: %s", folder)
		}
		if !seen[abs] {
			seen[abs] = true
			resolved = append(resolved, abs)
		}
	}
	return resolved, nil
}

func scanFolders(folders []string) ([]string, error) {
	var images []string
	seen := make(map[string]bool)
	for _, folder := range folders {
		err := filepath.WalkDir(folder, func(path string, entry os.DirEntry, walkErr error) error {
			if walkErr != nil {
				if entry != nil && entry.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			if path != folder && strings.HasPrefix(entry.Name(), ".") {
				if entry.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			if entry.IsDir() || !supportedFormats[strings.ToLower(filepath.Ext(entry.Name()))] {
				return nil
			}
			if !seen[path] {
				seen[path] = true
				images = append(images, path)
			}
			return nil
		})
		if err != nil {
			return nil, fmt.Errorf("scan folder %s: %w", folder, err)
		}
	}
	sort.Strings(images)
	return images, nil
}

func mergeStrings(first, second []string) []string {
	result := append([]string(nil), first...)
	seen := make(map[string]bool, len(result))
	for _, value := range result {
		seen[value] = true
	}
	for _, value := range second {
		if !seen[value] {
			seen[value] = true
			result = append(result, value)
		}
	}
	return result
}

func clampPosition(position, length int) int {
	if length == 0 || position < 0 {
		return 0
	}
	if position >= length {
		return length - 1
	}
	return position
}

func makeRawTerminal() (*terminal, error) {
	fd := int(os.Stdin.Fd())
	original, err := term.MakeRaw(fd)
	if err != nil {
		return nil, fmt.Errorf("stdin is not a terminal: %w", err)
	}
	return &terminal{fd: fd, original: original}, nil
}

func (t *terminal) restore() {
	if t == nil || t.original == nil {
		return
	}
	_ = term.Restore(t.fd, t.original)
	t.original = nil
}

func readInput(input chan<- string, inputErr chan<- error) {
	buffer := make([]byte, 64)
	for {
		n, err := os.Stdin.Read(buffer)
		if n > 0 {
			input <- string(buffer[:n])
		}
		if err != nil {
			if err != io.EOF {
				inputErr <- err
			}
			return
		}
	}
}

var cellResponsePattern = regexp.MustCompile(`\x1b\[6;(\d+);(\d+)t`)

func queryCellPixelSize(input <-chan string) (*cellDimensions, string) {
	fmt.Print("\x1b[16t")
	timer := time.NewTimer(500 * time.Millisecond)
	defer timer.Stop()
	var pending string
	for {
		select {
		case chunk := <-input:
			pending += chunk
			match := cellResponsePattern.FindStringSubmatchIndex(pending)
			if match != nil {
				height, _ := strconv.Atoi(pending[match[2]:match[3]])
				width, _ := strconv.Atoi(pending[match[4]:match[5]])
				leftover := pending[:match[0]] + pending[match[1]:]
				return &cellDimensions{height: height, width: width}, leftover
			}
		case <-timer.C:
			return nil, pending
		}
	}
}

func (p *picker) handleInput(keys string) (bool, error) {
	for len(keys) > 0 {
		var key string
		if strings.HasPrefix(keys, "\x1b[C") || strings.HasPrefix(keys, "\x1b[D") {
			key, keys = keys[:3], keys[3:]
		} else {
			key, keys = keys[:1], keys[1:]
		}

		switch key {
		case "\x03", "\x1b", "q":
			if err := p.save(); err != nil {
				return false, err
			}
			return true, nil
		case "\x1b[C", "l", "n":
			if p.current < len(p.session.Images)-1 {
				p.current++
				if err := p.saveAndShow(); err != nil {
					return false, err
				}
			}
		case "\x1b[D", "h", "p":
			if p.current > 0 {
				p.current--
				if err := p.saveAndShow(); err != nil {
					return false, err
				}
			}
		case "f", " ":
			p.session.Images[p.current].Favorite = !p.session.Images[p.current].Favorite
			if err := p.saveAndShow(); err != nil {
				return false, err
			}
		case "e":
			p.hq = !p.hq
			if err := p.showCurrent(); err != nil {
				return false, err
			}
		}
	}
	return false, nil
}

func (p *picker) saveAndShow() error {
	if err := p.save(); err != nil {
		return err
	}
	return p.showCurrent()
}

func (p *picker) save() error {
	p.session.Version = sessionVersion
	p.session.Position = p.current
	if err := picksession.Write(p.output, p.session); err != nil {
		return fmt.Errorf("save session: %w", err)
	}
	return nil
}

func (p *picker) favoriteCount() int {
	count := 0
	for _, image := range p.session.Images {
		if image.Favorite {
			count++
		}
	}
	return count
}

func (p *picker) showCurrent() error {
	image := p.session.Images[p.current]
	displayPath := p.getDisplayPath(image.Path)
	if displayPath != "" {
		displayPath = p.fitToTerminal(displayPath)
	}

	clearScreen()
	if displayPath == "" {
		fmt.Printf("\n  ⚠ Could not generate preview for:\n  %s\n", image.Path)
	} else if err := p.displayImage(displayPath); err != nil {
		fmt.Printf("\n  ⚠ Could not display preview for:\n  %s\n", image.Path)
	}
	p.displayStatusBar(image)
	return nil
}

func clearScreen() {
	fmt.Print("\x1b[2J\x1b[H")
}

func (p *picker) displayImage(path string) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return err
	}

	cols, rows := terminalSize()
	maxRows := rows - statusBarLines - topMarginLines
	if maxRows < 1 {
		maxRows = 1
	}
	_ = maxRows

	fmt.Print(strings.Repeat("\n", topMarginLines))
	if dims := p.getImageDimensions(path); dims != nil && p.cellSize != nil && p.cellSize.width > 0 {
		renderedCols := (dims.width + p.cellSize.width - 1) / p.cellSize.width
		padding := (cols - renderedCols) / 2
		if padding > 0 {
			fmt.Printf("\x1b[%dC", padding)
		}
	}

	fmt.Printf("\x1b]1337;File=inline=1;size=%d;preserveAspectRatio=1;width=auto;height=auto:", info.Size())
	encoder := base64.NewEncoder(base64.StdEncoding, os.Stdout)
	if _, err := io.Copy(encoder, file); err != nil {
		return err
	}
	if err := encoder.Close(); err != nil {
		return err
	}
	fmt.Print("\x07\n")
	return nil
}

func (p *picker) displayStatusBar(image sessionImage) {
	_, rows := terminalSize()
	if rows < 3 {
		rows = 3
	}
	favorite := "☆"
	if image.Favorite {
		favorite = "\x1b[33m★ FAVORITE\x1b[0m"
	}
	quality := "\x1b[2m[fast]\x1b[0m"
	if p.hq {
		quality = "\x1b[36m[HQ]\x1b[0m"
	}
	fmt.Printf("\x1b[%d;1H\x1b[K [%d/%d]  %s  %s  %s\n",
		rows-1, p.current+1, len(p.session.Images), filepath.Base(image.Path), favorite, quality)
	fmt.Print("\x1b[K \x1b[2m← → navigate  |  f/space: favorite  |  e: toggle quality  |  q: quit & save\x1b[0m")
}

func terminalSize() (int, int) {
	width, height, err := term.GetSize(int(os.Stdout.Fd()))
	if err != nil || width == 0 || height == 0 {
		return 80, 24
	}
	return width, height
}

func (p *picker) getDisplayPath(imagePath string) string {
	extension := strings.ToLower(filepath.Ext(imagePath))
	if !rawFormats[extension] {
		key := cacheKey(imagePath)
		orientation := p.getOrientation(imagePath)
		if orientation == 1 {
			if fileHasData(imagePath) {
				return imagePath
			}
			return ""
		}
		orientedPath := filepath.Join(p.cacheDir, key+".oriented.jpg")
		if fileHasData(orientedPath) {
			return orientedPath
		}
		filter := transposeFilter(orientation)
		if filter != "" && runQuiet("ffmpeg", "-y", "-v", "quiet", "-noautorotate",
			"-i", imagePath, "-vf", filter, "-q:v", "2", orientedPath) == nil &&
			fileHasData(orientedPath) {
			return orientedPath
		}
		return ""
	}

	mode := "preview"
	if p.hq {
		mode = "hq"
	}
	key := cacheKey(imagePath)
	previewPath := filepath.Join(p.cacheDir, key+"."+mode+".jpg")
	if fileHasData(previewPath) {
		return previewPath
	}

	extractedPath := filepath.Join(p.cacheDir, key+"."+mode+".extracted.jpg")
	_ = os.Remove(extractedPath)
	orientation := p.getOrientation(imagePath)

	if p.hq {
		tiffPath := filepath.Join(p.cacheDir, key+".hq.tiff")
		_ = os.Remove(tiffPath)
		cmd := exec.Command("dcraw_emu", "-h", "-w", "-T", "-o", "1", "-Z", tiffPath, imagePath)
		if cmd.Run() == nil && fileHasData(tiffPath) {
			_ = runQuiet("ffmpeg", "-y", "-v", "quiet", "-i", tiffPath, "-q:v", "2", extractedPath)
		}
		_ = os.Remove(tiffPath)
	} else {
		if err := extractEmbeddedPreview(imagePath, extractedPath); err != nil {
			ppmPath := imagePath + ".ppm"
			if exec.Command("dcraw_half", imagePath).Run() == nil && fileHasData(ppmPath) {
				_ = runQuiet("ffmpeg", "-y", "-v", "quiet", "-i", ppmPath,
					"-vf", "scale=1280:-1", "-q:v", "5", extractedPath)
			}
			_ = os.Remove(ppmPath)
		}
	}

	if !fileHasData(extractedPath) {
		return ""
	}
	if !p.hq && orientation != 1 {
		filter := transposeFilter(orientation)
		if filter != "" && runQuiet("ffmpeg", "-y", "-v", "quiet", "-i", extractedPath,
			"-vf", filter, "-q:v", "2", previewPath) == nil {
			_ = os.Remove(extractedPath)
		} else {
			_ = os.Rename(extractedPath, previewPath)
		}
	} else {
		_ = os.Rename(extractedPath, previewPath)
	}
	if fileHasData(previewPath) {
		return previewPath
	}
	return ""
}

func extractEmbeddedPreview(input, output string) error {
	file, err := os.OpenFile(output, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	cmd := exec.Command("exiftool", "-b", "-PreviewImage", input)
	cmd.Stdout = file
	cmd.Stderr = io.Discard
	runErr := cmd.Run()
	closeErr := file.Close()
	if runErr != nil {
		_ = os.Remove(output)
		return runErr
	}
	if closeErr != nil || !fileHasData(output) {
		_ = os.Remove(output)
		if closeErr != nil {
			return closeErr
		}
		return errors.New("empty embedded preview")
	}
	return nil
}

func (p *picker) fitToTerminal(imagePath string) string {
	if p.cellSize == nil || p.cellSize.width <= 0 || p.cellSize.height <= 0 {
		return imagePath
	}
	cols, rows := terminalSize()
	maxRows := rows - statusBarLines - topMarginLines
	if maxRows < 1 {
		maxRows = 1
	}
	maxWidth := cols * p.cellSize.width
	maxHeight := maxRows * p.cellSize.height

	resizedPath := filepath.Join(p.cacheDir,
		fmt.Sprintf("%s.fit%dx%d.jpg", cacheKey(imagePath), maxWidth, maxHeight))
	if fileHasData(resizedPath) {
		return resizedPath
	}

	dims := p.getImageDimensions(imagePath)
	if dims == nil || (dims.width <= maxWidth && dims.height <= maxHeight) {
		return imagePath
	}
	filter := fmt.Sprintf(
		"scale='min(%d,iw)':'min(%d,ih)':force_original_aspect_ratio=decrease",
		maxWidth, maxHeight)
	if runQuiet("ffmpeg", "-y", "-v", "quiet", "-i", imagePath,
		"-vf", filter, "-q:v", "2", resizedPath) == nil && fileHasData(resizedPath) {
		return resizedPath
	}
	return imagePath
}

func (p *picker) getImageDimensions(imagePath string) *imageDimensions {
	if dims, ok := p.dimsCache[imagePath]; ok {
		return dims
	}
	cmd := exec.Command("ffprobe", "-v", "quiet", "-show_entries", "stream=width,height",
		"-of", "csv=p=0", imagePath)
	output, err := cmd.Output()
	if err != nil {
		p.dimsCache[imagePath] = nil
		return nil
	}
	line := strings.Split(strings.TrimSpace(string(output)), "\n")[0]
	parts := strings.Split(line, ",")
	if len(parts) < 2 {
		p.dimsCache[imagePath] = nil
		return nil
	}
	width, widthErr := strconv.Atoi(strings.TrimSpace(parts[0]))
	height, heightErr := strconv.Atoi(strings.TrimSpace(parts[1]))
	if widthErr != nil || heightErr != nil || width <= 0 || height <= 0 {
		p.dimsCache[imagePath] = nil
		return nil
	}
	orientation := p.getOrientation(imagePath)
	if orientation >= 5 && orientation <= 8 {
		width, height = height, width
	}
	dims := &imageDimensions{width: width, height: height}
	p.dimsCache[imagePath] = dims
	return dims
}

func getOrientation(imagePath string) int {
	cmd := exec.Command("exiftool", "-n", "-Orientation", "-s3", imagePath)
	cmd.Stderr = io.Discard
	output, err := cmd.Output()
	if err != nil {
		return 1
	}
	orientation, err := strconv.Atoi(strings.TrimSpace(string(output)))
	if err != nil || orientation < 1 || orientation > 8 {
		return 1
	}
	return orientation
}

func (p *picker) getOrientation(imagePath string) int {
	cachePath := filepath.Join(p.cacheDir, cacheKey(imagePath)+".orientation")
	if data, err := os.ReadFile(cachePath); err == nil {
		if orientation, err := strconv.Atoi(strings.TrimSpace(string(data))); err == nil &&
			orientation >= 1 && orientation <= 8 {
			return orientation
		}
	}
	orientation := getOrientation(imagePath)
	_ = os.WriteFile(cachePath, []byte(strconv.Itoa(orientation)+"\n"), 0600)
	return orientation
}

func transposeFilter(orientation int) string {
	switch orientation {
	case 2:
		return "hflip"
	case 3:
		return "transpose=1,transpose=1"
	case 4:
		return "vflip"
	case 5:
		return "transpose=clock,hflip"
	case 6:
		return "transpose=1"
	case 7:
		return "transpose=cclock,hflip"
	case 8:
		return "transpose=2"
	default:
		return ""
	}
}

func runQuiet(name string, args ...string) error {
	cmd := exec.Command(name, args...)
	cmd.Stdout = io.Discard
	cmd.Stderr = io.Discard
	return cmd.Run()
}

func fileHasData(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir() && info.Size() > 0
}

func cacheKey(path string) string {
	var identity bytes.Buffer
	identity.WriteString(path)
	if info, err := os.Stat(path); err == nil {
		fmt.Fprintf(&identity, "\x00%d\x00%d", info.Size(), info.ModTime().UnixNano())
	}
	sum := md5.Sum(identity.Bytes())
	return hex.EncodeToString(sum[:])[:20]
}
