#!/usr/bin/env bash
# gorep-sync.sh — Upload a go.mod to GoRepo and prefetch all dependencies
# Usage:
#   gorep-sync.sh <go.mod path>
#   gorep-sync.sh <go.mod path> --deep        # also fetch transitive deps recursively
#
# Env vars (or edit defaults below):
#   GOREP_URL      e.g. http://192.168.1.100:3000
#   GOREP_USER     default: admin
#   GOREP_PASS     default: admin123

set -euo pipefail

# ── config ──────────────────────────────────────────────
GOREP_URL="${GOREP_URL:-http://localhost:3000}"
GOREP_USER="${GOREP_USER:-admin}"
GOREP_PASS="${GOREP_PASS:-admin123}"
DEEP=0

# ── colors ──────────────────────────────────────────────
RED='\033[0;31m'; GREEN='\033[0;32m'; YELLOW='\033[1;33m'
CYAN='\033[0;36m'; BOLD='\033[1m'; RESET='\033[0m'

info()  { echo -e "${CYAN}[INFO]${RESET}  $*"; }
ok()    { echo -e "${GREEN}[OK]${RESET}    $*"; }
warn()  { echo -e "${YELLOW}[WARN]${RESET}  $*"; }
err()   { echo -e "${RED}[ERROR]${RESET} $*" >&2; }
die()   { err "$*"; exit 1; }

# ── args ─────────────────────────────────────────────────
GOMOD_FILE=""
for arg in "$@"; do
  case "$arg" in
    --deep) DEEP=1 ;;
    --help|-h)
      echo "Usage: $0 <go.mod file> [--deep]"
      echo ""
      echo "  --deep   Recursively fetch transitive deps not listed in go.mod"
      echo ""
      echo "Env vars: GOREP_URL, GOREP_USER, GOREP_PASS"
      exit 0 ;;
    -*) die "Unknown flag: $arg" ;;
    *)  GOMOD_FILE="$arg" ;;
  esac
done

[[ -z "$GOMOD_FILE" ]] && die "No go.mod file specified. Usage: $0 <go.mod file> [--deep]"
[[ -f "$GOMOD_FILE" ]] || die "File not found: $GOMOD_FILE"

# ── check dependencies ───────────────────────────────────
for cmd in curl jq; do
  command -v "$cmd" &>/dev/null || die "'$cmd' is required but not installed"
done

echo -e "${BOLD}════════════════════════════════════════${RESET}"
echo -e "${BOLD}  GoRepo Sync${RESET}  →  ${CYAN}${GOREP_URL}${RESET}"
echo -e "${BOLD}════════════════════════════════════════${RESET}"
echo ""
info "File: $GOMOD_FILE"
[[ $DEEP -eq 1 ]] && info "Mode: DEEP (recursive transitive deps)"
echo ""

# ── login ────────────────────────────────────────────────
info "Logging in as ${GOREP_USER}..."
LOGIN_RESP=$(curl -si -X POST "${GOREP_URL}/ui/login" \
  --data-urlencode "username=${GOREP_USER}" \
  --data-urlencode "password=${GOREP_PASS}" \
  2>&1)

SESSION=$(echo "$LOGIN_RESP" | grep -i "set-cookie" | grep -o "gorep_session=[^;]*" | cut -d= -f2)
[[ -z "$SESSION" ]] && die "Login failed. Check GOREP_USER / GOREP_PASS."
ok "Authenticated (session: ${SESSION:0:12}...)"
echo ""

# ── prefetch function ────────────────────────────────────
TOTAL_OK=0
TOTAL_ERR=0
declare -A FETCHED  # track already-fetched mod@ver to avoid loops

