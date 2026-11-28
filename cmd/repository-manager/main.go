package main

import (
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
	"time"

	"go-repository-manager/internal/auth"
	"go-repository-manager/internal/catalog"

	_ "github.com/lib/pq"
	"golang.org/x/mod/modfile"
)

var (
	cat       *catalog.Catalog
	authStore *auth.Store
	athensURL string
)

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
	mux.HandleFunc("/api/health", healthHandler)
	mux.HandleFunc("/api/login", apiLogin)
	mux.HandleFunc("/api/logout", requireAuthAPI(apiLogout))
	mux.HandleFunc("/api/repos", requireAuthAPI(reposHandler))
	mux.HandleFunc("/api/repos/", requireAuthAPI(repoItemHandler))
	mux.HandleFunc("/api/modules", requireAuthAPI(modulesAPIHandler))
	mux.HandleFunc("/api/cache", requireAuthAPI(cacheHandler))
	mux.HandleFunc("/api/prefetch", requireAuthAPI(prefetchHandler))
	mux.HandleFunc("/api/prefetch/gomod", requireAuthAPI(prefetchGomodHandler))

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

// ─── Auth middleware ────────────────────────────────────────────────────────

func sessionFromRequest(r *http.Request) string {
	c, err := r.Cookie("gorep_session")
	if err != nil {
		return ""
	}
	return c.Value
}

func requireAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		token := sessionFromRequest(r)
		if _, err := authStore.Validate(token); err != nil {
			http.Redirect(w, r, "/ui/login?next="+r.URL.Path, http.StatusFound)
			return
		}
		next(w, r)
	}
}

func requireAuthAPI(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		token := sessionFromRequest(r)
		if _, err := authStore.Validate(token); err != nil {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			json.NewEncoder(w).Encode(map[string]string{"error": "unauthorized"})
			return
		}
		next(w, r)
	}
}

// ─── Sync loop ───────────────────────────────────────────────────────────────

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

// ─── UI pages ────────────────────────────────────────────────────────────────

