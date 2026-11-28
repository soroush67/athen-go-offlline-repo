package catalog

import (
	"database/sql"
	"time"
)

type Module struct {
	ID        int
	Path      string
	Version   string
	CreatedAt time.Time
}

type SyncLog struct {
	SyncedAt    time.Time
	ModuleCount int
}

type Repository struct {
	ID          int       `json:"id"`
	Name        string    `json:"name"`
	Type        string    `json:"type"`
	UpstreamURL string    `json:"upstream_url"`
	Description string    `json:"description"`
	Enabled     bool      `json:"enabled"`
	Priority    int       `json:"priority"`
	CreatedAt   time.Time `json:"created_at"`
}

type Catalog struct {
	db *sql.DB
}

func New(db *sql.DB) *Catalog {
	return &Catalog{db: db}
}

func (c *Catalog) DB() *sql.DB { return c.db }

// --- Modules ---

func (c *Catalog) Upsert(path, version string) error {
	_, err := c.db.Exec(
		`INSERT INTO modules (path, version) VALUES ($1, $2) ON CONFLICT (path, version) DO NOTHING`,
		path, version,
	)
	return err
}

func (c *Catalog) Count() (int, error) {
	var n int
	err := c.db.QueryRow(`SELECT COUNT(*) FROM modules`).Scan(&n)
	return n, err
}

func (c *Catalog) List(limit, offset int) ([]Module, error) {
	rows, err := c.db.Query(
		`SELECT id, path, version, created_at FROM modules ORDER BY created_at DESC LIMIT $1 OFFSET $2`,
		limit, offset,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var mods []Module
	for rows.Next() {
		var m Module
		if err := rows.Scan(&m.ID, &m.Path, &m.Version, &m.CreatedAt); err != nil {
			return nil, err
		}
		mods = append(mods, m)
	}
	return mods, rows.Err()
}

func (c *Catalog) DeleteModule(path, version string) error {
	_, err := c.db.Exec(`DELETE FROM modules WHERE path=$1 AND version=$2`, path, version)
	return err
}

func (c *Catalog) Search(q string, limit, offset int) ([]Module, int, error) {
	like := "%" + q + "%"
	var total int
	if err := c.db.QueryRow(
		`SELECT COUNT(*) FROM modules WHERE path ILIKE $1`, like,
	).Scan(&total); err != nil {
		return nil, 0, err
	}
	rows, err := c.db.Query(
		`SELECT id, path, version, created_at FROM modules WHERE path ILIKE $1
		 ORDER BY path ASC LIMIT $2 OFFSET $3`,
		like, limit, offset,
	)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	var mods []Module
	for rows.Next() {
		var m Module
		if err := rows.Scan(&m.ID, &m.Path, &m.Version, &m.CreatedAt); err != nil {
			return nil, 0, err
		}
		mods = append(mods, m)
	}
	return mods, total, rows.Err()
}

func (c *Catalog) LastSync() (*SyncLog, error) {
	var s SyncLog
	err := c.db.QueryRow(
		`SELECT synced_at, module_count FROM sync_log ORDER BY id DESC LIMIT 1`,
	).Scan(&s.SyncedAt, &s.ModuleCount)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	return &s, err
}

func (c *Catalog) RecordSync(count int) error {
	_, err := c.db.Exec(`INSERT INTO sync_log (module_count) VALUES ($1)`, count)
	return err
}

// --- Repositories ---

func (c *Catalog) CreateRepo(r Repository) (Repository, error) {
	err := c.db.QueryRow(`
		INSERT INTO repositories (name, type, upstream_url, description, enabled, priority)
		VALUES ($1,$2,$3,$4,$5,$6) RETURNING id, created_at
	`, r.Name, r.Type, r.UpstreamURL, r.Description, r.Enabled, r.Priority).Scan(&r.ID, &r.CreatedAt)
	return r, err
}

func (c *Catalog) GetRepo(id int) (Repository, error) {
	var r Repository
	err := c.db.QueryRow(`
		SELECT id, name, type, upstream_url, description, enabled, priority, created_at
		FROM repositories WHERE id=$1
	`, id).Scan(&r.ID, &r.Name, &r.Type, &r.UpstreamURL, &r.Description, &r.Enabled, &r.Priority, &r.CreatedAt)
	return r, err
}

func (c *Catalog) UpdateRepo(id int, r Repository) error {
	_, err := c.db.Exec(`
		UPDATE repositories SET name=$1, type=$2, upstream_url=$3, description=$4, priority=$5
		WHERE id=$6
	`, r.Name, r.Type, r.UpstreamURL, r.Description, r.Priority, id)
	return err
}

func (c *Catalog) ListRepos() ([]Repository, error) {
	rows, err := c.db.Query(`
		SELECT id, name, type, upstream_url, description, enabled, priority, created_at
		FROM repositories ORDER BY priority ASC, created_at ASC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var repos []Repository
	for rows.Next() {
		var r Repository
		if err := rows.Scan(&r.ID, &r.Name, &r.Type, &r.UpstreamURL, &r.Description, &r.Enabled, &r.Priority, &r.CreatedAt); err != nil {
			return nil, err
		}
		repos = append(repos, r)
	}
	return repos, rows.Err()
}

func (c *Catalog) CountRepos() (int, error) {
	var n int
	err := c.db.QueryRow(`SELECT COUNT(*) FROM repositories`).Scan(&n)
	return n, err
}

func (c *Catalog) DeleteRepo(id int) error {
	_, err := c.db.Exec(`DELETE FROM repositories WHERE id=$1`, id)
	return err
}

func (c *Catalog) ToggleRepo(id int) (bool, error) {
	var enabled bool
	err := c.db.QueryRow(`
		UPDATE repositories SET enabled = NOT enabled WHERE id=$1 RETURNING enabled
	`, id).Scan(&enabled)
	return enabled, err
}
