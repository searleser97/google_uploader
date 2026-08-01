# Quick Start

## Install

```bash
cd ~/dev/yt_uploader_tool
brew install go ffmpeg exiftool libraw
go mod download
make install
```

Ensure `~/.local/bin` is in your `PATH`.

## Import and organize media

```bash
media-workflow --images-only /path/to/sd-card /path/to/media-library
```

The workflow copies missing media, organizes it into date folders, generates a picker session for exactly the newly organized images, and uploads unless `--skip-upload` is supplied.

## Select images

Use the picker-session path printed by `media-workflow`:

```bash
pick-images -o /path/to/media-library/.media-workflow/sessions/pick-START--END.json
```

All workflow-generated images begin selected. Press `f` or Space to deselect an image, arrow keys to navigate, and `q` to save.

For a manual selection:

```bash
pick-images /photos/2026_03_10 /photos/2026_03_11 -o trip.json --select-all
```

## Create a video

```bash
images-to-video trip.json --total-duration 3m --lq -o trip.mp4
```

Omit `--lq` to decode RAW files through LibRaw at higher quality.

## Build without installing

```bash
make build
./bin/media-workflow --help
./bin/pick-images --help
./bin/images-to-video --help
```
