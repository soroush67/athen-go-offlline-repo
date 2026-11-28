package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"html/template"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"go-repository-manager/internal/auth"
	"go-repository-manager/internal/catalog"

	_ "github.com/lib/pq"
	"golang.org/x/mod/modfile"
)

// ── Async prefetch job store ──────────────────────────────────────────────────

type jobStatus struct {
	ID       string            `json:"id"`
	State    string            `json:"state"` // running | done | error
	Total    int               `json:"total"`
	Done     int               `json:"done"`
	OK       int               `json:"ok"`
	Errors   int               `json:"errors"`
	Results  []PrefetchResult  `json:"results"`
	Module   string            `json:"module"`
	GoVer    string            `json:"go_version"`
	Deep     bool              `json:"deep"`
	mu       sync.Mutex
}

var (
	jobs   = map[string]*jobStatus{}
	jobsMu sync.Mutex
)

var (
	cat       *catalog.Catalog
	authStore *auth.Store
	athensURL string
)

// ctxKey is used to pass user info via request context.
type ctxKey string

const ctxUser ctxKey = "user"

func main() {
	dbURL := env("DATABASE_URL", "postgres://postgres:changeme@postgres:5432/repository?sslmode=disable")
	athensURL = env("ATHENS_URL", "http://athens:3000")
	addr := env("LISTEN_ADDR", ":8081")
	adminUser := env("ADMIN_USER", "admin")
	adminPass := env("ADMIN_PASS", "admin123")

	db := mustConnectDB(dbURL)
	defer db.Close()

	cat = catalog.New(db)
	authStore = auth.New(db)

	if err := runMigrations(db); err != nil {
		log.Fatalf("migrations: %v", err)
	}
	if err := authStore.EnsureAdmin(adminUser, adminPass); err != nil {
		log.Fatalf("ensure admin: %v", err)
	}

	go syncLoop()
	go func() {
		for range time.Tick(1 * time.Hour) {
			authStore.CleanExpired()
		}
	}()

	mux := http.NewServeMux()
	mux.Handle("/ui/static/", http.StripPrefix("/ui/static/", http.FileServer(http.Dir("/web/static"))))
	mux.HandleFunc("/ui/login", loginPage)
	mux.HandleFunc("/ui/logout", logoutHandler)
	mux.HandleFunc("/ui/", requireAuth(uiRouter))

	// public
	mux.HandleFunc("/api/health", healthHandler)
	mux.HandleFunc("/api/login", apiLogin)

	// session-or-token auth (read)
	mux.HandleFunc("/api/modules", resolveUser(modulesAPIHandler))

	// session auth (write / admin)
	mux.HandleFunc("/api/logout", requireAuthAPI(apiLogout))
	mux.HandleFunc("/api/repos", requireAuthAPI(reposHandler))
	mux.HandleFunc("/api/repos/", requireAuthAPI(repoItemHandler))
	mux.HandleFunc("/api/modules/delete-batch", requireAuthAPI(requireRole("admin", moduleDeleteBatchHandler)))
	mux.HandleFunc("/api/modules/delete", requireAuthAPI(requireRole("admin", moduleDeleteHandler)))
	mux.HandleFunc("/api/cache", requireAuthAPI(cacheHandler))
	mux.HandleFunc("/api/prefetch", requireAuthAPI(prefetchHandler))
	mux.HandleFunc("/api/prefetch/gomod", requireAuthAPI(prefetchGomodHandler))
	mux.HandleFunc("/api/prefetch/job/", resolveUser(prefetchJobHandler))

	// user management (admin only)
	mux.HandleFunc("/api/users", requireAuthAPI(requireRole("admin", usersHandler)))
	mux.HandleFunc("/api/users/", requireAuthAPI(requireRole("admin", userItemHandler)))

	// activity log
	mux.HandleFunc("/api/activity", requireAuthAPI(activityHandler))

	log.Printf("manager listening on %s", addr)
	log.Fatal(http.ListenAndServe(addr, mux))
}

func mustConnectDB(url string) *sql.DB {
	for i := range 10 {
		db, err := sql.Open("postgres", url)
		if err == nil {
			if ping := db.Ping(); ping == nil {
				log.Println("DB connected")
				return db
			}
		}
		log.Printf("DB not ready (%d/10)", i+1)
		time.Sleep(time.Duration(i+1) * 2 * time.Second)
	}
	log.Fatal("could not connect to DB")
	return nil
}

func runMigrations(db *sql.DB) error {
	files, err := filepath.Glob("/migrations/*.sql")
	if err != nil {
		return err
	}
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			return err
		}
		if _, err := db.Exec(string(data)); err != nil {
			return fmt.Errorf("%s: %w", filepath.Base(f), err)
		}
		log.Printf("applied migration: %s", filepath.Base(f))
	}
	return nil
}

// ─── Auth middleware ──────────────────────────────────────────────────────────

func sessionFromRequest(r *http.Request) string {
	c, err := r.Cookie("gorep_session")
	if err != nil {
		return ""
	}
	return c.Value
}

