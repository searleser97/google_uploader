#!/usr/bin/env bash
# Build .deb packages. Usage: packaging/build-deb.sh VERSION [CLIENT_JSON]
# CLIENT_JSON (optional) is baked into the binaries so users only have to sign in with Google.
set -euo pipefail
VERSION=${1:?version, e.g. 0.1.0}; CLIENT_JSON=${2:-}
ROOT=$(cd "$(dirname "$0")/.." && pwd); OUT=$ROOT/dist; mkdir -p "$OUT"
COMMANDS="copy-missing-files organize-by-date google-uploader media-workflow pick-images images-to-video yt-playlist"
LDFLAGS="-s -w"
[ -n "$CLIENT_JSON" ] && LDFLAGS="$LDFLAGS -X github.com/searleser97/media_workflow_tools/internal/gauth.embeddedClient=$(base64 -w0 "$CLIENT_JSON")"
for ARCH in amd64 arm64; do
  PKG=$(mktemp -d); chmod 755 "$PKG"; mkdir -p "$PKG/usr/bin" "$PKG/DEBIAN"
  for c in $COMMANDS; do (cd "$ROOT" && CGO_ENABLED=0 GOOS=linux GOARCH=$ARCH go build -ldflags "$LDFLAGS" -o "$PKG/usr/bin/$c" "./$c"); done
  SIZE=$(du -sk "$PKG/usr" | cut -f1)
  cat > "$PKG/DEBIAN/control" <<EOF
Package: media-workflow-tools
Version: $VERSION
Section: utils
Priority: optional
Architecture: $ARCH
Installed-Size: $SIZE
Maintainer: searleser97 <noreply@users.noreply.github.com>
Homepage: https://github.com/searleser97/google_uploader
Description: Copy, organize and upload photos/videos to Google Photos and YouTube
 google-uploader signs in with Google in your browser (no code to paste),
 plus copy-missing-files, organize-by-date, media-workflow, pick-images,
 images-to-video and yt-playlist.
EOF
  dpkg-deb --root-owner-group --build "$PKG" "$OUT/media-workflow-tools_${VERSION}_${ARCH}.deb" >/dev/null
  rm -rf "$PKG"
done
ls -l "$OUT"
