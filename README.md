<div dir="rtl">

# GoRepo — مدیریت مخزن آفلاین ماژول‌های Go

یک پلتفرم کامل برای میزبانی، کش و مدیریت ماژول‌های Go در شبکه‌های بسته یا محیط‌های آفلاین (air-gap).

---

## معماری

```
Client (go get / go build)
        │
        ▼
   Nginx :3000  ←── HTTP cache layer
        │
        ▼
  Manager :8081  ←── UI + API (Go)
        │
        ├── Athens :3000 (داخلی)  ←── ذخیره‌سازی دائمی (disk)
        │         │
        │         └── Upstream proxies (اینترنت / شبکه داخلی)
        │
        └── PostgreSQL :5432  ←── catalog + auth + logs
```

**نکته مهم:** Athens ماژول‌ها را روی دیسک به صورت دائمی ذخیره می‌کند (hosted storage). Nginx فقط یک لایه cache HTTP است که می‌توانید در هر زمان پاک کنید، بدون از دست دادن ماژول‌ها.

---

## امکانات

| امکان | توضیح |
|-------|-------|
| **Proxy چندگانه با fallback** | چند upstream proxy تعریف کنید؛ برای هر بسته به ترتیب اولویت امتحان می‌شوند |
| **Hosted storage دائمی** | بسته‌های دریافت‌شده روی دیسک Athens ذخیره می‌شوند، نه فقط cache |
| **جستجوی ماژول** | جستجوی زنده با highlight در تمام ماژول‌های کش‌شده |
| **Prefetch تکی** | گرم کردن یک ماژول با مشخص کردن path و version |
| **Prefetch از go.mod** | آپلود فایل go.mod → دریافت خودکار همه وابستگی‌ها |
| **مدیریت کاربران** | نقش‌ها (admin / push / readonly)، API token، فعال/غیرفعال |
| **Activity Log** | ثبت تمام عملیات با IP، کاربر و جزئیات |
| **حذف ماژول** | حذف کامل از دیسک Athens و DB توسط ادمین |
| **پاک کردن Nginx cache** | بدون از دست دادن ماژول‌های ذخیره‌شده |
| **نصب آفلاین** | bundle کامل برای محیط‌های air-gap |
| **Systemd service** | راه‌اندازی خودکار با بوت سیستم |
| **راهنمای تعاملی** | صفحه guide با مثال‌های زنده بر اساس IP/دامنه شما |

---

## پیش‌نیازها

- Docker Engine 24+ و Docker Compose v2
- Linux (Ubuntu 20+، Debian 11+، RHEL 8+)
- دسترسی root برای نصب

---

## نصب سریع (آنلاین)

```bash
git clone https://github.com/soroush67/athen-go-offlline-repo.git /opt/gorep
cd /opt/gorep
sudo bash scripts/install.sh
```

بعد از نصب، اطلاعات دسترسی در `/opt/gorep/INSTALL_INFO.txt` ذخیره می‌شود.

---

## نصب آفلاین (air-gap)

### مرحله ۱ — روی ماشین با اینترنت

```bash
git clone https://github.com/soroush67/athen-go-offlline-repo.git gorep
cd gorep
bash scripts/bundle.sh
# خروجی: gorep-bundle.tar.gz (~600MB)
```

### مرحله ۲ — انتقال به ماشین هدف

```bash
scp gorep-bundle.tar.gz user@target-server:/opt/
```

### مرحله ۳ — نصب روی ماشین هدف (بدون اینترنت)

```bash
cd /opt
tar xzf gorep-bundle.tar.gz
cd source
sudo bash scripts/install.sh --offline
```

---

## متغیرهای تنظیم نصب

```bash
sudo INSTALL_DIR=/opt/gorep \
     LISTEN_PORT=8080 \
     ADMIN_USER=admin \
     ADMIN_PASS=MySecurePass \
     DB_PASS=DbPass123 \
     bash scripts/install.sh
```

