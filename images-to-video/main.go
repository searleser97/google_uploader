package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/searleser97/media_workflow_tools/internal/progress"
)

const (
	defaultDuration   = "3s"
	defaultResolution = "1920x1080"
	defaultOutput     = "output.mp4"
)

var (
	nativeFormats = map[string]bool{
		".jpg": true, ".jpeg": true, ".png": true, ".bmp": true,
		".tiff": true, ".tif": true, ".webp": true, ".heic": true,
		".heif": true, ".avif": true,
	}
	rawFormats = map[string]bool{
		".orf": true, ".cr2": true, ".cr3": true, ".nef": true,
		".arw": true, ".dng": true, ".rw2": true, ".raf": true,
		".srw": true, ".pef": true,
	}
	supportedFormats = []string{
		".jpg", ".jpeg", ".png", ".bmp", ".tiff", ".tif", ".webp",
		".heic", ".heif", ".avif",
		".orf", ".cr2", ".cr3", ".nef", ".arw", ".dng", ".rw2",
		".raf", ".srw", ".pef",
	}
	durationPattern   = regexp.MustCompile(`(?i)^(\d+(?:\.\d+)?)\s*(ms|s|m)$`)
	resolutionPattern = regexp.MustCompile(`^(\d+)x(\d+)$`)
)

type options struct {
	input            string
	output           string
	durationPerImage string
	totalDuration    string
	width            int
	height           int
	lowQuality       bool
}

type image struct {
	original    string
	extension   string
	path        string
	autoRotated bool
}

type pickerImage struct {
	Path     string `json:"path"`
	Favorite bool   `json:"favorite"`
}

type pickerSession struct {
	Favorites json.RawMessage `json:"favorites"`
	Images    json.RawMessage `json:"images"`
}

type exifOrientation struct {
	SourceFile  string      `json:"SourceFile"`
	Orientation interface{} `json:"Orientation"`
}

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintf(os.Stderr, "\n✗ Error: %v\n", err)
		os.Exit(1)
	}
}

func run(arguments []string) error {
	opts, showHelp, err := parseArgs(arguments)
	if err != nil {
		return err
	}
	if showHelp {
		printUsage(os.Stdout)
		return nil
	}

	if err := checkDependency("ffmpeg"); err != nil {
		return err
	}

	images, err := readImageList(opts.input)
	if err != nil {
		return err
	}
	fmt.Printf("Found %d image(s) in %s\n", len(images), opts.input)

	durationPerImage, err := calculateDuration(opts, len(images))
	if err != nil {
		return err
	}

	tempDir, err := os.MkdirTemp("", "images-to-video-")
	if err != nil {
		return fmt.Errorf("create temporary directory: %w", err)
	}
	defer func() {
		if removeErr := os.RemoveAll(tempDir); removeErr != nil {
			fmt.Fprintf(os.Stderr, "Warning: could not remove temporary directory %s: %v\n", tempDir, removeErr)
		}
	}()

	var processed []image
	if opts.lowQuality {
		processed, err = extractRawPreviews(images, tempDir)
	} else {
		processed, err = convertRawImages(images, tempDir)
	}
	if err != nil {
		return err
	}

	processed, err = fixOrientations(processed, tempDir)
	if err != nil {
		return err
	}
	processed, err = normalizeImages(processed, tempDir)
	if err != nil {
		return err
	}
	if err := buildVideo(processed, durationPerImage, opts.width, opts.height, opts.output, tempDir); err != nil {
		return err
	}

	outputPath, err := filepath.Abs(opts.output)
	if err != nil {
		outputPath = opts.output
	}
	fmt.Printf("\n✓ Video created: %s\n", outputPath)
	return nil
}

func printUsage(w io.Writer) {
	fmt.Fprintf(w, `
Usage: images-to-video <file> [options]

Create a video from a list of images.

Required:
  <file>                          Session JSON or text file with image paths

Options:
  -i, --input <file>              Legacy alternative to the positional input file
  -o, --output <file>             Output video file (default: %s)
  --duration-per-image <value>    Duration each image is shown (default: %s)
                                  Supports: ms, s, m (e.g., 3s, 500ms, 1m)
  --total-duration <value>        Total video duration, divided evenly across images
                                  Mutually exclusive with --duration-per-image
  -r, --resolution <WxH>          Video resolution (default: %s)
  --lq, --low-quality             Use embedded camera preview for RAW files (faster)
  -h, --help                      Show this help message

Supported image formats: %s
RAW formats are converted via LibRaw (dcraw_emu).
With --lq, RAW files use the embedded camera preview (exiftool) instead.
Requires: ffmpeg, dcraw_emu (LibRaw) or exiftool (--lq) for RAW formats
`, defaultOutput, defaultDuration, defaultResolution, strings.Join(supportedFormats, ", "))
}

