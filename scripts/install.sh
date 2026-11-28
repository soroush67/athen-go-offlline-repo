#!/usr/bin/env bash
# install.sh — نصب کامل GoRepo
#
# حالت‌های اجرا:
#   sudo bash scripts/install.sh                  # آنلاین (pull از Docker Hub)
#   sudo bash scripts/install.sh --offline        # آفلاین (images.tar کنار script)
#   sudo bash scripts/install.sh --offline --bundle /path/to/gorep-bundle.tar.gz
#
# متغیرهای اختیاری:
#   INSTALL_DIR=/opt/gorep   # مسیر نصب  (پیش‌فرض: /opt/gorep)
#   LISTEN_PORT=3000         # پورت اصلی (پیش‌فرض: 3000)
#   ADMIN_USER=admin         # نام کاربر ادمین (پیش‌فرض: admin)
#   ADMIN_PASS=...           # رمز ادمین   (پیش‌فرض: تولید تصادفی)
#   DB_PASS=...              # رمز PostgreSQL (پیش‌فرض: تولید تصادفی)

set -euo pipefail

# ── رنگ‌ها ─────────────────────────────────────────────────
RED='\033[0;31m'; GREEN='\033[0;32m'; YELLOW='\033[1;33m'
CYAN='\033[0;36m'; BOLD='\033[1m'; RESET='\033[0m'

info()    { echo -e "${CYAN}[info]${RESET}  $*"; }
ok()      { echo -e "${GREEN}[ok]${RESET}    $*"; }
warn()    { echo -e "${YELLOW}[warn]${RESET}  $*"; }
err()     { echo -e "${RED}[error]${RESET} $*" >&2; }
die()     { err "$*"; exit 1; }
step()    { echo ""; echo -e "${BOLD}── $* ──${RESET}"; }
sep()     { echo -e "${BOLD}════════════════════════════════════════${RESET}"; }

# ── پارامترها ───────────────────────────────────────────────
OFFLINE=0
BUNDLE_PATH=""
REPO_ROOT="$(cd "$(dirname "$0")/.." && pwd)"

while [[ $# -gt 0 ]]; do
  case "$1" in
    --offline)      OFFLINE=1 ;;
    --bundle)       BUNDLE_PATH="${2:-}"; shift ;;
    --help|-h)
      echo "Usage: sudo bash scripts/install.sh [--offline] [--bundle path]"
      exit 0 ;;
    *) die "Unknown argument: $1" ;;
  esac
  shift
done

# ── تنظیمات ─────────────────────────────────────────────────
INSTALL_DIR="${INSTALL_DIR:-/opt/gorep}"
LISTEN_PORT="${LISTEN_PORT:-3000}"
ADMIN_USER="${ADMIN_USER:-admin}"
ADMIN_PASS="${ADMIN_PASS:-$(openssl rand -hex 10 2>/dev/null || cat /proc/sys/kernel/random/uuid | tr -d '-' | cut -c1-20)}"
DB_PASS="${DB_PASS:-$(openssl rand -hex 16 2>/dev/null || cat /proc/sys/kernel/random/uuid | tr -d '-')}"
COMPOSE_PROJECT="gorep"

sep
echo -e "${BOLD}  GoRepo — Installer${RESET}  $([ $OFFLINE -eq 1 ] && echo '[OFFLINE]' || echo '[ONLINE]')"
sep
echo ""

# ── بررسی root ──────────────────────────────────────────────
[[ "$(id -u)" -eq 0 ]] || die "این script باید با sudo اجرا شود."

# ── بررسی Docker ────────────────────────────────────────────
step "بررسی پیش‌نیازها"

check_docker() {
  if ! command -v docker &>/dev/null; then
    if [[ $OFFLINE -eq 1 ]]; then
      die "Docker یافت نشد. لطفاً Docker را به صورت دستی نصب کنید."
    fi
    info "نصب Docker..."
    install_docker
  else
    ok "Docker: $(docker --version | cut -d' ' -f3 | tr -d ',')"
  fi

  if ! docker compose version &>/dev/null 2>&1; then
    die "Docker Compose v2 یافت نشد. نسخه Docker را به‌روز کنید."
  fi
  ok "Docker Compose: $(docker compose version --short 2>/dev/null || echo 'found')"
}