| متغیر | پیش‌فرض | توضیح |
|-------|---------|-------|
| `INSTALL_DIR` | `/opt/gorep` | مسیر نصب |
| `LISTEN_PORT` | `3000` | پورت عمومی nginx |
| `ADMIN_USER` | `admin` | نام کاربر ادمین |
| `ADMIN_PASS` | (تصادفی) | رمز ادمین |
| `DB_PASS` | (تصادفی) | رمز PostgreSQL |

---

## تنظیم Go client

```bash
# تنظیم موقت
export GOPROXY=http://YOUR-SERVER:3000
export GONOSUMDB=*

# تنظیم دائمی
go env -w GOPROXY=http://YOUR-SERVER:3000
go env -w GONOSUMDB=*
```

### تست اتصال

```bash
GOPROXY=http://YOUR-SERVER:3000 go get github.com/gin-gonic/gin@v1.9.1
```

---

## تنظیم Docker

```dockerfile
FROM golang:1.22-alpine AS builder
ENV GOPROXY=http://YOUR-SERVER:3000
ENV GONOSUMDB=*
WORKDIR /app
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN go build -o app .
```

---

## تنظیم CI/CD

<div dir="ltr">

**GitLab CI**
```yaml
variables:
  GOPROXY: "http://YOUR-SERVER:3000"
  GONOSUMDB: "*"
```

**GitHub Actions**
```yaml
env:
  GOPROXY: http://YOUR-SERVER:3000
  GONOSUMDB: "*"
```

**Jenkins**
```groovy
environment {
    GOPROXY = "http://YOUR-SERVER:3000"
    GONOSUMDB = "*"
}
```

</div>

---

## مدیریت Repositories

### نوع‌های مخزن

| نوع | کاربرد |
|-----|--------|
| **proxy** | دریافت از یک upstream (مثلاً `https://proxy.golang.org` یا `https://goproxy.cn`) |
| **hosted** | ذخیره ماژول‌های آپلودشده داخلی |
| **group** | ترکیب چند مخزن |

### اولویت‌بندی proxy ها

وقتی چند repo از نوع `proxy` دارید، سیستم برای هر بسته‌ای که می‌خواهد prefetch کند به ترتیب **عدد اولویت** (کوچکتر = بالاتر) آن‌ها را امتحان می‌کند. اگر یکی موفق بود، بسته مستقیماً در Athens disk storage ذخیره می‌شود.

**مثال:**

| نام | نوع | URL | اولویت |
|-----|-----|-----|-------|
| goproxy-cn | proxy | https://goproxy.cn | 1 |
| golang-proxy | proxy | https://proxy.golang.org | 2 |
| direct | proxy | https://goproxy.io | 3 |

---

## مدیریت کاربران

### نقش‌ها

| نقش | دسترسی‌ها |
|-----|-----------|
| **admin** | همه عملیات: مدیریت کاربران، حذف ماژول، تنظیمات |
| **push** | prefetch و آپلود ماژول |
| **readonly** | فقط مشاهده و دانلود |

### API Token

هر کاربر می‌تواند یک API token داشته باشد:

```bash
# احراز هویت با token
curl -H "Authorization: Bearer TOKEN" http://YOUR-SERVER:3000/api/modules

# یا basic auth (username:token)
curl -u "user:TOKEN" http://YOUR-SERVER:3000/api/modules
```

---

## اسکریپت gorep-sync.sh

برای prefetch خودکار از روی یک فایل `go.mod`:

```bash
# دانلود
curl -O http://YOUR-SERVER:3000/scripts/gorep-sync.sh
chmod +x gorep-sync.sh

# استفاده ساده
GOREP_URL=http://YOUR-SERVER:3000 \
GOREP_PASS=admin123 \
./gorep-sync.sh go.mod

# با دریافت وابستگی‌های عمیق (ترانزیتیو)
GOREP_URL=http://YOUR-SERVER:3000 \
GOREP_PASS=admin123 \
./gorep-sync.sh go.mod --deep
```

---

## API مرجع

### احراز هویت

