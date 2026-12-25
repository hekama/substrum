package auth

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

var (
	// ErrUnauthorizedEmail is returned when a Google account does not match any active staff row.
	ErrUnauthorizedEmail = errors.New("account not authorized in staff")
	// ErrSessionNotFound is returned when a session token is missing, expired, or belongs to an inactive user.
	ErrSessionNotFound = errors.New("session not found or expired")
)

// Store abstracts PostgreSQL session and staff-authorization queries.
type Store interface {
	CreateSession(ctx context.Context, staffID int64, ttl time.Duration) (token string, expiresAt time.Time, err error)
	GetSessionUser(ctx context.Context, token string) (*User, error)
	DeleteSession(ctx context.Context, token string) error
	AuthorizeGoogleUser(ctx context.Context, email, googleSub string) (*User, error)
	DefaultDevUser(ctx context.Context) (*User, error)
}

// PostgresStore implements Store backed by PostgreSQL tables `sessions` and `staff`.
type PostgresStore struct {
	pool *pgxpool.Pool
}

// NewPostgresStore creates a PostgreSQL-backed auth store.
func NewPostgresStore(pool *pgxpool.Pool) *PostgresStore {
	return &PostgresStore{pool: pool}
}

// GenerateRandomToken generates a 256-bit cryptographically random URL-safe token.
func GenerateRandomToken() (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("generate random token: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

func (s *PostgresStore) CreateSession(ctx context.Context, staffID int64, ttl time.Duration) (string, time.Time, error) {
	if staffID <= 0 {
		return "", time.Time{}, errors.New("invalid staff_id for session")
	}
	if ttl <= 0 {
		ttl = DefaultSessionTTL
	}
	token, err := GenerateRandomToken()
	if err != nil {
		return "", time.Time{}, err
	}
	expiresAt := time.Now().UTC().Add(ttl)

	_, err = s.pool.Exec(
		ctx,
		`INSERT INTO sessions (id, staff_id, expires_at) VALUES ($1, $2, $3)`,
		token,
		staffID,
		expiresAt,
	)
	if err != nil {
		return "", time.Time{}, fmt.Errorf("insert session: %w", err)
	}

	// Best-effort cleanup of expired sessions for this user.
	_, _ = s.pool.Exec(ctx, `DELETE FROM sessions WHERE staff_id = $1 AND expires_at <= NOW()`, staffID)

	return token, expiresAt, nil
}

func (s *PostgresStore) GetSessionUser(ctx context.Context, token string) (*User, error) {
	token = strings.TrimSpace(token)
	if token == "" {
		return nil, ErrSessionNotFound
	}

	var u User
	err := s.pool.QueryRow(
		ctx,
		`SELECT st.id, st.name, COALESCE(st.email, ''), COALESCE(st.app_role, 'op1'), st.is_admin, COALESCE(st.google_sub, '')
		 FROM sessions s
		 JOIN staff st ON st.id = s.staff_id
		 WHERE s.id = $1
		   AND s.expires_at > NOW()
		   AND st.active = TRUE`,
		token,
	).Scan(&u.ID, &u.Name, &u.Email, &u.Role, &u.IsAdmin, &u.GoogleSub)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrSessionNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("lookup session user: %w", err)
	}
	return &u, nil
}

func (s *PostgresStore) DeleteSession(ctx context.Context, token string) error {
	token = strings.TrimSpace(token)
	if token == "" {
		return nil
	}
	if _, err := s.pool.Exec(ctx, `DELETE FROM sessions WHERE id = $1`, token); err != nil {
		return fmt.Errorf("delete session: %w", err)
	}
	return nil
}

func (s *PostgresStore) AuthorizeGoogleUser(ctx context.Context, email, googleSub string) (*User, error) {
	normEmail := strings.ToLower(strings.TrimSpace(email))
	normSub := strings.TrimSpace(googleSub)
	if normEmail == "" && normSub == "" {
		return nil, ErrUnauthorizedEmail
	}

	var u User
	err := s.pool.QueryRow(
		ctx,
		`SELECT id, name, COALESCE(email, ''), COALESCE(app_role, 'op1'), is_admin, COALESCE(google_sub, '')
		 FROM staff
		 WHERE active = TRUE
		   AND (
		     ($1 <> '' AND google_sub = $1)
		     OR ($2 <> '' AND LOWER(TRIM(email)) = $2)
		   )
		 ORDER BY (google_sub = $1) DESC, id ASC
		 LIMIT 1`,
		normSub,
		normEmail,
	).Scan(&u.ID, &u.Name, &u.Email, &u.Role, &u.IsAdmin, &u.GoogleSub)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrUnauthorizedEmail
	}
	if err != nil {
		return nil, fmt.Errorf("authorize google user: %w", err)
	}

	// Store google_sub on first login if not already recorded.
	if normSub != "" && u.GoogleSub == "" {
		if _, err := s.pool.Exec(
			ctx,
			`UPDATE staff SET google_sub = $1 WHERE id = $2 AND (google_sub IS NULL OR google_sub = '')`,
			normSub,
			u.ID,
		); err != nil {
			return nil, fmt.Errorf("save google_sub for staff %d: %w", u.ID, err)
		}
		u.GoogleSub = normSub
	}

	return &u, nil
}

func (s *PostgresStore) DefaultDevUser(ctx context.Context) (*User, error) {
	var u User
	err := s.pool.QueryRow(
		ctx,
		`SELECT id, name, COALESCE(email, ''), COALESCE(app_role, 'admin'), is_admin, COALESCE(google_sub, '')
		 FROM staff
		 WHERE active = TRUE
		 ORDER BY is_admin DESC, (app_role = 'admin') DESC, id ASC
		 LIMIT 1`,
	).Scan(&u.ID, &u.Name, &u.Email, &u.Role, &u.IsAdmin, &u.GoogleSub)
	if errors.Is(err, pgx.ErrNoRows) {
		return &User{
			ID:        0,
			Name:      "Utvecklare",
			Email:     "dev@localhost",
			Role:      "admin",
			IsAdmin:   true,
			IsDevMock: true,
		}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("query default dev user: %w", err)
	}
	u.IsDevMock = true
	return &u, nil
}