func parseArgs(arguments []string) (options, bool, error) {
	opts := options{
		output: defaultOutput,
	}
	var positional string

	for i := 0; i < len(arguments); i++ {
		arg := arguments[i]
		name, inlineValue, hasInlineValue := strings.Cut(arg, "=")

		switch name {
		case "-h", "--help":
			return opts, true, nil
		case "--lq", "--low-quality":
			if hasInlineValue {
				return opts, false, fmt.Errorf("%s does not accept a value", name)
			}
			opts.lowQuality = true
		case "-i", "--input", "-o", "--output", "--duration-per-image", "--total-duration", "-r", "--resolution":
			value := inlineValue
			if !hasInlineValue {
				i++
				if i >= len(arguments) {
					return opts, false, fmt.Errorf("missing value for %s", name)
				}
				value = arguments[i]
			}
			if value == "" {
				return opts, false, fmt.Errorf("empty value for %s", name)
			}
			switch name {
			case "-i", "--input":
				if opts.input != "" {
					return opts, false, errors.New("input file specified more than once")
				}
				opts.input = value
			case "-o", "--output":
				opts.output = value
			case "--duration-per-image":
				opts.durationPerImage = value
			case "--total-duration":
				opts.totalDuration = value
			case "-r", "--resolution":
				opts.width, opts.height = 0, 0
				match := resolutionPattern.FindStringSubmatch(value)
				if match == nil {
					return opts, false, fmt.Errorf("invalid resolution %q; use WxH format (for example, 1920x1080)", value)
				}
				opts.width, _ = strconv.Atoi(match[1])
				opts.height, _ = strconv.Atoi(match[2])
				if opts.width <= 0 || opts.height <= 0 {
					return opts, false, errors.New("resolution dimensions must be greater than zero")
				}
			}
		default:
			if strings.HasPrefix(arg, "-") {
				return opts, false, fmt.Errorf("unknown option: %s", arg)
			}
			if positional != "" {
				return opts, false, fmt.Errorf("unexpected positional argument: %s", arg)
			}
			positional = arg
		}
	}

	if positional != "" {
		if opts.input != "" {
			return opts, false, errors.New("input file specified both positionally and with -i/--input")
		}
		opts.input = positional
	}
	if opts.input == "" {
		return opts, false, errors.New("missing required input file")
	}
	if opts.durationPerImage != "" && opts.totalDuration != "" {
		return opts, false, errors.New("--duration-per-image and --total-duration are mutually exclusive")
	}
	if opts.width == 0 {
		match := resolutionPattern.FindStringSubmatch(defaultResolution)
		opts.width, _ = strconv.Atoi(match[1])
		opts.height, _ = strconv.Atoi(match[2])
	}

	return opts, false, nil
}

func calculateDuration(opts options, imageCount int) (float64, error) {
	value := opts.durationPerImage
	if value == "" {
		value = defaultDuration
	}
	seconds, err := parseDuration(value)
	if opts.totalDuration != "" {
		seconds, err = parseDuration(opts.totalDuration)
		if err == nil {
			seconds /= float64(imageCount)
		}
	}
	if err != nil {
		return 0, err
	}
	if seconds <= 0 || math.IsInf(seconds, 0) || math.IsNaN(seconds) {
		return 0, errors.New("duration per image must be greater than zero")
	}
	return seconds, nil
}

func parseDuration(value string) (float64, error) {
	match := durationPattern.FindStringSubmatch(value)
	if match == nil {
		return 0, fmt.Errorf("invalid duration %q; use a number followed by ms, s, or m (for example, 3s, 500ms, 1m)", value)
	}
	number, err := strconv.ParseFloat(match[1], 64)
	if err != nil {
		return 0, fmt.Errorf("invalid duration %q: %w", value, err)
	}
	switch strings.ToLower(match[2]) {
	case "ms":
		return number / 1000, nil
	case "m":
		return number * 60, nil
	default:
		return number, nil
	}
}