```bash
# ورود با رمز عبور
curl -X POST http://YOUR-SERVER:3000/api/login \
     -H "Content-Type: application/json" \
     -d '{"username":"admin","password":"admin123"}'

# استفاده از API token
curl -H "Authorization: Bearer YOUR-TOKEN" http://YOUR-SERVER:3000/api/modules
```

### ماژول‌ها

```bash
# لیست تمام ماژول‌ها
GET /api/modules?page=1

# جستجو
GET /api/modules?q=gin&page=1

# حذف (فقط admin)
DELETE /api/modules/delete?path=github.com/foo/bar&version=v1.0.0
```

### Prefetch

```bash
# prefetch تکی
curl -X POST http://YOUR-SERVER:3000/api/prefetch \
     -H "Authorization: Bearer TOKEN" \
     -H "Content-Type: application/json" \
     -d '{"module":"github.com/gin-gonic/gin","version":"v1.9.1"}'

# prefetch از go.mod
curl -X POST http://YOUR-SERVER:3000/api/prefetch/gomod \
     -H "Authorization: Bearer TOKEN" \
     -F "gomod=@go.mod"
```

### Cache

```bash
# وضعیت cache
GET /api/cache

# پاک کردن nginx cache (ماژول‌ها حذف نمی‌شوند)
DELETE /api/cache
```

### Repositories

```bash
# لیست
GET /api/repos

# افزودن
POST /api/repos  -d '{"name":"my-proxy","type":"proxy","upstream_url":"https://goproxy.cn","priority":1}'

# ویرایش
PUT /api/repos/1  -d '{"name":"my-proxy","type":"proxy","upstream_url":"https://goproxy.cn","priority":1}'

# فعال/غیرفعال
PUT /api/repos/1/toggle

# حذف
DELETE /api/repos/1
```

---

## مدیریت سرویس

```bash
# وضعیت
systemctl status gorep

# شروع / توقف / ری‌استارت
systemctl start gorep
systemctl stop gorep
systemctl restart gorep

# لاگ‌ها
docker compose -p gorep logs -f
docker compose -p gorep logs manager
docker compose -p gorep logs athens

# وضعیت container ها
docker compose -p gorep ps
```

---

## به‌روزرسانی

```bash
cd /opt/gorep
git pull
docker build -t gorep-manager:latest .
systemctl restart gorep
```

---

## ساختار دایرکتوری

```
/opt/gorep/
├── deploy/compose/
│   ├── docker-compose.yml
│   └── .env                    ← تنظیمات (chmod 600)
├── data/
│   ├── athens/                 ← ذخیره‌سازی دائمی ماژول‌ها
│   ├── postgresql/             ← دیتابیس
│   ├── nginx-cache/            ← cache موقت HTTP
│   └── logs/                   ← لاگ‌ها
├── scripts/
│   ├── install.sh              ← اسکریپت نصب
│   ├── bundle.sh               ← ساخت bundle آفلاین
│   └── gorep-sync.sh           ← همگام‌سازی از go.mod
└── INSTALL_INFO.txt            ← اطلاعات نصب (chmod 600)
```

---

## رفع مشکلات

### سرویس راه‌اندازی نمی‌شود

```bash
docker compose -p gorep logs --tail=50
```

### ماژول پیدا نمی‌شود

```bash
# بررسی وضعیت Athens
curl http://localhost:3000/healthz

# prefetch دستی
curl -X POST http://localhost:3000/api/prefetch \
     -u "admin:PASS" \
     -H "Content-Type: application/json" \
     -d '{"module":"MODULE_PATH","version":"vX.Y.Z"}'
```

### فضای دیسک کم است

```bash
# فقط nginx cache پاک کنید (ماژول‌ها حذف نمی‌شوند)
curl -X DELETE http://localhost:3000/api/cache -u "admin:PASS"

# یا از UI: منوی Cache → پاک کردن cache
```

### ریست رمز admin

```bash
docker compose -p gorep exec manager sh -c \
  "ADMIN_PASS=NewPass /app/repository-manager --reset-admin 2>/dev/null || true"
# یا: تغییر ADMIN_PASS در .env و ری‌استارت
```

---

## لایسنس

MIT

</div>