prefetch_gomod() {
  local modfile="$1"
  local label="${2:-$modfile}"

  info "Uploading: $label"

  local RESP
  RESP=$(curl -s -X POST "${GOREP_URL}/api/prefetch/gomod" \
    -H "Cookie: gorep_session=${SESSION}" \
    -F "gomod=@${modfile}" 2>&1)

  local API_ERR
  API_ERR=$(echo "$RESP" | jq -r '.error // empty' 2>/dev/null)
  [[ -n "$API_ERR" ]] && die "API error: $API_ERR"

  local MOD_NAME GO_VER TOOLCHAIN TOTAL
  MOD_NAME=$(echo "$RESP"  | jq -r '.module    // "?"')
  GO_VER=$(echo "$RESP"    | jq -r '.go_version // "?"')
  TOOLCHAIN=$(echo "$RESP" | jq -r '.toolchain // ""')
  TOTAL=$(echo "$RESP"     | jq -r '.total     // 0')

  echo -e "  ${BOLD}module:${RESET}   $MOD_NAME"
  echo -e "  ${BOLD}go:${RESET}       $GO_VER${TOOLCHAIN:+  toolchain: $TOOLCHAIN}"
  echo -e "  ${BOLD}packages:${RESET} $TOTAL"
  echo ""

  local ok_count=0 err_count=0
  local err_list=()

  while IFS= read -r line; do
    local mod ver status errmsg
    mod=$(echo "$line"    | jq -r '.module')
    ver=$(echo "$line"    | jq -r '.version')
    status=$(echo "$line" | jq -r '.status')
    errmsg=$(echo "$line" | jq -r '.error // ""')

    local key="${mod}@${ver}"

    if [[ "$status" == "ok" ]]; then
      printf "  ${GREEN}✓${RESET} %-55s %s\n" "$mod" "$ver"
      ok_count=$((ok_count + 1))
      FETCHED["$key"]=1
    else
      printf "  ${RED}✗${RESET} %-55s %s  — %s\n" "$mod" "$ver" "$errmsg"
      err_count=$((err_count + 1))
      err_list+=("$key  →  $errmsg")
    fi
  done < <(echo "$RESP" | jq -c '.results[]')

  TOTAL_OK=$((TOTAL_OK + ok_count))
  TOTAL_ERR=$((TOTAL_ERR + err_count))

  echo ""
  echo -e "  ${GREEN}✓ ${ok_count} cached${RESET}   ${RED}✗ ${err_count} errors${RESET}"

  if [[ ${#err_list[@]} -gt 0 ]]; then
    echo ""
    warn "Failed modules:"
    for e in "${err_list[@]}"; do
      echo -e "    ${RED}•${RESET} $e"
    done
  fi

  # ── DEEP MODE: fetch each module's own go.mod recursively ────
  if [[ $DEEP -eq 1 ]]; then
    echo ""
    info "Deep mode: checking transitive go.mod files..."

    local tmp_dir
    tmp_dir=$(mktemp -d)
    trap "rm -rf $tmp_dir" RETURN

    while IFS= read -r line; do
      local mod ver key
      mod=$(echo "$line" | jq -r '.module')
      ver=$(echo "$line" | jq -r '.version')
      key="${mod}@${ver}"

      # skip already fetched
      [[ -n "${FETCHED[$key]+_}" ]] && continue

      # fetch this module's go.mod from Athens proxy protocol
      local enc_mod="${mod//\//%2F}"
      local gomod_url="${GOREP_URL}/${mod}/@v/${ver}.mod"
      local tmp_mod="${tmp_dir}/$(echo "$key" | tr '/@' '__').mod"

      local http_code
      http_code=$(curl -s -o "$tmp_mod" -w "%{http_code}" "$gomod_url" \
        -H "Cookie: gorep_session=${SESSION}" 2>/dev/null)

      if [[ "$http_code" == "200" ]] && grep -q "^require" "$tmp_mod" 2>/dev/null; then
        info "  ↳ recursive: $key"
        prefetch_gomod "$tmp_mod" "$key"
      fi
    done < <(echo "$RESP" | jq -c '.results[] | select(.status=="ok")')

    rm -rf "$tmp_dir"
    trap - RETURN
  fi
}

# ── main ─────────────────────────────────────────────────
prefetch_gomod "$GOMOD_FILE"

echo ""
echo -e "${BOLD}════════════════════════════════════════${RESET}"
echo -e "${BOLD}  Summary${RESET}"
echo -e "${BOLD}════════════════════════════════════════${RESET}"
echo -e "  ${GREEN}✓ Total cached:${RESET}  $TOTAL_OK"
echo -e "  ${RED}✗ Total errors:${RESET}  $TOTAL_ERR"
echo ""

[[ $TOTAL_ERR -gt 0 ]] && exit 1 || exit 0