install_docker() {
  if command -v apt-get &>/dev/null; then
    apt-get update -qq
    apt-get install -y -qq ca-certificates curl gnupg lsb-release
    curl -fsSL https://download.docker.com/linux/ubuntu/gpg | \
      gpg --dearmor -o /usr/share/keyrings/docker-archive-keyring.gpg
    echo "deb [arch=$(dpkg --print-architecture) signed-by=/usr/share/keyrings/docker-archive-keyring.gpg] \
      https://download.docker.com/linux/ubuntu $(lsb_release -cs) stable" \
      > /etc/apt/sources.list.d/docker.list
    apt-get update -qq
    apt-get install -y -qq docker-ce docker-ce-cli containerd.io docker-compose-plugin
    systemctl enable --now docker
    ok "Docker نصب شد"
  elif command -v yum &>/dev/null; then
    yum install -y -q yum-utils
    yum-config-manager --add-repo https://download.docker.com/linux/centos/docker-ce.repo
    yum install -y -q docker-ce docker-ce-cli containerd.io docker-compose-plugin
    systemctl enable --now docker
    ok "Docker نصب شد"
  else
    die "توزیع Linux پشتیبانی نمی‌شود. لطفاً Docker را به صورت دستی نصب کنید."
  fi
}

check_docker

# ── بارگذاری image های offline ──────────────────────────────
if [[ $OFFLINE -eq 1 ]]; then
  step "بارگذاری Docker images از bundle"

  IMAGES_TAR=""

  # اگر --bundle داده شده
  if [[ -n "$BUNDLE_PATH" ]]; then
    [[ -f "$BUNDLE_PATH" ]] || die "فایل bundle یافت نشد: $BUNDLE_PATH"
    info "Extract bundle: $BUNDLE_PATH"
    BUNDLE_TMP=$(mktemp -d)
    trap "rm -rf $BUNDLE_TMP" EXIT
    tar xzf "$BUNDLE_PATH" -C "$BUNDLE_TMP"
    IMAGES_TAR="$BUNDLE_TMP/images.tar"
    # اگر source هم در bundle بود، آن را به عنوان REPO_ROOT استفاده کن
    [[ -d "$BUNDLE_TMP/source" ]] && REPO_ROOT="$BUNDLE_TMP/source"
  fi

  # اگر images.tar کنار script بود
  if [[ -z "$IMAGES_TAR" ]]; then
    SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
    if [[ -f "$SCRIPT_DIR/../images.tar" ]]; then
      IMAGES_TAR="$SCRIPT_DIR/../images.tar"
    elif [[ -f "$SCRIPT_DIR/images.tar" ]]; then
      IMAGES_TAR="$SCRIPT_DIR/images.tar"
    fi
  fi

  [[ -n "$IMAGES_TAR" && -f "$IMAGES_TAR" ]] || \
    die "images.tar یافت نشد. از --bundle استفاده کنید یا images.tar را کنار script قرار دهید."

  info "Loading images from: $IMAGES_TAR ($(du -sh "$IMAGES_TAR" | cut -f1))"
  docker load -i "$IMAGES_TAR"
  ok "Images بارگذاری شدند"
fi

# ── ساختار دایرکتوری ────────────────────────────────────────
step "ساختار پوشه‌ها"
DATA_DIR="$INSTALL_DIR/data"

for d in \
  "$INSTALL_DIR" \
  "$DATA_DIR/postgresql" \
  "$DATA_DIR/athens" \
  "$DATA_DIR/nginx-cache" \
  "$DATA_DIR/logs"; do
  mkdir -p "$d"
done
ok "پوشه‌ها ایجاد شدند: $INSTALL_DIR"

