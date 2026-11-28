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

type Store struct {
	db *sql.DB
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
		INSERT INTO users (username, password_hash) VALUES ($1, $2)
		ON CONFLICT (username) DO UPDATE SET password_hash = EXCLUDED.password_hash
	`, username, string(hash))
	return err
}

func (s *Store) Login(username, password string) (string, error) {
	var id int
	var hash string
	err := s.db.QueryRow(`SELECT id, password_hash FROM users WHERE username=$1`, username).Scan(&id, &hash)
	if err == sql.ErrNoRows {
		return "", ErrInvalidCredentials
	}
	if err != nil {
		return "", err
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

func (s *Store) Logout(token string) {
	s.db.Exec(`DELETE FROM sessions WHERE token=$1`, token)
}

func (s *Store) CleanExpired() {
	s.db.Exec(`DELETE FROM sessions WHERE expires_at < NOW()`)
}

func randomHex(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	return hex.EncodeToString(b)
}
