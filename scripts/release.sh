#!/usr/bin/env bash
# Build cross-platform release archives plus SHA256SUMS and a release.json
# manifest. Outputs land in dist/ (gitignored).
#
# Usage:
#   bash scripts/release.sh
#   RELEASE_TARGETS="linux/amd64 darwin/arm64" bash scripts/release.sh
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
DIST="${RELEASE_DIR:-$ROOT/dist}"
VERSION="${RELEASE_VERSION:-$(cat "$ROOT/VERSION")}"
COMMIT="${RELEASE_COMMIT:-$(cd "$ROOT" && git rev-parse --short HEAD 2>/dev/null || echo unknown)}"
BUILD_DATE="${RELEASE_BUILD_DATE:-$(date -u +%Y-%m-%dT%H:%M:%SZ)}"
TARGETS="${RELEASE_TARGETS:-linux/amd64 linux/arm64 darwin/amd64 darwin/arm64 windows/amd64 windows/arm64}"

LDFLAGS="-s -w \
 -X github.com/medivhc/agent-runtime/internal/buildinfo.Version=${VERSION} \
 -X github.com/medivhc/agent-runtime/internal/buildinfo.Commit=${COMMIT} \
 -X github.com/medivhc/agent-runtime/internal/buildinfo.BuildDate=${BUILD_DATE}"

STAGE="$DIST/.stage"
rm -rf "$STAGE"
mkdir -p "$STAGE"
trap 'rm -rf "$STAGE"' EXIT

echo "release: version=$VERSION commit=$COMMIT date=$BUILD_DATE"
echo "release: targets=$TARGETS"

manifest="$DIST/release.json"
checksums="$DIST/SHA256SUMS"
: >"$checksums"

{
  printf '{\n'
  printf '  "version": "%s",\n' "$VERSION"
  printf '  "commit": "%s",\n' "$COMMIT"
  printf '  "build_date": "%s",\n' "$BUILD_DATE"
  printf '  "artifacts": [\n'
} >"$manifest"

first=1
for target in $TARGETS; do
  os="${target%/*}"
  arch="${target#*/}"
  name="agent-runtime_${VERSION}_${os}_${arch}"
  dir="$STAGE/$name"
  mkdir -p "$dir"

  exe="agent-runtime"
  if [ "$os" = "windows" ]; then
    exe="agent-runtime.exe"
  fi

  echo "  building $target"
  (
    cd "$ROOT"
    CGO_ENABLED=0 GOOS="$os" GOARCH="$arch" \
      go build -trimpath -ldflags "$LDFLAGS" -o "$dir/$exe" ./cmd/agent-runtime
  )

  cp "$ROOT/README.md" "$ROOT/CHANGELOG.md" "$ROOT/RELEASE_NOTES.md" "$ROOT/VERSION" "$ROOT/config.example.json" "$dir/"
  mkdir -p "$dir/docs"
  cp -R "$ROOT/docs/." "$dir/docs/"

  archive="$DIST/$name.tar.gz"
  tar -czf "$archive" -C "$dir" .
  sum="$(sha256sum "$archive" | awk '{print $1}')"
  printf '%s  %s\n' "$sum" "$(basename "$archive")" >>"$checksums"

  if [ "$first" -eq 0 ]; then
    printf ',\n' >>"$manifest"
  fi
  first=0
  printf '    {\n' >>"$manifest"
  printf '      "target": "%s",\n' "$target" >>"$manifest"
  printf '      "file": "%s",\n' "$(basename "$archive")" >>"$manifest"
  printf '      "sha256": "%s"\n' "$sum" >>"$manifest"
  printf '    }' >>"$manifest"

  rm -rf "$dir"
done

printf '\n  ]\n}\n' >>"$manifest"

echo
echo "release artifacts:"
ls -lh "$DIST"
echo
echo "SHA256SUMS:"
cat "$checksums"
echo
echo "manifest: $manifest"