// tokenFromRequest extracts Bearer token or basic-auth password.
func tokenFromRequest(r *http.Request) string {
	if hdr := r.Header.Get("Authorization"); hdr != "" {
		if strings.HasPrefix(hdr, "Bearer ") {
			return strings.TrimPrefix(hdr, "Bearer ")
		}
		if _, pass, ok := r.BasicAuth(); ok {
			return pass
		}
	}
	return ""
}

func clientIP(r *http.Request) string {
	if ip := r.Header.Get("X-Forwarded-For"); ip != "" {
		return strings.Split(ip, ",")[0]
	}
	return r.RemoteAddr
}

// resolveUser tries session, then API token; sets user in context if found.
// Always calls next — handlers decide what to do with unauthenticated requests.
func resolveUser(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var u *auth.User
		if tok := sessionFromRequest(r); tok != "" {
			if uid, err := authStore.Validate(tok); err == nil {
				u, _ = authStore.GetUserByID(uid)
			}
		}
		if u == nil {
			if tok := tokenFromRequest(r); tok != "" {
				u, _ = authStore.ValidateToken(tok)
			}
		}
		ctx := context.WithValue(r.Context(), ctxUser, u)
		next(w, r.WithContext(ctx))
	}
}

func requireAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		tok := sessionFromRequest(r)
		if _, err := authStore.Validate(tok); err != nil {
			http.Redirect(w, r, "/ui/login?next="+r.URL.Path, http.StatusFound)
			return
		}
		next(w, r)
	}
}

func requireAuthAPI(next http.HandlerFunc) http.HandlerFunc {
	return resolveUser(func(w http.ResponseWriter, r *http.Request) {
		u, _ := r.Context().Value(ctxUser).(*auth.User)
		if u == nil {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			json.NewEncoder(w).Encode(map[string]string{"error": "unauthorized"})
			return
		}
		next(w, r)
	})
}

func requireRole(role string, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		u, _ := r.Context().Value(ctxUser).(*auth.User)
		if u == nil || u.Role != role {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			json.NewEncoder(w).Encode(map[string]string{"error": "forbidden: requires role " + role})
			return
		}
		next(w, r)
	}
}

func currentUser(r *http.Request) *auth.User {
	u, _ := r.Context().Value(ctxUser).(*auth.User)
	return u
}

// ─── Sync loop ────────────────────────────────────────────────────────────────

type athensCatalogResponse struct {
	Modules []struct {
		Module  string `json:"module"`
		Version string `json:"version"`
	} `json:"modules"`
}

func syncFromAthens() (int, error) {
	resp, err := http.Get(athensURL + "/catalog")
	if err != nil {
		return 0, fmt.Errorf("catalog fetch: %w", err)
	}
	defer resp.Body.Close()

	var cr athensCatalogResponse
	if err := json.NewDecoder(resp.Body).Decode(&cr); err != nil {
		return 0, fmt.Errorf("catalog decode: %w", err)
	}

	count := 0
	for _, m := range cr.Modules {
		if m.Module == "" || m.Version == "" {
			continue
		}
		if err := cat.Upsert(m.Module, m.Version); err == nil {
			count++
		}
	}
	cat.RecordSync(count)
	return count, nil
}

func syncLoop() {
	time.Sleep(5 * time.Second)
	for {
		n, err := syncFromAthens()
		if err != nil {
			log.Printf("sync error: %v", err)
		} else {
			log.Printf("synced %d new modules", n)
		}
		time.Sleep(60 * time.Second)
	}
}

// ─── UI pages ─────────────────────────────────────────────────────────────────

func loginPage(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPost {
		username := r.FormValue("username")
		password := r.FormValue("password")
		token, err := authStore.Login(username, password)
		if err != nil {
			msg := "نام کاربری یا رمز اشتباه است"
			if err == auth.ErrDisabled {
				msg = "این حساب کاربری غیرفعال شده است"
			}
			authStore.LogActivity(nil, username, "login_fail", "", msg, clientIP(r))
			renderTemplate(w, "login.html", map[string]any{"Error": msg})
			return
		}
		u, _ := authStore.GetUserByID(0) // just for log
		_ = u
		authStore.LogActivity(nil, username, "login", "", "success", clientIP(r))
		http.SetCookie(w, &http.Cookie{
			Name: "gorep_session", Value: token, Path: "/",
			HttpOnly: true, SameSite: http.SameSiteStrictMode, MaxAge: 86400,
		})
		next := r.URL.Query().Get("next")
		if next == "" {
			next = "/ui/"
		}
		http.Redirect(w, r, next, http.StatusFound)
		return
	}
	renderTemplate(w, "login.html", map[string]any{})
}

func logoutHandler(w http.ResponseWriter, r *http.Request) {
	token := sessionFromRequest(r)
	authStore.Logout(token)
	http.SetCookie(w, &http.Cookie{Name: "gorep_session", Value: "", MaxAge: -1, Path: "/"})
	http.Redirect(w, r, "/ui/login", http.StatusFound)
}

type baseData struct {
	ActivePage string
	User       *auth.User
}