# ── کپی source ──────────────────────────────────────────────
step "کپی فایل‌های پروژه"
if [[ "$(realpath "$REPO_ROOT")" != "$(realpath "$INSTALL_DIR")" ]]; then
  rsync -a --exclude='data/' --exclude='*.tar.gz' --exclude='gorep-bundle*' \
    "$REPO_ROOT/" "$INSTALL_DIR/"
  ok "فایل‌ها کپی شدند"
else
  ok "نصب در همان مسیر — کپی لازم نیست"
fi

# ── Build manager image ──────────────────────────────────────
step "Build manager Docker image"
if [[ $OFFLINE -eq 1 ]]; then
  # در حالت offline، manager image باید در bundle بوده باشد
  if docker image inspect gorep-manager:latest &>/dev/null 2>&1; then
    ok "Manager image از bundle بارگذاری شد"
  else
    die "Manager image در bundle یافت نشد. bundle را با scripts/bundle.sh بسازید."
  fi
else
  info "Building manager image (نیاز به اینترنت برای Go dependencies)..."
  docker build -t gorep-manager:latest "$INSTALL_DIR" 2>&1 | \
    grep -E "^Step|^Successfully|error" || true
  ok "Manager image build شد"
fi

# ── فایل .env ───────────────────────────────────────────────
step "تنظیم .env"
ENV_FILE="$INSTALL_DIR/deploy/compose/.env"

if [[ -f "$ENV_FILE" ]]; then
  warn ".env از قبل وجود دارد — بازنویسی نمی‌شود"
  warn "اگر می‌خواهید تنظیمات را تغییر دهید: $ENV_FILE"
else
  cat > "$ENV_FILE" <<EOF
# GoRepo configuration — $(date +%Y-%m-%d)
DATA_ROOT=${DATA_DIR}
POSTGRES_PASSWORD=${DB_PASS}
ADMIN_USER=${ADMIN_USER}
ADMIN_PASS=${ADMIN_PASS}
LISTEN_PORT=${LISTEN_PORT}
ATHENS_STORAGE_TYPE=disk
ATHENS_DISK_STORAGE_ROOT=/var/lib/athens
EOF
  chmod 600 "$ENV_FILE"
  ok ".env ساخته شد"
fi

# ── آپدیت docker-compose برای image از cache ────────────────
COMPOSE_FILE="$INSTALL_DIR/deploy/compose/docker-compose.yml"

# اگر offline، manager از build نشود و از image استفاده شود
if [[ $OFFLINE -eq 1 ]]; then
  if ! grep -q "image: gorep-manager" "$COMPOSE_FILE"; then
    sed -i 's|build:|image: gorep-manager:latest\n    # build:|' "$COMPOSE_FILE" 2>/dev/null || true
  fi
fi

# ── Systemd service ──────────────────────────────────────────
step "ایجاد Systemd service"
SERVICE_FILE="/etc/systemd/system/gorep.service"
cat > "$SERVICE_FILE" <<EOF
[Unit]
Description=GoRepo — Go Module Repository Manager
After=docker.service network-online.target
Requires=docker.service
StartLimitIntervalSec=60
StartLimitBurst=3

[Service]
Type=oneshot
RemainAfterExit=yes
WorkingDirectory=${INSTALL_DIR}/deploy/compose
ExecStart=/usr/bin/docker compose -p ${COMPOSE_PROJECT} up -d --remove-orphans
ExecStop=/usr/bin/docker compose -p ${COMPOSE_PROJECT} down
ExecReload=/usr/bin/docker compose -p ${COMPOSE_PROJECT} restart
TimeoutStartSec=120
Restart=on-failure

[Install]
WantedBy=multi-user.target
EOF

systemctl daemon-reload
systemctl enable gorep.service
ok "Systemd service ایجاد شد: gorep.service"

# ── راه‌اندازی ────────────────────────────────────────────────
step "راه‌اندازی سرویس‌ها"
cd "$INSTALL_DIR/deploy/compose"

# اگر compose file از image gorep-manager استفاده می‌کند (offline)، build را حذف کن
if [[ $OFFLINE -eq 1 ]] && grep -q "build:" "$COMPOSE_FILE" 2>/dev/null; then
  # موقتاً از image استفاده کن
  docker compose -p "$COMPOSE_PROJECT" \
    --env-file "$ENV_FILE" \
    up -d --remove-orphans --no-build 2>&1 | tail -10 || \
  docker compose -p "$COMPOSE_PROJECT" \
    --env-file "$ENV_FILE" \
    up -d --remove-orphans 2>&1 | tail -10