func checkDependency(name string) error {
	if _, err := exec.LookPath(name); err != nil {
		return fmt.Errorf("%q is not installed or not in PATH; install it and try again", name)
	}
	return nil
}

func readImageList(inputFile string) ([]image, error) {
	data, err := os.ReadFile(inputFile)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("input file not found: %s", inputFile)
		}
		return nil, fmt.Errorf("read input file %s: %w", inputFile, err)
	}

	raw := strings.TrimSpace(string(data))
	var paths []string
	if strings.HasPrefix(raw, "{") {
		paths, err = readJSONImageList(data)
		if err != nil {
			return nil, fmt.Errorf("read JSON session %s: %w", inputFile, err)
		}
	} else {
		inputPath, absErr := filepath.Abs(inputFile)
		if absErr != nil {
			return nil, fmt.Errorf("resolve input file %s: %w", inputFile, absErr)
		}
		inputDir := filepath.Dir(inputPath)
		scanner := bufio.NewScanner(strings.NewReader(raw))
		scanner.Buffer(make([]byte, 64*1024), 1024*1024)
		for scanner.Scan() {
			line := strings.TrimSpace(scanner.Text())
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			if !filepath.IsAbs(line) {
				line = filepath.Join(inputDir, line)
			}
			paths = append(paths, filepath.Clean(line))
		}
		if err := scanner.Err(); err != nil {
			return nil, fmt.Errorf("parse image list: %w", err)
		}
	}

	if len(paths) == 0 {
		return nil, errors.New("input file contains no selected image paths")
	}

	images := make([]image, 0, len(paths))
	for _, path := range paths {
		if strings.TrimSpace(path) == "" {
			return nil, errors.New("input contains an empty image path")
		}
		info, statErr := os.Stat(path)
		if statErr != nil {
			if errors.Is(statErr, os.ErrNotExist) {
				return nil, fmt.Errorf("image not found: %s", path)
			}
			return nil, fmt.Errorf("inspect image %s: %w", path, statErr)
		}
		if info.IsDir() {
			return nil, fmt.Errorf("image path is a directory: %s", path)
		}
		absolutePath, absErr := filepath.Abs(path)
		if absErr != nil {
			return nil, fmt.Errorf("resolve image path %s: %w", path, absErr)
		}
		path = filepath.Clean(absolutePath)
		extension := strings.ToLower(filepath.Ext(path))
		if !nativeFormats[extension] && !rawFormats[extension] {
			return nil, fmt.Errorf("unsupported format %q for %s; supported formats: %s", extension, path, strings.Join(supportedFormats, ", "))
		}
		images = append(images, image{
			original:  path,
			extension: extension,
			path:      path,
		})
	}
	return images, nil
}

func readJSONImageList(data []byte) ([]string, error) {
	var session pickerSession
	if err := json.Unmarshal(data, &session); err != nil {
		return nil, fmt.Errorf("input looks like JSON but failed to parse: %w", err)
	}

	if session.Images != nil {
		var images []pickerImage
		if err := json.Unmarshal(session.Images, &images); err != nil {
			return nil, fmt.Errorf("invalid images list: %w", err)
		}
		paths := make([]string, 0, len(images))
		for _, item := range images {
			if item.Favorite {
				paths = append(paths, item.Path)
			}
		}
		if len(paths) == 0 {
			return nil, errors.New("JSON session contains no favorite images")
		}
		return paths, nil
	}

	if session.Favorites != nil {
		var favorites []string
		if err := json.Unmarshal(session.Favorites, &favorites); err != nil {
			return nil, fmt.Errorf("invalid favorites list: %w", err)
		}
		if len(favorites) == 0 {
			return nil, errors.New("JSON session contains no favorites")
		}
		return favorites, nil
	}
	return nil, errors.New(`JSON session must contain either "favorites" or "images"`)
}

