#!/usr/bin/env bash
# Build a single self-contained nats-admin binary for linux/amd64.
# The SPA and SQL migrations are embedded via //go:embed.
#
# Usage:
#   scripts/build.sh                  # linux/amd64 (default)
#   GOOS=darwin GOARCH=arm64 scripts/build.sh   # override target
#
# Output: backend/nats-admin
set -euo pipefail

cd "$(dirname "$0")/.."

GOOS="${GOOS:-linux}"
GOARCH="${GOARCH:-amd64}"
TARGET_DIR="backend"
OUTPUT="${OUTPUT:-$TARGET_DIR/nats-admin}"

echo "==> building frontend (pnpm)"
(
  cd frontend
  pnpm install --frozen-lockfile
  pnpm build
)

echo "==> copying dist into embed path"
rm -rf backend/cmd/nats-admin/frontend_dist
mkdir -p backend/cmd/nats-admin/frontend_dist
cp -r frontend/dist/* backend/cmd/nats-admin/frontend_dist/

echo "==> building backend ($GOOS/$GOARCH)"
(
  cd backend
  CGO_ENABLED=0 GOOS="$GOOS" GOARCH="$GOARCH" \
    go build -ldflags="-s -w" -o "$(pwd)/nats-admin" ./cmd/nats-admin
)

echo "==> sanity-check: login payload uses 'username' (not stale 'email')"
if grep -aoF 'post("/auth/login",{username' "$OUTPUT" >/dev/null; then
  echo "    OK: bundle uses 'username'"
else
  echo "    FAIL: bundle does not contain a username login payload — frontend source/bundle mismatch" >&2
  exit 1
fi

echo "==> done: $OUTPUT ($(wc -c < "$OUTPUT") bytes)"