func uiRouter(w http.ResponseWriter, r *http.Request) {
	// resolve user for UI context
	tok := sessionFromRequest(r)
	uid, _ := authStore.Validate(tok)
	u, _ := authStore.GetUserByID(uid)
	base := baseData{User: u}

	switch {
	case r.URL.Path == "/ui/" || r.URL.Path == "/ui/dashboard":
		dashboardPage(w, r, base)
	case r.URL.Path == "/ui/repos":
		reposPage(w, r, base)
	case r.URL.Path == "/ui/modules":
		modulesPage(w, r, base)
	case r.URL.Path == "/ui/prefetch":
		renderTemplate(w, "prefetch.html", base)
	case r.URL.Path == "/ui/guide":
		renderTemplate(w, "guide.html", baseData{ActivePage: "guide", User: u})
	case r.URL.Path == "/ui/users":
		usersPage(w, r, base)
	case r.URL.Path == "/ui/activity":
		activityPage(w, r, base)
	default:
		http.NotFound(w, r)
	}
}

// ─── Dashboard ────────────────────────────────────────────────────────────────

type dashboardPageData struct {
	baseData
	AthensOK        bool
	DBOK            bool
	TotalMods       int
	TotalRepos      int
	LastSync        string
	ProxyURL        string
	RecentMods      []catalog.Module
	DBSizeHuman     string
	StorageSizeHuman string
}

func dashboardPage(w http.ResponseWriter, r *http.Request, base baseData) {
	base.ActivePage = "dashboard"
	d := dashboardPageData{baseData: base, DBOK: true, ProxyURL: "http://" + r.Host}

	resp, err := http.Get(athensURL + "/healthz")
	d.AthensOK = err == nil && resp != nil && resp.StatusCode == 200
	if resp != nil {
		resp.Body.Close()
	}

	if s, err := cat.LastSync(); err == nil && s != nil {
		d.LastSync = s.SyncedAt.Format("2006-01-02 15:04:05")
	}
	d.TotalMods, _ = cat.Count()
	d.TotalRepos, _ = cat.CountRepos()
	d.RecentMods, _ = cat.List(5, 0)

	// DB size
	var dbBytes int64
	cat.DB().QueryRow(`SELECT pg_database_size(current_database())`).Scan(&dbBytes)
	d.DBSizeHuman = humanBytes(dbBytes)

	// Athens storage size
	storagePath := env("ATHENS_STORAGE_PATH", "/var/lib/athens")
	storageBytes, _ := dirStats(storagePath)
	d.StorageSizeHuman = humanBytes(storageBytes)
	_ = storageBytes

	renderTemplate(w, "dashboard.html", d)
}

// ─── Repos page ───────────────────────────────────────────────────────────────

type reposPageData struct {
	baseData
	Repos []catalog.Repository
	Error string
	Flash string
}

func reposPage(w http.ResponseWriter, r *http.Request, base baseData) {
	base.ActivePage = "repos"
	if r.Method == http.MethodPost {
		name := strings.TrimSpace(r.FormValue("name"))
		repoType := r.FormValue("type")
		upstreamURL := strings.TrimSpace(r.FormValue("upstream_url"))
		description := strings.TrimSpace(r.FormValue("description"))

		if name == "" || repoType == "" {
			repos, _ := cat.ListRepos()
			renderTemplate(w, "repos.html", reposPageData{baseData: base, Repos: repos, Error: "نام و نوع repository الزامی است"})
			return
		}

		_, err := cat.CreateRepo(catalog.Repository{
			Name: name, Type: repoType, UpstreamURL: upstreamURL, Description: description, Enabled: true,
		})
		if err != nil {
			repos, _ := cat.ListRepos()
			renderTemplate(w, "repos.html", reposPageData{baseData: base, Repos: repos, Error: "خطا: " + err.Error()})
			return
		}
		http.Redirect(w, r, "/ui/repos?ok=1", http.StatusFound)
		return
	}

	repos, _ := cat.ListRepos()
	flash := ""
	if r.URL.Query().Get("ok") == "1" {
		flash = "Repository با موفقیت اضافه شد"
	}
	renderTemplate(w, "repos.html", reposPageData{baseData: base, Repos: repos, Flash: flash})
}

// ─── Modules page ─────────────────────────────────────────────────────────────

type modulesPageData struct {
	baseData
	Modules  []catalog.Module
	Total    int
	Page     int
	PrevPage int
	NextPage int
	HasPrev  bool
	HasNext  bool
}

func modulesPage(w http.ResponseWriter, r *http.Request, base baseData) {
	base.ActivePage = "modules"
	page, _ := strconv.Atoi(r.URL.Query().Get("page"))
	if page < 1 {
		page = 1
	}
	const pageSize = 50
	offset := (page - 1) * pageSize
	mods, _ := cat.List(pageSize, offset)
	total, _ := cat.Count()
	renderTemplate(w, "modules.html", modulesPageData{
		baseData: base, Modules: mods, Total: total, Page: page,
		PrevPage: page - 1, NextPage: page + 1,
		HasPrev: page > 1, HasNext: offset+pageSize < total,
	})
}

// ─── Users page ───────────────────────────────────────────────────────────────

type usersPageData struct {
	baseData
	Users []auth.User
	Flash string
	Error string
}

