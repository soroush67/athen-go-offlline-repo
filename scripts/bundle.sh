#!/usr/bin/env bash
# bundle.sh — روی ماشین با اینترنت اجرا کنید
# یک فایل gorep-bundle.tar.gz می‌سازد که شامل همه image ها + source است
# بعد فایل را به ماشین هدف انتقال دهید و install.sh را اجرا کنید
#
# Usage:
#   ./scripts/bundle.sh [--out /path/to/output.tar.gz]

set -euo pipefail

REPO_ROOT="$(cd "$(dirname "$0")/.." && pwd)"
OUT="${1:-$REPO_ROOT/gorep-bundle.tar.gz}"
if [[ "$1" == "--out" && -n "${2:-}" ]]; then OUT="$2"; fi

RED='\033[0;31m'; GREEN='\033[0;32m'; CYAN='\033[0;36m'; BOLD='\033[1m'; RESET='\033[0m'
info() { echo -e "${CYAN}[bundle]${RESET} $*"; }
ok()   { echo -e "${GREEN}[ok]${RESET}    $*"; }
die()  { echo -e "${RED}[error]${RESET} $*" >&2; exit 1; }

command -v docker &>/dev/null || die "docker not found"

TMPDIR=$(mktemp -d)
trap "rm -rf $TMPDIR" EXIT

echo -e "${BOLD}════════════════════════════════════════${RESET}"
echo -e "${BOLD}  GoRepo — Bundle Creator${RESET}"
echo -e "${BOLD}════════════════════════════════════════${RESET}"
echo ""

# ── 1. Build manager image ───────────────────────────────
info "Building manager image (requires internet for Go deps)..."
docker build -t gorep-manager:latest "$REPO_ROOT" 2>&1 | tail -5
ok "Manager image built"

# ── 2. Pull base images ──────────────────────────────────
IMAGES=(
  "postgres:18-alpine"
  "gomods/athens:v0.20.0"
  "nginx:1.30-alpine"
  "gorep-manager:latest"
)

info "Pulling images..."
for img in "${IMAGES[@]}"; do
  if [[ "$img" == "gorep-manager:latest" ]]; then
    echo "  → $img (already built)"
    continue
  fi
  echo "  → pulling $img"
  docker pull "$img"
done
ok "All images ready"

# ── 3. Save images to tar ────────────────────────────────
IMAGES_TAR="$TMPDIR/images.tar"
info "Saving images to tar (this may take a few minutes)..."
docker save "${IMAGES[@]}" -o "$IMAGES_TAR"
ok "Images saved: $(du -sh "$IMAGES_TAR" | cut -f1)"

# ── 4. Copy source code ──────────────────────────────────
SRC_DIR="$TMPDIR/source"
info "Copying source..."
mkdir -p "$SRC_DIR"
rsync -a --exclude='.git' --exclude='data/' --exclude='*.tar.gz' \
  --exclude='gorep-bundle*' \
  "$REPO_ROOT/" "$SRC_DIR/"

# ── 5. Pack everything ───────────────────────────────────
info "Creating bundle: $OUT"
tar -czf "$OUT" -C "$TMPDIR" images.tar source
ok "Bundle created: $OUT  ($(du -sh "$OUT" | cut -f1))"

echo ""
echo -e "${BOLD}════════════════════════════════════════${RESET}"
echo -e "${BOLD}  Bundle ready!${RESET}"
echo -e "${BOLD}════════════════════════════════════════${RESET}"
echo ""
echo "  انتقال به ماشین هدف:"
echo -e "    ${CYAN}scp $OUT user@target:/opt/gorep-bundle.tar.gz${RESET}"
echo ""
echo "  نصب روی ماشین هدف:"
echo -e "    ${CYAN}tar xzf gorep-bundle.tar.gz${RESET}"
echo -e "    ${CYAN}cd source && sudo bash scripts/install.sh --offline${RESET}"
echo ""