func convertRawImages(images []image, tempDir string) ([]image, error) {
	rawCount := countRAW(images)
	if rawCount == 0 {
		return images, nil
	}
	if err := checkDependency("dcraw_emu"); err != nil {
		return nil, err
	}

	fmt.Printf("Converting %d RAW image(s) via LibRaw...\n", rawCount)
	bar := progress.NewBar(30)
	result := append([]image(nil), images...)
	converted := 0

	for index := range result {
		if !rawFormats[result[index].extension] {
			continue
		}

		dcrawOutput := result[index].original + ".tiff"
		if _, err := os.Stat(dcrawOutput); err == nil {
			return nil, fmt.Errorf("refusing to overwrite existing dcraw output: %s", dcrawOutput)
		} else if !errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("inspect expected dcraw output %s: %w", dcrawOutput, err)
		}

		command := exec.Command("dcraw_emu", "-h", "-w", "-T", "-o", "1", result[index].original)
		output, err := command.CombinedOutput()
		if err != nil {
			_ = os.Remove(dcrawOutput)
			return nil, commandError("convert RAW image "+result[index].original, command, output, err)
		}
		info, err := os.Stat(dcrawOutput)
		if err != nil || info.Size() == 0 {
			_ = os.Remove(dcrawOutput)
			if err == nil {
				err = errors.New("output file is empty")
			}
			return nil, fmt.Errorf("convert RAW image %s: expected output %s: %w", result[index].original, dcrawOutput, err)
		}

		convertedPath := filepath.Join(tempDir, uniqueTempName(index, result[index].original, ".tiff"))
		if err := moveFile(dcrawOutput, convertedPath); err != nil {
			_ = os.Remove(dcrawOutput)
			_ = os.Remove(convertedPath)
			return nil, fmt.Errorf("move converted RAW image %s: %w", result[index].original, err)
		}
		result[index].path = convertedPath
		result[index].autoRotated = true
		converted++
		bar.Print(converted, rawCount)
	}
	bar.Finish()
	return result, nil
}

func extractRawPreviews(images []image, tempDir string) ([]image, error) {
	rawCount := countRAW(images)
	if rawCount == 0 {
		return images, nil
	}
	if err := checkDependency("exiftool"); err != nil {
		return nil, err
	}

	fmt.Printf("Extracting %d RAW preview(s) via exiftool (low quality)...\n", rawCount)
	args := make([]string, 0, rawCount*7)
	previewPaths := make(map[int]string, rawCount)
	for index, item := range images {
		if !rawFormats[item.extension] {
			continue
		}
		previewPath := filepath.Join(tempDir, uniqueTempName(index, item.original, ".preview.jpg"))
		previewPaths[index] = previewPath
		if len(args) > 0 {
			args = append(args, "-execute")
		}
		args = append(args, "-b", "-PreviewImage", "-W!", previewPath, item.original)
	}
	args = append(args, "-common_args", "-q", "-q")

	command := exec.Command("exiftool", args...)
	output, err := command.CombinedOutput()
	if err != nil {
		return nil, commandError("extract RAW previews", command, output, err)
	}

	result := append([]image(nil), images...)
	bar := progress.NewBar(30)
	checked := 0
	var missing []string
	for index, previewPath := range previewPaths {
		info, statErr := os.Stat(previewPath)
		if statErr != nil || info.Size() == 0 {
			missing = append(missing, result[index].original)
		} else {
			result[index].path = previewPath
		}
		checked++
		bar.Print(checked, rawCount)
	}
	bar.Finish()
	if len(missing) > 0 {
		if err := checkDependency("dcraw_emu"); err != nil {
			return nil, fmt.Errorf("%d RAW file(s) had no embedded preview and require LibRaw: %w", len(missing), err)
		}
		fmt.Printf("  %d RAW file(s) had no embedded preview; decoding them via LibRaw...\n", len(missing))
		fallbackBar := progress.NewBar(30)
		fallbackCount := 0
		for index := range result {
			if result[index].path != result[index].original || !rawFormats[result[index].extension] {
				continue
			}
			fallbackPath := filepath.Join(tempDir, uniqueTempName(index, result[index].original, ".fallback.tiff"))
			command := exec.Command(
				"dcraw_emu", "-h", "-w", "-T", "-o", "1", "-Z", fallbackPath, result[index].original,
			)
			output, err := command.CombinedOutput()
			if err != nil {
				return nil, commandError("decode RAW image without embedded preview "+result[index].original, command, output, err)
			}
			info, err := os.Stat(fallbackPath)
			if err != nil || info.Size() == 0 {
				return nil, fmt.Errorf("decode RAW image without embedded preview %s: output is missing or empty", result[index].original)
			}
			result[index].path = fallbackPath
			result[index].autoRotated = true
			fallbackCount++
			fallbackBar.Print(fallbackCount, len(missing))
		}
		fallbackBar.Finish()
	}
	fmt.Printf("  ✓ Extracted %d preview(s)\n", rawCount-len(missing))
	return result, nil
}