func usersPage(w http.ResponseWriter, r *http.Request, base baseData) {
	base.ActivePage = "users"
	if base.User == nil || base.User.Role != "admin" {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	users, _ := authStore.ListUsers()
	flash := r.URL.Query().Get("flash")
	renderTemplate(w, "users.html", usersPageData{baseData: base, Users: users, Flash: flash})
}

// ─── Activity page ────────────────────────────────────────────────────────────

type activityPageData struct {
	baseData
	Entries []auth.ActivityEntry
	Total   int
	Page    int
	HasNext bool
	HasPrev bool
}

func activityPage(w http.ResponseWriter, r *http.Request, base baseData) {
	base.ActivePage = "activity"
	page, _ := strconv.Atoi(r.URL.Query().Get("page"))
	if page < 1 {
		page = 1
	}
	const perPage = 50
	entries, total, _ := authStore.ListActivity(perPage, (page-1)*perPage)
	renderTemplate(w, "activity.html", activityPageData{
		baseData: base,
		Entries:  entries,
		Total:    total,
		Page:     page,
		HasNext:  page*perPage < total,
		HasPrev:  page > 1,
	})
}

// ─── API: health & auth ───────────────────────────────────────────────────────

func healthHandler(w http.ResponseWriter, r *http.Request) {
	athensStatus := "ok"
	resp, err := http.Get(athensURL + "/healthz")
	if err != nil || resp == nil || resp.StatusCode != 200 {
		athensStatus = fmt.Sprintf("error: %v", err)
	}
	if resp != nil {
		resp.Body.Close()
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{"status": "ok", "athens": athensStatus, "db": "ok"})
}

func apiLogin(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", 405)
		return
	}
	var req struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&req)

	token, err := authStore.Login(req.Username, req.Password)
	if err != nil {
		authStore.LogActivity(nil, req.Username, "login_fail", "", err.Error(), clientIP(r))
		w.WriteHeader(http.StatusUnauthorized)
		json.NewEncoder(w).Encode(map[string]string{"error": "invalid credentials"})
		return
	}
	authStore.LogActivity(nil, req.Username, "login", "", "api", clientIP(r))
	http.SetCookie(w, &http.Cookie{Name: "gorep_session", Value: token, Path: "/", HttpOnly: true, MaxAge: 86400})
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{"status": "ok"})
}

func apiLogout(w http.ResponseWriter, r *http.Request) {
	token := sessionFromRequest(r)
	authStore.Logout(token)
	http.SetCookie(w, &http.Cookie{Name: "gorep_session", Value: "", MaxAge: -1, Path: "/"})
	json.NewEncoder(w).Encode(map[string]string{"status": "ok"})
}

// ─── API: repos ───────────────────────────────────────────────────────────────

func reposHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	switch r.Method {
	case http.MethodGet:
		repos, err := cat.ListRepos()
		if err != nil {
			w.WriteHeader(500)
			json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"repos": repos})
	case http.MethodPost:
		var repo catalog.Repository
		if err := json.NewDecoder(r.Body).Decode(&repo); err != nil {
			w.WriteHeader(400)
			json.NewEncoder(w).Encode(map[string]string{"error": "invalid json"})
			return
		}
		repo.Enabled = true
		created, err := cat.CreateRepo(repo)
		if err != nil {
			w.WriteHeader(500)
			json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
			return
		}
		w.WriteHeader(http.StatusCreated)
		json.NewEncoder(w).Encode(created)
	default:
		w.WriteHeader(405)
	}
}

func repoItemHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	if len(parts) < 3 {
		w.WriteHeader(400)
		return
	}
	id, err := strconv.Atoi(parts[2])
	if err != nil {
		w.WriteHeader(400)
		json.NewEncoder(w).Encode(map[string]string{"error": "invalid id"})
		return
	}
	if len(parts) == 4 && parts[3] == "toggle" && r.Method == http.MethodPut {
		enabled, err := cat.ToggleRepo(id)
		if err != nil {
			w.WriteHeader(500)
			json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"enabled": enabled})
		return
	}
	switch r.Method {
	case http.MethodGet:
		repo, err := cat.GetRepo(id)
		if err != nil {
			w.WriteHeader(404)
			json.NewEncoder(w).Encode(map[string]string{"error": "not found"})
			return
		}
		json.NewEncoder(w).Encode(repo)
	case http.MethodPut:
		var req catalog.Repository
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			w.WriteHeader(400)
			json.NewEncoder(w).Encode(map[string]string{"error": "invalid json"})
			return
		}
		if req.Name == "" || req.Type == "" {
			w.WriteHeader(400)
			json.NewEncoder(w).Encode(map[string]string{"error": "name and type required"})
			return
		}
		if err := cat.UpdateRepo(id, req); err != nil {
			w.WriteHeader(500)
			json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
			return
		}
		u := currentUser(r)
		if u != nil {
			authStore.LogActivity(nil, u.Username, "repo_update", req.Name, "type:"+req.Type, clientIP(r))
		}
		json.NewEncoder(w).Encode(map[string]string{"status": "updated"})
	case http.MethodDelete:
		if err := cat.DeleteRepo(id); err != nil {
			w.WriteHeader(500)
			json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
			return
		}
		json.NewEncoder(w).Encode(map[string]string{"status": "deleted"})
	default:
		w.WriteHeader(405)
	}
}

// ─── API: modules ─────────────────────────────────────────────────────────────