func loginPage(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPost {
		username := r.FormValue("username")
		password := r.FormValue("password")
		token, err := authStore.Login(username, password)
		if err != nil {
			renderTemplate(w, "login.html", map[string]any{"Error": "نام کاربری یا رمز اشتباه است"})
			return
		}
		http.SetCookie(w, &http.Cookie{
			Name:     "gorep_session",
			Value:    token,
			Path:     "/",
			HttpOnly: true,
			SameSite: http.SameSiteStrictMode,
			MaxAge:   86400,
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

func uiRouter(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.URL.Path == "/ui/" || r.URL.Path == "/ui/dashboard":
		dashboardPage(w, r)
	case r.URL.Path == "/ui/repos":
		reposPage(w, r)
	case r.URL.Path == "/ui/modules":
		modulesPage(w, r)
	case r.URL.Path == "/ui/prefetch":
		prefetchPage(w, r)
	case r.URL.Path == "/ui/guide":
		renderTemplate(w, "guide.html", baseData{ActivePage: "guide"})
	default:
		http.NotFound(w, r)
	}
}

type baseData struct {
	ActivePage string
}

type dashboardPageData struct {
	baseData
	AthensOK   bool
	DBOK       bool
	TotalMods  int
	TotalRepos int
	LastSync   string
	ProxyURL   string
	RecentMods []catalog.Module
}

func dashboardPage(w http.ResponseWriter, r *http.Request) {
	d := dashboardPageData{
		baseData: baseData{ActivePage: "dashboard"},
		DBOK:     true,
		ProxyURL: "http://" + r.Host,
	}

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

	renderTemplate(w, "dashboard.html", d)
}

type reposPageData struct {
	baseData
	Repos []catalog.Repository
	Error string
	Flash string
}

func reposPage(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPost {
		name := strings.TrimSpace(r.FormValue("name"))
		repoType := r.FormValue("type")
		upstreamURL := strings.TrimSpace(r.FormValue("upstream_url"))
		description := strings.TrimSpace(r.FormValue("description"))

		if name == "" || repoType == "" {
			repos, _ := cat.ListRepos()
			renderTemplate(w, "repos.html", reposPageData{
				baseData: baseData{ActivePage: "repos"},
				Repos:    repos,
				Error:    "نام و نوع repository الزامی است",
			})
			return
		}

		_, err := cat.CreateRepo(catalog.Repository{
			Name: name, Type: repoType,
			UpstreamURL: upstreamURL, Description: description, Enabled: true,
		})
		if err != nil {
			repos, _ := cat.ListRepos()
			renderTemplate(w, "repos.html", reposPageData{
				baseData: baseData{ActivePage: "repos"},
				Repos:    repos,
				Error:    "خطا: " + err.Error(),
			})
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
	renderTemplate(w, "repos.html", reposPageData{
		baseData: baseData{ActivePage: "repos"},
		Repos:    repos,
		Flash:    flash,
	})
}

type modulesPageData struct {
	baseData
	Modules  []catalog.Module
	Total    int
	Page     int
	PrevPage int
	NextPage int
	HasPrev  bool
	HasNext  bool
	Search   string
}

func modulesPage(w http.ResponseWriter, r *http.Request) {
	page, _ := strconv.Atoi(r.URL.Query().Get("page"))
	if page < 1 {
		page = 1
	}
	const pageSize = 50
	offset := (page - 1) * pageSize

	mods, err := cat.List(pageSize, offset)
	if err != nil {
		http.Error(w, "DB error", 500)
		return
	}
	total, _ := cat.Count()

	renderTemplate(w, "modules.html", modulesPageData{
		baseData: baseData{ActivePage: "modules"},
		Modules:  mods, Total: total, Page: page,
		PrevPage: page - 1, NextPage: page + 1,
		HasPrev: page > 1, HasNext: offset+pageSize < total,
	})
}

// ─── API handlers ─────────────────────────────────────────────────────────────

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
	io.LimitReader(r.Body, 4096)
	json.NewDecoder(r.Body).Decode(&req)

	token, err := authStore.Login(req.Username, req.Password)
	if err != nil {
		w.WriteHeader(http.StatusUnauthorized)
		json.NewEncoder(w).Encode(map[string]string{"error": "invalid credentials"})
		return
	}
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
	// /api/repos/123  or  /api/repos/123/toggle
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	// parts: ["api","repos","123"] or ["api","repos","123","toggle"]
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

	if r.Method == http.MethodDelete {
		if err := cat.DeleteRepo(id); err != nil {
			w.WriteHeader(500)
			json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
			return
		}
		json.NewEncoder(w).Encode(map[string]string{"status": "deleted"})
		return
	}

	w.WriteHeader(405)
}

func modulesAPIHandler(w http.ResponseWriter, r *http.Request) {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	page := 1
	if p, err := strconv.Atoi(r.URL.Query().Get("page")); err == nil && p > 0 {
		page = p
	}
	const perPage = 50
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

// ─── Prefetch ─────────────────────────────────────────────────────────────────

type PrefetchResult struct {
	Module  string `json:"module"`
	Version string `json:"version"`
	Status  string `json:"status"` // "ok" | "error"
	Error   string `json:"error,omitempty"`
}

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
	res := warmModule(req.Module, req.Version)
	if res.Status == "ok" {
		cat.Upsert(req.Module, req.Version)
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(res)
}

func prefetchGomodHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.WriteHeader(405)
		return
	}
	r.ParseMultipartForm(8 << 20) // 8 MB max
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

	var results []PrefetchResult
	for _, req := range mf.Require {
		if req.Indirect {
			// fetch indirect too — user can filter in UI
		}
		res := warmModule(req.Mod.Path, req.Mod.Version)
		if res.Status == "ok" {
			cat.Upsert(req.Mod.Path, req.Mod.Version)
		}
		results = append(results, res)
	}

	goVersion := ""
	if mf.Go != nil {
		goVersion = mf.Go.Version
	}
	toolchain := ""
	if mf.Toolchain != nil {
		toolchain = mf.Toolchain.Name
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{
		"go_version": goVersion,
		"toolchain":  toolchain,
		"module":     mf.Module.Mod.Path,
		"total":      len(results),
		"results":    results,
	})
}

func prefetchPage(w http.ResponseWriter, r *http.Request) {
	renderTemplate(w, "prefetch.html", baseData{ActivePage: "prefetch"})
}

var tmplFuncs = template.FuncMap{"lower": strings.ToLower}

// ─── Cache handler ────────────────────────────────────────────────────────────

func cacheHandler(w http.ResponseWriter, r *http.Request) {
	cacheDir := env("NGINX_CACHE_DIR", "/app/nginx-cache")
	w.Header().Set("Content-Type", "application/json")

	switch r.Method {
	case http.MethodGet:
		size, files := dirStats(cacheDir)
		json.NewEncoder(w).Encode(map[string]any{
			"size_bytes": size,
			"size_human": humanBytes(size),
			"files":      files,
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
		log.Printf("nginx cache cleared by admin")
		json.NewEncoder(w).Encode(map[string]string{"status": "cleared"})

	default:
		w.WriteHeader(405)
	}
}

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