func countRAW(images []image) int {
	count := 0
	for _, item := range images {
		if rawFormats[item.extension] {
			count++
		}
	}
	return count
}

func fixOrientations(images []image, tempDir string) ([]image, error) {
	var paths []string
	for _, item := range images {
		if !item.autoRotated {
			paths = append(paths, item.original)
		}
	}
	if len(paths) == 0 {
		return images, nil
	}
	if err := checkDependency("exiftool"); err != nil {
		return nil, err
	}

	fmt.Printf("Reading orientations for %d image(s)...\n", len(paths))
	orientations, err := getBatchOrientations(paths)
	if err != nil {
		return nil, err
	}

	rotationCount := 0
	for _, item := range images {
		if !item.autoRotated && transposeFilter(orientations[pathKey(item.original)]) != "" {
			rotationCount++
		}
	}
	if rotationCount == 0 {
		fmt.Println("  No rotation needed.")
		return images, nil
	}

	fmt.Printf("Rotating %d image(s)...\n", rotationCount)
	result := append([]image(nil), images...)
	bar := progress.NewBar(30)
	rotated := 0
	for index := range result {
		if result[index].autoRotated {
			continue
		}
		filter := transposeFilter(orientations[pathKey(result[index].original)])
		if filter == "" {
			continue
		}

		rotatedPath := filepath.Join(tempDir, uniqueTempName(index, result[index].original, ".rotated.jpg"))
		command := exec.Command(
			"ffmpeg", "-y", "-v", "error", "-noautorotate",
			"-i", result[index].path, "-vf", filter, "-q:v", "2", rotatedPath,
		)
		output, err := command.CombinedOutput()
		if err != nil {
			return nil, commandError("rotate image "+result[index].original, command, output, err)
		}
		result[index].path = rotatedPath
		rotated++
		bar.Print(rotated, rotationCount)
	}
	bar.Finish()
	return result, nil
}

func getBatchOrientations(imagePaths []string) (map[string]int, error) {
	args := []string{"-j", "-n", "-Orientation", "-SourceFile", "--"}
	args = append(args, imagePaths...)
	command := exec.Command("exiftool", args...)
	var stderr bytes.Buffer
	command.Stderr = &stderr
	output, err := command.Output()
	if err != nil {
		return nil, commandError("read image orientations", command, stderr.Bytes(), err)
	}

	var records []exifOrientation
	if err := json.Unmarshal(output, &records); err != nil {
		return nil, fmt.Errorf("parse exiftool orientation output: %w", err)
	}
	orientations := make(map[string]int, len(records))
	for _, record := range records {
		orientation := 1
		switch value := record.Orientation.(type) {
		case float64:
			orientation = int(value)
		case string:
			if parsed, err := strconv.Atoi(value); err == nil {
				orientation = parsed
			}
		}
		orientations[pathKey(record.SourceFile)] = orientation
	}
	return orientations, nil
}

func pathKey(path string) string {
	absolute, err := filepath.Abs(path)
	if err == nil {
		return filepath.Clean(absolute)
	}
	return filepath.Clean(path)
}

func transposeFilter(orientation int) string {
	switch orientation {
	case 2:
		return "hflip"
	case 3:
		return "transpose=clock,transpose=clock"
	case 4:
		return "vflip"
	case 5:
		return "transpose=clock,hflip"
	case 6:
		return "transpose=clock"
	case 7:
		return "transpose=cclock,hflip"
	case 8:
		return "transpose=cclock"
	default:
		return ""
	}
}

func normalizeImages(images []image, tempDir string) ([]image, error) {
	fmt.Printf("Normalizing %d image(s) for video encoding...\n", len(images))
	result := append([]image(nil), images...)
	bar := progress.NewBar(30)
	for index := range result {
		normalizedPath := filepath.Join(tempDir, fmt.Sprintf("%06d-frame.jpg", index))
		command := exec.Command(
			"ffmpeg", "-y", "-v", "error", "-i", result[index].path,
			"-frames:v", "1", "-q:v", "2", normalizedPath,
		)
		output, err := command.CombinedOutput()
		if err != nil {
			return nil, commandError("normalize image "+result[index].original, command, output, err)
		}
		result[index].path = normalizedPath
		bar.Print(index+1, len(result))
	}
	bar.Finish()
	return result, nil
}