func modulesAPIHandler(w http.ResponseWriter, r *http.Request) {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	page := 1
	if p, err := strconv.Atoi(r.URL.Query().Get("page")); err == nil && p > 0 {
		page = p
	}
	perPage := 50
	if pp, err := strconv.Atoi(r.URL.Query().Get("per_page")); err == nil && pp > 0 {
		if pp > 5000 {
			pp = 5000
		}
		perPage = pp
	}
	offset := (page - 1) * perPage

	var mods []catalog.Module
	var total int
	var err error
	if q != "" {
		mods, total, err = cat.Search(q, perPage, offset)
	} else {
		mods, err = cat.List(perPage, offset)
		if err == nil {
			total, _ = cat.Count()
		}
	}
	if err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{
		"total":    total,
		"page":     page,
		"per_page": perPage,
		"modules":  mods,
	})
}

func moduleDeleteHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodDelete {
		w.WriteHeader(405)
		return
	}
	modPath := strings.TrimSpace(r.URL.Query().Get("path"))
	version := strings.TrimSpace(r.URL.Query().Get("version"))
	if modPath == "" || version == "" {
		w.WriteHeader(400)
		json.NewEncoder(w).Encode(map[string]string{"error": "path and version required"})
		return
	}

	u := currentUser(r)
	username := "unknown"
	if u != nil {
		username = u.Username
	}

	// delete from Athens storage on disk
	athensStoragePath := env("ATHENS_STORAGE_PATH", "/app/storage")
	modDir := filepath.Join(athensStoragePath, modPath, version)
	diskErr := os.RemoveAll(modDir)

	// delete from DB
	dbErr := cat.DeleteModule(modPath, version)

	w.Header().Set("Content-Type", "application/json")
	if diskErr != nil || dbErr != nil {
		authStore.LogActivity(nil, username, "module_delete_fail", modPath+"@"+version,
			fmt.Sprintf("disk:%v db:%v", diskErr, dbErr), clientIP(r))
		w.WriteHeader(500)
		json.NewEncoder(w).Encode(map[string]string{"error": fmt.Sprintf("disk: %v, db: %v", diskErr, dbErr)})
		return
	}
	authStore.LogActivity(nil, username, "module_delete", modPath+"@"+version, "success", clientIP(r))
	log.Printf("module deleted by %s: %s@%s", username, modPath, version)
	json.NewEncoder(w).Encode(map[string]string{"status": "deleted"})
}

func moduleDeleteBatchHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodDelete {
		w.WriteHeader(405)
		return
	}
	var req struct {
		Modules []struct {
			Path    string `json:"path"`
			Version string `json:"version"`
		} `json:"modules"`
		DeleteAll bool `json:"delete_all"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		w.WriteHeader(400)
		json.NewEncoder(w).Encode(map[string]string{"error": "invalid json"})
		return
	}

	u := currentUser(r)
	username := "unknown"
	if u != nil {
		username = u.Username
	}

	athensStoragePath := env("ATHENS_STORAGE_PATH", "/app/storage")
	w.Header().Set("Content-Type", "application/json")

	if req.DeleteAll {
		// حذف همه ماژول‌ها
		mods, err := cat.List(5000, 0)
		if err != nil {
			w.WriteHeader(500)
			json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
			return
		}
		req.Modules = req.Modules[:0]
		for _, m := range mods {
			req.Modules = append(req.Modules, struct {
				Path    string `json:"path"`
				Version string `json:"version"`
			}{m.Path, m.Version})
		}
	}

	deleted := 0
	var errs []string
	for _, m := range req.Modules {
		if m.Path == "" || m.Version == "" {
			continue
		}
		modDir := filepath.Join(athensStoragePath, m.Path, m.Version)
		os.RemoveAll(modDir)
		if err := cat.DeleteModule(m.Path, m.Version); err != nil {
			errs = append(errs, m.Path+"@"+m.Version+": "+err.Error())
		} else {
			deleted++
		}
	}

	authStore.LogActivity(nil, username, "module_delete_batch", "",
		fmt.Sprintf("deleted:%d errors:%d", deleted, len(errs)), clientIP(r))
	log.Printf("batch delete by %s: %d deleted, %d errors", username, deleted, len(errs))

	resp := map[string]any{"deleted": deleted}
	if len(errs) > 0 {
		resp["errors"] = errs
	}
	json.NewEncoder(w).Encode(resp)
}

// ─── API: users ───────────────────────────────────────────────────────────────

func usersHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	u := currentUser(r)

	switch r.Method {
	case http.MethodGet:
		users, err := authStore.ListUsers()
		if err != nil {
			w.WriteHeader(500)
			json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"users": users})

	case http.MethodPost:
		var req struct {
			Username string `json:"username"`
			Password string `json:"password"`
			Role     string `json:"role"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Username == "" || req.Password == "" {
			w.WriteHeader(400)
			json.NewEncoder(w).Encode(map[string]string{"error": "username, password required"})
			return
		}
		if req.Role == "" {
			req.Role = "readonly"
		}
		created, err := authStore.CreateUser(req.Username, req.Password, req.Role)
		if err != nil {
			w.WriteHeader(500)
			json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
			return
		}
		authStore.LogActivity(nil, u.Username, "user_create", req.Username, "role:"+req.Role, clientIP(r))
		w.WriteHeader(http.StatusCreated)
		json.NewEncoder(w).Encode(created)

	default:
		w.WriteHeader(405)
	}
}

func userItemHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	u := currentUser(r)

	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	// /api/users/123  or  /api/users/123/toggle  or  /api/users/123/token
	if len(parts) < 3 {
		w.WriteHeader(400)
		return
	}
	id, err := strconv.Atoi(parts[2])
	if err != nil {
		w.WriteHeader(400)
		json.NewEncoder(w).Encode(map[string]string{"error": "invalid id"})
		return
	}

	action := ""
	if len(parts) >= 4 {
		action = parts[3]
	}

	switch {
	case action == "toggle" && r.Method == http.MethodPut:
		enabled, err := authStore.ToggleUser(id)
		if err != nil {
			w.WriteHeader(500)
			json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
			return
		}
		state := "enabled"
		if !enabled {
			state = "disabled"
		}
		authStore.LogActivity(nil, u.Username, "user_toggle", strconv.Itoa(id), state, clientIP(r))
		json.NewEncoder(w).Encode(map[string]any{"enabled": enabled})

	case action == "token" && r.Method == http.MethodPost:
		token, err := authStore.RegenerateToken(id)
		if err != nil {
			w.WriteHeader(500)
			json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
			return
		}
		authStore.LogActivity(nil, u.Username, "token_regen", strconv.Itoa(id), "", clientIP(r))
		json.NewEncoder(w).Encode(map[string]string{"api_token": token})

	case action == "" && r.Method == http.MethodPut:
		var req struct {
			Role     string `json:"role"`
			Password string `json:"password"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			w.WriteHeader(400)
			json.NewEncoder(w).Encode(map[string]string{"error": "invalid json"})
			return
		}
		if err := authStore.UpdateUser(id, req.Role, req.Password); err != nil {
			w.WriteHeader(500)
			json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
			return
		}
		authStore.LogActivity(nil, u.Username, "user_update", strconv.Itoa(id), "role:"+req.Role, clientIP(r))
		json.NewEncoder(w).Encode(map[string]string{"status": "updated"})

	case action == "" && r.Method == http.MethodDelete:
		if err := authStore.DeleteUser(id); err != nil {
			w.WriteHeader(500)
			json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
			return
		}
		authStore.LogActivity(nil, u.Username, "user_delete", strconv.Itoa(id), "", clientIP(r))
		json.NewEncoder(w).Encode(map[string]string{"status": "deleted"})

	default:
		w.WriteHeader(405)
	}
}

// ─── API: activity log ────────────────────────────────────────────────────────

func activityHandler(w http.ResponseWriter, r *http.Request) {
	page := 1
	if p, err := strconv.Atoi(r.URL.Query().Get("page")); err == nil && p > 0 {
		page = p
	}
	const perPage = 50
	entries, total, err := authStore.ListActivity(perPage, (page-1)*perPage)
	if err != nil {
		w.WriteHeader(500)
		json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{"total": total, "page": page, "entries": entries})
}

// ─── Cache handler ────────────────────────────────────────────────────────────

func cacheHandler(w http.ResponseWriter, r *http.Request) {
	cacheDir := env("NGINX_CACHE_DIR", "/app/nginx-cache")
	w.Header().Set("Content-Type", "application/json")

	switch r.Method {
	case http.MethodGet:
		size, files := dirStats(cacheDir)
		json.NewEncoder(w).Encode(map[string]any{
			"size_bytes": size, "size_human": humanBytes(size), "files": files,
		})
	case http.MethodDelete:
		entries, err := os.ReadDir(cacheDir)
		if err != nil {
			w.WriteHeader(500)
			json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
			return
		}
		for _, e := range entries {
			os.RemoveAll(filepath.Join(cacheDir, e.Name()))
		}
		u := currentUser(r)
		if u != nil {
			authStore.LogActivity(nil, u.Username, "cache_clear", "", "", clientIP(r))
		}
		log.Printf("nginx cache cleared")
		json.NewEncoder(w).Encode(map[string]string{"status": "cleared"})
	default:
		w.WriteHeader(405)
	}
}

// ─── Prefetch ─────────────────────────────────────────────────────────────────

type PrefetchResult struct {
	Module  string `json:"module"`
	Version string `json:"version"`
	Status  string `json:"status"`
	Error   string `json:"error,omitempty"`
}

// warmModule fetches a module via Athens (which uses its own GOPROXY).
func warmModule(module, version string) PrefetchResult {
	r := PrefetchResult{Module: module, Version: version}
	base := fmt.Sprintf("%s/%s/@v/%s", athensURL, module, version)
	for _, ext := range []string{".info", ".mod", ".zip"} {
		resp, err := http.Get(base + ext)
		if err != nil {
			r.Status = "error"
			r.Error = err.Error()
			return r
		}
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		if resp.StatusCode >= 400 && resp.StatusCode != 404 {
			r.Status = "error"
			r.Error = fmt.Sprintf("HTTP %d on %s", resp.StatusCode, ext)
			return r
		}
	}
	r.Status = "ok"
	return r
}

// warmModuleWithFallback tries each configured proxy repo in priority order,
// writing files directly into Athens disk storage so they are permanently hosted.
// Falls back to warmModule (Athens's own GOPROXY) if none of the proxies work.
func warmModuleWithFallback(module, version string) PrefetchResult {
	repos, err := cat.ListRepos()
	if err != nil || len(repos) == 0 {
		return warmModule(module, version)
	}

	storagePath := env("ATHENS_STORAGE_PATH", "/var/lib/athens")

	for _, repo := range repos {
		if !repo.Enabled || repo.Type != "proxy" || repo.UpstreamURL == "" {
			continue
		}
		if err := downloadToStorage(module, version, repo.UpstreamURL, storagePath); err == nil {
			log.Printf("module %s@%s fetched from proxy %s", module, version, repo.UpstreamURL)
			return PrefetchResult{Module: module, Version: version, Status: "ok"}
		}
	}

	// none of the configured proxy repos had it — fall back to Athens
	return warmModule(module, version)
}

// downloadToStorage downloads .info, .mod, .zip from proxyURL and writes them
// into the Athens disk storage directory structure.
func downloadToStorage(module, version, proxyURL, storageRoot string) error {
	// Athens disk storage: <root>/<module>/@v/<version>.{info,mod,zip}
	// Module paths may contain capital letters escaped as !lowercase in Athens,
	// but the GOPROXY protocol uses the actual module path.
	modDir := filepath.Join(storageRoot, filepath.FromSlash(module), "@v")
	if err := os.MkdirAll(modDir, 0755); err != nil {
		return err
	}

	base := strings.TrimRight(proxyURL, "/") + "/" + module + "/@v/" + version
	for _, ext := range []string{".info", ".mod", ".zip"} {
		destPath := filepath.Join(modDir, version+ext)

		// skip if already on disk
		if _, err := os.Stat(destPath); err == nil {
			continue
		}

		resp, err := http.Get(base + ext)
		if err != nil {
			return fmt.Errorf("GET %s%s: %w", base, ext, err)
		}
		defer resp.Body.Close()
		if resp.StatusCode == 404 {
			resp.Body.Close()
			return fmt.Errorf("not found: %s%s", base, ext)
		}
		if resp.StatusCode >= 400 {
			resp.Body.Close()
			return fmt.Errorf("HTTP %d: %s%s", resp.StatusCode, base, ext)
		}

		f, err := os.CreateTemp(modDir, "gorep-dl-*")
		if err != nil {
			return err
		}
		_, copyErr := io.Copy(f, resp.Body)
		f.Close()
		resp.Body.Close()
		if copyErr != nil {
			os.Remove(f.Name())
			return copyErr
		}
		if err := os.Rename(f.Name(), destPath); err != nil {
			os.Remove(f.Name())
			return err
		}
	}

	// append to the version list file
	listPath := filepath.Join(modDir, "list")
	listData, _ := os.ReadFile(listPath)
	if !strings.Contains(string(listData), version) {
		f, err := os.OpenFile(listPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0644)
		if err == nil {
			fmt.Fprintln(f, version)
			f.Close()
		}
	}

	return nil
}

func prefetchHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.WriteHeader(405)
		return
	}
	var req struct {
		Module  string `json:"module"`
		Version string `json:"version"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Module == "" || req.Version == "" {
		w.WriteHeader(400)
		json.NewEncoder(w).Encode(map[string]string{"error": "module and version required"})
		return
	}
	res := warmModuleWithFallback(req.Module, req.Version)
	if res.Status == "ok" {
		cat.Upsert(req.Module, req.Version)
	}
	u := currentUser(r)
	uname := "unknown"
	if u != nil {
		uname = u.Username
	}
	authStore.LogActivity(nil, uname, "prefetch", req.Module+"@"+req.Version, res.Status, clientIP(r))
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(res)
}

func prefetchGomodHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.WriteHeader(405)
		return
	}
	deep := r.URL.Query().Get("deep") == "true" || r.FormValue("deep") == "true"

	r.ParseMultipartForm(8 << 20)
	file, _, err := r.FormFile("gomod")
	if err != nil {
		w.WriteHeader(400)
		json.NewEncoder(w).Encode(map[string]string{"error": "gomod file required"})
		return
	}
	defer file.Close()

	data, err := io.ReadAll(io.LimitReader(file, 4<<20))
	if err != nil {
		w.WriteHeader(400)
		json.NewEncoder(w).Encode(map[string]string{"error": "read error"})
		return
	}

	mf, err := modfile.Parse("go.mod", data, nil)
	if err != nil {
		w.WriteHeader(400)
		json.NewEncoder(w).Encode(map[string]string{"error": "invalid go.mod: " + err.Error()})
		return
	}

	goVersion := ""
	if mf.Go != nil {
		goVersion = mf.Go.Version
	}

	u := currentUser(r)
	uname := "unknown"
	if u != nil {
		uname = u.Username
	}

	// build initial queue from go.mod
	type modKey struct{ Path, Version string }
	visited := map[modKey]bool{}
	var queue []modKey
	for _, req := range mf.Require {
		k := modKey{req.Mod.Path, req.Mod.Version}
		if !visited[k] {
			visited[k] = true
			queue = append(queue, k)
		}
	}

	// create async job
	jobID := fmt.Sprintf("%d", time.Now().UnixNano())
	job := &jobStatus{
		ID:     jobID,
		State:  "running",
		Total:  len(queue),
		Module: mf.Module.Mod.Path,
		GoVer:  goVersion,
		Deep:   deep,
	}
	jobsMu.Lock()
	jobs[jobID] = job
	jobsMu.Unlock()

	go func() {
		for i := 0; i < len(queue); i++ {
			cur := queue[i]
			res := warmModuleWithFallback(cur.Path, cur.Version)
			if res.Status == "ok" {
				cat.Upsert(cur.Path, cur.Version)
			}

			job.mu.Lock()
			job.Results = append(job.Results, res)
			job.Done++
			if res.Status == "ok" {
				job.OK++
			} else {
				job.Errors++
			}

			if deep && res.Status == "ok" {
				deps := fetchTransitiveDeps(cur.Path, cur.Version)
				for _, d := range deps {
					k := modKey{d.Path, d.Version}
					if !visited[k] {
						visited[k] = true
						queue = append(queue, k)
						job.Total++
					}
				}
			}
			job.mu.Unlock()
		}

		job.mu.Lock()
		job.State = "done"
		job.mu.Unlock()

		mode := "shallow"
		if deep {
			mode = "deep"
		}
		authStore.LogActivity(nil, uname, "prefetch_gomod", mf.Module.Mod.Path,
			fmt.Sprintf("%d packages (%s)", job.Total, mode), clientIP(r))

		// clean up old jobs after 30 min
		time.AfterFunc(30*time.Minute, func() {
			jobsMu.Lock()
			delete(jobs, jobID)
			jobsMu.Unlock()
		})
	}()

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{
		"job_id":     jobID,
		"module":     mf.Module.Mod.Path,
		"go_version": goVersion,
		"deep":       deep,
		"total":      len(queue),
	})
}

