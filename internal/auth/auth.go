package auth

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"time"

	"golang.org/x/crypto/bcrypt"
)

var ErrInvalidCredentials = errors.New("invalid credentials")
var ErrDisabled = errors.New("account disabled")

type Store struct {
	db *sql.DB
}

type User struct {
	ID        int
	Username  string
	Role      string
	Enabled   bool
	APIToken  string
	LastLogin *time.Time
	CreatedAt time.Time
}

func New(db *sql.DB) *Store {
	return &Store{db: db}
}

func (s *Store) EnsureAdmin(username, password string) error {
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(`
		INSERT INTO users (username, password_hash, role, enabled)
		VALUES ($1, $2, 'admin', true)
		ON CONFLICT (username) DO UPDATE
		  SET password_hash = EXCLUDED.password_hash,
		      role = CASE WHEN users.role = 'admin' THEN 'admin' ELSE EXCLUDED.role END
	`, username, string(hash))
	return err
}

func (s *Store) Login(username, password string) (string, error) {
	var id int
	var hash string
	var enabled bool
	err := s.db.QueryRow(
		`SELECT id, password_hash, enabled FROM users WHERE username=$1`, username,
	).Scan(&id, &hash, &enabled)
	if err == sql.ErrNoRows {
		return "", ErrInvalidCredentials
	}
	if err != nil {
		return "", err
	}
	if !enabled {
		return "", ErrDisabled
	}
	if err := bcrypt.CompareHashAndPassword([]byte(hash), []byte(password)); err != nil {
		return "", ErrInvalidCredentials
	}

	token := randomHex(32)
	expires := time.Now().Add(24 * time.Hour)
	_, err = s.db.Exec(`INSERT INTO sessions (token, user_id, expires_at) VALUES ($1,$2,$3)`, token, id, expires)
	if err != nil {
		return "", err
	}
	s.db.Exec(`UPDATE users SET last_login=NOW() WHERE id=$1`, id)
	return token, nil
}

func (s *Store) Validate(token string) (int, error) {
	var userID int
	var expires time.Time
	err := s.db.QueryRow(`SELECT user_id, expires_at FROM sessions WHERE token=$1`, token).Scan(&userID, &expires)
	if err == sql.ErrNoRows || (err == nil && time.Now().After(expires)) {
		return 0, errors.New("invalid or expired session")
	}
	if err != nil {
		return 0, err
	}
	return userID, nil
}

// ValidateToken checks an API token (Bearer / basic auth) and returns the user.
func (s *Store) ValidateToken(token string) (*User, error) {
	var u User
	err := s.db.QueryRow(
		`SELECT id, username, role, enabled FROM users WHERE api_token=$1`, token,
	).Scan(&u.ID, &u.Username, &u.Role, &u.Enabled)
	if err == sql.ErrNoRows {
		return nil, errors.New("invalid token")
	}
	if err != nil {
		return nil, err
	}
	if !u.Enabled {
		return nil, ErrDisabled
	}
	return &u, nil
}

// GetUserByID returns user info (used in middleware to pass role to handlers).
func (s *Store) GetUserByID(id int) (*User, error) {
	var u User
	var tok sql.NullString
	err := s.db.QueryRow(
		`SELECT id, username, role, enabled, COALESCE(api_token,'') FROM users WHERE id=$1`, id,
	).Scan(&u.ID, &u.Username, &u.Role, &u.Enabled, &tok)
	if err != nil {
		return nil, err
	}
	u.APIToken = tok.String
	return &u, nil
}

func (s *Store) Logout(token string) {
	s.db.Exec(`DELETE FROM sessions WHERE token=$1`, token)
}

func (s *Store) CleanExpired() {
	s.db.Exec(`DELETE FROM sessions WHERE expires_at < NOW()`)
}

// ─── User management ─────────────────────────────────────────────────────────

func (s *Store) ListUsers() ([]User, error) {
	rows, err := s.db.Query(`
		SELECT id, username, role, enabled, COALESCE(api_token,''), created_at
		FROM users ORDER BY id ASC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var users []User
	for rows.Next() {
		var u User
		if err := rows.Scan(&u.ID, &u.Username, &u.Role, &u.Enabled, &u.APIToken, &u.CreatedAt); err != nil {
			return nil, err
		}
		users = append(users, u)
	}
	return users, rows.Err()
}

func (s *Store) CreateUser(username, password, role string) (User, error) {
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return User{}, err
	}
	token := randomHex(32)
	var u User
	err = s.db.QueryRow(`
		INSERT INTO users (username, password_hash, role, enabled, api_token)
		VALUES ($1,$2,$3,true,$4)
		RETURNING id, username, role, enabled, api_token, created_at
	`, username, string(hash), role, token).Scan(
		&u.ID, &u.Username, &u.Role, &u.Enabled, &u.APIToken, &u.CreatedAt,
	)
	return u, err
}

func (s *Store) UpdateUser(id int, role, password string) error {
	if password != "" {
		hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
		if err != nil {
			return err
		}
		_, err = s.db.Exec(`UPDATE users SET role=$1, password_hash=$2 WHERE id=$3`, role, string(hash), id)
		return err
	}
	_, err := s.db.Exec(`UPDATE users SET role=$1 WHERE id=$2`, role, id)
	return err
}

func (s *Store) ToggleUser(id int) (bool, error) {
	var enabled bool
	err := s.db.QueryRow(`UPDATE users SET enabled=NOT enabled WHERE id=$1 RETURNING enabled`, id).Scan(&enabled)
	return enabled, err
}

func (s *Store) DeleteUser(id int) error {
	_, err := s.db.Exec(`DELETE FROM users WHERE id=$1`, id)
	return err
}

func (s *Store) RegenerateToken(id int) (string, error) {
	token := randomHex(32)
	_, err := s.db.Exec(`UPDATE users SET api_token=$1 WHERE id=$2`, token, id)
	return token, err
}

// ─── Activity log ─────────────────────────────────────────────────────────────

type ActivityEntry struct {
	ID        int
	UserID    *int
	Username  string
	Action    string
	Target    string
	Detail    string
	IP        string
	CreatedAt time.Time
}

func (s *Store) LogActivity(userID *int, username, action, target, detail, ip string) {
	s.db.Exec(`
		INSERT INTO activity_log (user_id, username, action, target, detail, ip)
		VALUES ($1,$2,$3,$4,$5,$6)
	`, userID, username, action, target, detail, ip)
}

func (s *Store) ListActivity(limit, offset int) ([]ActivityEntry, int, error) {
	var total int
	s.db.QueryRow(`SELECT COUNT(*) FROM activity_log`).Scan(&total)

	rows, err := s.db.Query(`
		SELECT id, user_id, username, action, target, detail, ip, created_at
		FROM activity_log ORDER BY created_at DESC LIMIT $1 OFFSET $2
	`, limit, offset)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	var entries []ActivityEntry
	for rows.Next() {
		var e ActivityEntry
		var uid sql.NullInt64
		if err := rows.Scan(&e.ID, &uid, &e.Username, &e.Action, &e.Target, &e.Detail, &e.IP, &e.CreatedAt); err != nil {
			return nil, 0, err
		}
		if uid.Valid {
			id := int(uid.Int64)
			e.UserID = &id
		}
		entries = append(entries, e)
	}
	return entries, total, rows.Err()
}

func randomHex(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	return hex.EncodeToString(b)
}