func buildVideo(images []image, durationPerImage float64, width, height int, outputFile, tempDir string) error {
	sequenceDir := filepath.Join(tempDir, "sequence")
	if err := os.MkdirAll(sequenceDir, 0755); err != nil {
		return fmt.Errorf("create image sequence directory: %w", err)
	}

	var concat strings.Builder
	duration := strconv.FormatFloat(durationPerImage, 'f', 9, 64)
	for index, item := range images {
		extension := strings.ToLower(filepath.Ext(item.path))
		linkName := fmt.Sprintf("%06d%s", index, extension)
		linkPath := filepath.Join(sequenceDir, linkName)
		target, err := filepath.Abs(item.path)
		if err != nil {
			return fmt.Errorf("resolve processed image %s: %w", item.path, err)
		}
		if err := os.Symlink(target, linkPath); err != nil {
			return fmt.Errorf("create sequence link for %s: %w", item.original, err)
		}
		fmt.Fprintf(&concat, "file 'sequence/%s'\nduration %s\n", linkName, duration)
		if index == len(images)-1 {
			fmt.Fprintf(&concat, "file 'sequence/%s'\n", linkName)
		}
	}

	concatFile := filepath.Join(tempDir, "concat.txt")
	if err := os.WriteFile(concatFile, []byte(concat.String()), 0600); err != nil {
		return fmt.Errorf("write concat file: %w", err)
	}

	totalDuration := durationPerImage * float64(len(images))
	filter := fmt.Sprintf(
		"scale=%d:%d:force_original_aspect_ratio=decrease:out_range=tv,pad=%d:%d:(ow-iw)/2:(oh-ih)/2:color=black,setsar=1,format=yuv420p,setparams=range=limited",
		width, height, width, height,
	)
	args := []string{"-y"}
	if len(images) == 1 {
		args = append(args, "-loop", "1", "-framerate", "30", "-i", images[0].path)
	} else {
		args = append(args, "-f", "concat", "-safe", "0", "-i", concatFile)
	}
	args = append(args,
		"-vf", filter,
		"-r", "30",
		"-t", strconv.FormatFloat(totalDuration, 'f', 9, 64),
		"-c:v", "libx264",
		"-pix_fmt", "yuv420p",
		"-movflags", "+faststart",
		outputFile,
	)

	fmt.Printf("\nCreating video: %s\n", outputFile)
	fmt.Printf("  Resolution: %dx%d | Duration per image: %.3fs | Images: %d\n", width, height, durationPerImage, len(images))
	fmt.Printf("  Total duration: ~%.1fs | Output framerate: 30fps\n\n", totalDuration)

	command := exec.Command("ffmpeg", args...)
	output, err := command.CombinedOutput()
	if err != nil {
		return commandError("create video", command, output, err)
	}
	return nil
}

func uniqueTempName(index int, original, suffix string) string {
	base := filepath.Base(original)
	base = strings.TrimSuffix(base, filepath.Ext(base))
	var safe strings.Builder
	for _, character := range base {
		if character == '-' || character == '_' || character == '.' ||
			character >= '0' && character <= '9' ||
			character >= 'a' && character <= 'z' ||
			character >= 'A' && character <= 'Z' {
			safe.WriteRune(character)
		} else {
			safe.WriteByte('_')
		}
	}
	if safe.Len() == 0 {
		safe.WriteString("image")
	}
	return fmt.Sprintf("%06d-%s%s", index, safe.String(), suffix)
}

func moveFile(source, destination string) error {
	if err := os.Rename(source, destination); err == nil {
		return nil
	}

	input, err := os.Open(source)
	if err != nil {
		return err
	}
	defer input.Close()
	output, err := os.OpenFile(destination, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	copied := false
	defer func() {
		_ = output.Close()
		if !copied {
			_ = os.Remove(destination)
		}
	}()
	if _, err := io.Copy(output, input); err != nil {
		return err
	}
	if err := output.Sync(); err != nil {
		return err
	}
	if err := output.Close(); err != nil {
		return err
	}
	if err := input.Close(); err != nil {
		return err
	}
	if err := os.Remove(source); err != nil {
		return err
	}
	copied = true
	return nil
}

func commandError(action string, command *exec.Cmd, output []byte, err error) error {
	detail := strings.TrimSpace(string(output))
	if detail == "" {
		return fmt.Errorf("%s: %s: %w", action, command.String(), err)
	}
	return fmt.Errorf("%s: %s: %w\n%s", action, command.String(), err, detail)
}