func prefetchJobHandler(w http.ResponseWriter, r *http.Request) {
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	if len(parts) < 4 {
		w.WriteHeader(400)
		return
	}
	jobID := parts[3]
	jobsMu.Lock()
	job, ok := jobs[jobID]
	jobsMu.Unlock()
	if !ok {
		w.WriteHeader(404)
		json.NewEncoder(w).Encode(map[string]string{"error": "job not found"})
		return
	}
	job.mu.Lock()
	defer job.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(job)
}

// fetchTransitiveDeps reads the .mod file for a module from Athens storage
// (or falls back to Athens proxy) and returns its require list.
func fetchTransitiveDeps(modPath, version string) []struct{ Path, Version string } {
	storagePath := env("ATHENS_STORAGE_PATH", "/var/lib/athens")
	modFile := filepath.Join(storagePath, filepath.FromSlash(modPath), "@v", version+".mod")

	var data []byte
	if b, err := os.ReadFile(modFile); err == nil {
		data = b
	} else {
		// fallback: fetch from Athens proxy
		url := fmt.Sprintf("%s/%s/@v/%s.mod", athensURL, modPath, version)
		resp, err := http.Get(url)
		if err != nil || resp.StatusCode != 200 {
			if resp != nil {
				resp.Body.Close()
			}
			return nil
		}
		data, _ = io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		resp.Body.Close()
	}

	mf, err := modfile.Parse("go.mod", data, nil)
	if err != nil {
		return nil
	}
	var deps []struct{ Path, Version string }
	for _, req := range mf.Require {
		if req.Indirect {
			continue // skip indirect to limit explosion; can be changed to include all
		}
		deps = append(deps, struct{ Path, Version string }{req.Mod.Path, req.Mod.Version})
	}
	return deps
}

