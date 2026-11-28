<div dir="rtl">

# مدیریت مخزن Go (Athens)

یک پراکسی آفلاین‌محور برای ماژول‌های Go، مبتنی بر Athens، با یک پنل مدیریتی ساده.

## معماری

```
 Client (go get)
       |
  :3000 (Nginx)
   /    \
  /ui    /  (rest)
  |        |
Manager   Athens
  |        |
  PG     disk storage (data/athens/)
```

## راه‌اندازی سریع

```bash
# کلون و اجرا
make up

# تست با go client
GOPROXY=http://localhost:3000 go get github.com/pkg/errors@latest

# بررسی سلامت
curl http://localhost:3000/api/health

# تست کامل
make smoke
```

پنل مدیریتی: http://localhost:3000/ui/

## دستورات Makefile

| دستور | عملکرد |
|-------|---------|
| `make up` | اجرای کامل stack |
| `make down` | توقف |
| `make logs` | مشاهده لاگ‌ها |
| `make smoke` | تست سریع |
| `make shell-db` | اتصال به PostgreSQL |
| `make build` | ساخت binary محلی |

## فایل تنظیمات

فایل `deploy/compose/.env` از روی `.env.example` ساخته می‌شود. قبل از استفاده در محیط واقعی، رمز عبور را تغییر دهید.

</div>