else
  docker compose -p "$COMPOSE_PROJECT" \
    --env-file "$ENV_FILE" \
    up -d --remove-orphans 2>&1 | tail -10
fi

# ── Health check ─────────────────────────────────────────────
step "بررسی سلامت سرویس‌ها"
TIMEOUT=60
ELAPSED=0
info "صبر می‌کنیم تا سرویس‌ها آماده شوند (حداکثر ${TIMEOUT}s)..."

while [[ $ELAPSED -lt $TIMEOUT ]]; do
  HTTP=$(curl -sf "http://localhost:${LISTEN_PORT}/api/health" 2>/dev/null | grep -o '"status":"ok"' || true)
  if [[ "$HTTP" == '"status":"ok"' ]]; then
    ok "سرویس در دسترس است"
    break
  fi
  sleep 3
  ELAPSED=$((ELAPSED+3))
  printf "."
done
echo ""

if [[ $ELAPSED -ge $TIMEOUT ]]; then
  warn "سرویس در ${TIMEOUT}s آماده نشد — log ها را بررسی کنید:"
  warn "  docker compose -p ${COMPOSE_PROJECT} logs --tail=20"
fi

# ── دستورات مفید ────────────────────────────────────────────
step "دستورات مفید"
cat << EOF
  systemctl start gorep         # راه‌اندازی
  systemctl stop  gorep         # توقف
  systemctl status gorep        # وضعیت

  docker compose -p ${COMPOSE_PROJECT} logs -f       # لاگ‌ها
  docker compose -p ${COMPOSE_PROJECT} logs manager  # لاگ manager
  docker compose -p ${COMPOSE_PROJECT} ps            # وضعیت container ها
  docker compose -p ${COMPOSE_PROJECT} restart       # ریستارت

  # به‌روزرسانی (بعداً):
  cd ${INSTALL_DIR} && git pull
  docker build -t gorep-manager:latest .
  systemctl restart gorep
EOF

# ── نمایش اطلاعات نهایی ─────────────────────────────────────
echo ""
sep
echo -e "${BOLD}  نصب کامل شد!${RESET}"
sep
echo ""
echo -e "  ${BOLD}آدرس:${RESET}        http://$(hostname -I | awk '{print $1}'):${LISTEN_PORT}"
echo -e "  ${BOLD}Dashboard:${RESET}   http://$(hostname -I | awk '{print $1}'):${LISTEN_PORT}/ui/"
echo ""
echo -e "  ${BOLD}نام کاربری:${RESET}  ${ADMIN_USER}"
echo -e "  ${BOLD}رمز عبور:${RESET}    ${ADMIN_PASS}"
echo ""
echo -e "  ${BOLD}تنظیم Go client:${RESET}"
echo -e "    export GOPROXY=http://$(hostname -I | awk '{print $1}'):${LISTEN_PORT}"
echo ""
echo -e "  ${BOLD}فایل .env:${RESET}   ${ENV_FILE}"
echo ""

# ذخیره اطلاعات نصب
cat > "$INSTALL_DIR/INSTALL_INFO.txt" <<EOF
GoRepo Installation
===================
Date:       $(date)
Host:       $(hostname)
URL:        http://$(hostname -I | awk '{print $1}'):${LISTEN_PORT}
Admin:      ${ADMIN_USER} / ${ADMIN_PASS}
DB Pass:    ${DB_PASS}
Install:    ${INSTALL_DIR}
Data:       ${DATA_DIR}
Mode:       $([ $OFFLINE -eq 1 ] && echo 'offline' || echo 'online')
EOF
chmod 600 "$INSTALL_DIR/INSTALL_INFO.txt"
echo -e "  ${BOLD}اطلاعات نصب:${RESET} ${INSTALL_DIR}/INSTALL_INFO.txt"
echo ""