// ─── Helpers ──────────────────────────────────────────────────────────────────

func dirStats(dir string) (int64, int64) {
	var size, files int64
	filepath.Walk(dir, func(_ string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() {
			return nil
		}
		size += info.Size()
		files++
		return nil
	})
	return size, files
}

func humanBytes(b int64) string {
	const unit = 1024
	if b < unit {
		return fmt.Sprintf("%d B", b)
	}
	div, exp := int64(unit), 0
	for n := b / unit; n >= unit; n /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %cB", float64(b)/float64(div), "KMGTPE"[exp])
}

var tmplFuncs = template.FuncMap{
	"lower": strings.ToLower,
	"add":   func(a, b int) int { return a + b },
}

func renderTemplate(w http.ResponseWriter, name string, data any) {
	var t *template.Template
	var err error
	if name == "login.html" {
		t, err = template.New("").Funcs(tmplFuncs).ParseFiles("/web/templates/login.html")
	} else {
		t, err = template.New("").Funcs(tmplFuncs).ParseFiles(
			"/web/templates/base.html",
			"/web/templates/"+name,
		)
	}
	if err != nil {
		log.Printf("template parse %s: %v", name, err)
		http.Error(w, "template error", 500)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	entry := "base"
	if name == "login.html" {
		entry = "login.html"
	}
	if err := t.ExecuteTemplate(w, entry, data); err != nil {
		log.Printf("template exec %s: %v", name, err)
	}
}

func env(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}
