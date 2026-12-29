package auth

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"strings"
	"time"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"
)

const (
	SessionCookieName = "substrum_session"
	StateCookieName   = "substrum_oauth_state"
	DefaultSessionTTL = 14 * 24 * time.Hour
	StateCookieTTL    = 10 * time.Minute
	googleUserInfoURL = "https://openidconnect.googleapis.com/v1/userinfo"
)

// GoogleUserInfo holds the OIDC userinfo fields fetched from Google.
type GoogleUserInfo struct {
	Sub           string `json:"sub"`
	Email         string `json:"email"`
	EmailVerified bool   `json:"email_verified"`
	Name          string `json:"name"`
}

// Config configures Google OAuth 2.0 and session cookie behavior.
type Config struct {
	GoogleClientID     string
	GoogleClientSecret string
	AppBaseURL         string
	DevAuthBypass      bool
	SessionTTL         time.Duration
}

// ConfigFromEnv builds an auth Config from standard environment variables.
func ConfigFromEnv(port string) Config {
	if port == "" {
		port = "8080"
	}
	baseURL := strings.TrimRight(strings.TrimSpace(os.Getenv("APP_BASE_URL")), "/")
	if baseURL == "" {
		baseURL = "http://localhost:" + port
	}
	return Config{
		GoogleClientID:     strings.TrimSpace(os.Getenv("GOOGLE_CLIENT_ID")),
		GoogleClientSecret: strings.TrimSpace(os.Getenv("GOOGLE_CLIENT_SECRET")),
		AppBaseURL:         baseURL,
		DevAuthBypass:      parseBoolEnv(os.Getenv("DEV_AUTH_BYPASS")),
		SessionTTL:         DefaultSessionTTL,
	}
}

func parseBoolEnv(raw string) bool {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}

// SecureCookies returns true when APP_BASE_URL uses HTTPS.
func (c Config) SecureCookies() bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(c.AppBaseURL)), "https://")
}

// IsGoogleConfigured returns true when both Google OAuth credentials are present.
func (c Config) IsGoogleConfigured() bool {
	return c.GoogleClientID != "" && c.GoogleClientSecret != ""
}

// RedirectURL returns the Google OAuth callback URL derived from APP_BASE_URL.
func (c Config) RedirectURL() string {
	return strings.TrimRight(strings.TrimSpace(c.AppBaseURL), "/") + "/auth/google/callback"
}

// Service implements OAuth handlers, session cookies, and request authentication middleware.
type Service struct {
	cfg             Config
	store           Store
	oauthCfg        *oauth2.Config
	exchangeAndInfo func(ctx context.Context, code string) (GoogleUserInfo, error)
	renderLogin     func(w http.ResponseWriter, r *http.Request, errMsg string, googleConfigured bool)
}

// NewService creates a new auth Service.
func NewService(
	cfg Config,
	store Store,
	renderLogin func(w http.ResponseWriter, r *http.Request, errMsg string, googleConfigured bool),
) *Service {
	if cfg.SessionTTL <= 0 {
		cfg.SessionTTL = DefaultSessionTTL
	}
	oauthCfg := &oauth2.Config{
		ClientID:     cfg.GoogleClientID,
		ClientSecret: cfg.GoogleClientSecret,
		RedirectURL:  cfg.RedirectURL(),
		Scopes:       []string{"openid", "email", "profile"},
		Endpoint:     google.Endpoint,
	}
	svc := &Service{
		cfg:         cfg,
		store:       store,
		oauthCfg:    oauthCfg,
		renderLogin: renderLogin,
	}
	svc.exchangeAndInfo = svc.defaultExchangeAndInfo
	return svc
}

// RegisterRoutes mounts /login, /auth/google/login, /auth/google/callback, /logout, and /healthz.
func (s *Service) RegisterRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	})
	mux.HandleFunc("GET /login", s.HandleLoginPage)
	mux.HandleFunc("GET /auth/google/login", s.HandleGoogleLogin)
	mux.HandleFunc("GET /auth/google/callback", s.HandleGoogleCallback)
	mux.HandleFunc("POST /logout", s.HandleLogout)
}

// HandleLoginPage renders the Swedish Google OAuth login page.
func (s *Service) HandleLoginPage(w http.ResponseWriter, r *http.Request) {
	if u, ok := s.resolveRequestUser(r); ok && u != nil {
		http.Redirect(w, r, u.DefaultHomePath(), http.StatusSeeOther)
		return
	}
	errMsg := errorCodeToSwedish(r.URL.Query().Get("err"))
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if s.renderLogin != nil {
		s.renderLogin(w, r, errMsg, s.cfg.IsGoogleConfigured())
		return
	}
	_, _ = w.Write([]byte("Logga in"))
}

// HandleGoogleLogin sets a short-lived CSRF state cookie and redirects to Google OAuth.
func (s *Service) HandleGoogleLogin(w http.ResponseWriter, r *http.Request) {
	if !s.cfg.IsGoogleConfigured() {
		http.Redirect(w, r, "/login?err=unconfigured", http.StatusSeeOther)
		return
	}
	state, err := GenerateRandomToken()
	if err != nil {
		log.Printf("auth: generate oauth state: %v", err)
		http.Redirect(w, r, "/login?err=exchange", http.StatusSeeOther)
		return
	}

	http.SetCookie(w, s.newCookie(StateCookieName, state, time.Now().UTC().Add(StateCookieTTL), int(StateCookieTTL.Seconds())))

	url := s.oauthCfg.AuthCodeURL(state, oauth2.SetAuthURLParam("prompt", "select_account"))
	http.Redirect(w, r, url, http.StatusFound)
}

// HandleGoogleCallback validates CSRF state, exchanges the auth code, authorizes staff, and creates a Postgres session.
func (s *Service) HandleGoogleCallback(w http.ResponseWriter, r *http.Request) {
	// Always expire the single-use CSRF state cookie.
	defer s.clearCookie(w, StateCookieName)

	if errParam := strings.TrimSpace(r.URL.Query().Get("error")); errParam != "" {
		http.Redirect(w, r, "/login?err=cancelled", http.StatusSeeOther)
		return
	}

	stateCookie, err := r.Cookie(StateCookieName)
	queryState := strings.TrimSpace(r.URL.Query().Get("state"))
	if err != nil || stateCookie.Value == "" || queryState == "" ||
		subtle.ConstantTimeCompare([]byte(stateCookie.Value), []byte(queryState)) != 1 {
		http.Redirect(w, r, "/login?err=state", http.StatusSeeOther)
		return
	}

	code := strings.TrimSpace(r.URL.Query().Get("code"))
	if code == "" {
		http.Redirect(w, r, "/login?err=exchange", http.StatusSeeOther)
		return
	}

	info, err := s.exchangeAndInfo(r.Context(), code)
	if err != nil {
		log.Printf("auth: google callback exchange/userinfo: %v", err)
		http.Redirect(w, r, "/login?err=exchange", http.StatusSeeOther)
		return
	}
	if strings.TrimSpace(info.Email) == "" || !info.EmailVerified {
		http.Redirect(w, r, "/login?err=unverified", http.StatusSeeOther)
		return
	}

	user, err := s.store.AuthorizeGoogleUser(r.Context(), info.Email, info.Sub)
	if errors.Is(err, ErrUnauthorizedEmail) {
		log.Printf("auth: rejected unauthorized login attempt for %q", info.Email)
		http.Redirect(w, r, "/login?err=unauthorized", http.StatusSeeOther)
		return
	}
	if err != nil {
		log.Printf("auth: authorize staff for %q: %v", info.Email, err)
		http.Redirect(w, r, "/login?err=exchange", http.StatusSeeOther)
		return
	}

	token, expiresAt, err := s.store.CreateSession(r.Context(), user.ID, s.cfg.SessionTTL)
	if err != nil {
		log.Printf("auth: create session for staff %d: %v", user.ID, err)
		http.Redirect(w, r, "/login?err=exchange", http.StatusSeeOther)
		return
	}

	http.SetCookie(w, s.newCookie(SessionCookieName, token, expiresAt, int(s.cfg.SessionTTL.Seconds())))

	http.Redirect(w, r, user.DefaultHomePath(), http.StatusSeeOther)
}

// HandleLogout deletes the session from PostgreSQL, clears the session cookie, and redirects to /login.
func (s *Service) HandleLogout(w http.ResponseWriter, r *http.Request) {
	if cookie, err := r.Cookie(SessionCookieName); err == nil && cookie.Value != "" {
		if err := s.store.DeleteSession(r.Context(), cookie.Value); err != nil {
			log.Printf("auth: delete session on logout: %v", err)
		}
	}
	s.clearCookie(w, SessionCookieName)

	if r.Header.Get("HX-Request") == "true" {
		w.Header().Set("HX-Redirect", "/login")
		w.WriteHeader(http.StatusNoContent)
		return
	}
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}

// RequireAuth protects application routes and SSE endpoints with session-backed authentication.
func (s *Service) RequireAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isPublicPath(r.URL.Path) {
			next.ServeHTTP(w, r)
			return
		}

		// Public read-only routes (e.g. GET /veckoprogram) are accessible to all users and screens,
		// while still attaching the authenticated user to context when a valid session exists.
		if isOptionalAuthPublicRead(r) {
			if user, ok := s.resolveRequestUser(r); ok && user != nil {
				next.ServeHTTP(w, r.WithContext(WithUser(r.Context(), user)))
				return
			}
			next.ServeHTTP(w, r)
			return
		}

		user, ok := s.resolveRequestUser(r)
		if !ok || user == nil {
			if _, err := r.Cookie(SessionCookieName); err == nil {
				s.clearCookie(w, SessionCookieName)
			}
			if r.Header.Get("HX-Request") == "true" {
				w.Header().Set("HX-Redirect", "/login")
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			if strings.Contains(r.Header.Get("Accept"), "text/event-stream") {
				http.Error(w, "Ej inloggad", http.StatusUnauthorized)
				return
			}
			http.Redirect(w, r, "/login", http.StatusSeeOther)
			return
		}

		// Strict route isolation for warehouse users and /lager/fullgods routes.
		if user.IsWarehouse() {
			if !isWarehouseAllowedPath(r.URL.Path) {
				if r.Method == http.MethodGet && r.URL.Path == "/" {
					http.Redirect(w, r, "/lager/fullgods", http.StatusSeeOther)
					return
				}
				http.Error(w, "Åtkomst nekad — kontot har endast behörighet till Fullgods lager.", http.StatusForbidden)
				return
			}
		} else if isWarehouseAllowedPath(r.URL.Path) && !user.CanAccessWarehouse() {
			http.Error(w, "Åtkomst nekad — endast lager och administratör har behörighet till Fullgods lager.", http.StatusForbidden)
			return
		}

		next.ServeHTTP(w, r.WithContext(WithUser(r.Context(), user)))
	})
}

// RequireAdmin restricts a handler to authenticated admin users, returning 403 Forbidden for all others.
func RequireAdmin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, ok := UserFromContext(r.Context())
		if !ok || !u.IsAdminUser() {
			http.Error(w, "Åtkomst nekad — endast administratör.", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Service) resolveRequestUser(r *http.Request) (*User, bool) {
	if cookie, err := r.Cookie(SessionCookieName); err == nil && cookie.Value != "" {
		u, err := s.store.GetSessionUser(r.Context(), cookie.Value)
		if err == nil && u != nil {
			return u, true
		}
		if err != nil && !errors.Is(err, ErrSessionNotFound) {
			log.Printf("auth: session lookup error: %v", err)
		}
	}

	if s.cfg.DevAuthBypass {
		u, err := s.store.DefaultDevUser(r.Context())
		if err == nil && u != nil {
			return u, true
		}
		if err != nil {
			log.Printf("auth: dev bypass default user error: %v", err)
		}
	}
	return nil, false
}

func (s *Service) defaultExchangeAndInfo(ctx context.Context, code string) (GoogleUserInfo, error) {
	oauthCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	oauthCtx = context.WithValue(oauthCtx, oauth2.HTTPClient, &http.Client{Timeout: 10 * time.Second})

	token, err := s.oauthCfg.Exchange(oauthCtx, code)
	if err != nil {
		return GoogleUserInfo{}, fmt.Errorf("oauth2 code exchange: %w", err)
	}
	client := s.oauthCfg.Client(oauthCtx, token)
	client.Timeout = 10 * time.Second

	req, err := http.NewRequestWithContext(oauthCtx, http.MethodGet, googleUserInfoURL, nil)
	if err != nil {
		return GoogleUserInfo{}, fmt.Errorf("build userinfo request: %w", err)
	}
	resp, err := client.Do(req)
	if err != nil {
		return GoogleUserInfo{}, fmt.Errorf("fetch google userinfo: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return GoogleUserInfo{}, fmt.Errorf("google userinfo status %d", resp.StatusCode)
	}
	var info GoogleUserInfo
	if err := json.NewDecoder(resp.Body).Decode(&info); err != nil {
		return GoogleUserInfo{}, fmt.Errorf("decode google userinfo: %w", err)
	}
	return info, nil
}

func (s *Service) newCookie(name, value string, expires time.Time, maxAge int) *http.Cookie {
	return &http.Cookie{
		Name:     name,
		Value:    value,
		Path:     "/",
		HttpOnly: true,
		Secure:   s.cfg.SecureCookies(),
		SameSite: http.SameSiteLaxMode,
		MaxAge:   maxAge,
		Expires:  expires,
	}
}

func (s *Service) clearCookie(w http.ResponseWriter, name string) {
	http.SetCookie(w, s.newCookie(name, "", time.Unix(0, 0).UTC(), -1))
}

func isPublicPath(path string) bool {
	switch path {
	case "/login", "/auth/google/login", "/auth/google/callback", "/logout", "/manifest.json", "/sw.js", "/healthz", "/api/ingest":
		return true
	}
	return strings.HasPrefix(path, "/static/")
}

func isOptionalAuthPublicRead(r *http.Request) bool {
	return r.Method == http.MethodGet && (r.URL.Path == "/veckoprogram" || r.URL.Path == "/documents/veckoprogram")
}

func isWarehouseAllowedPath(path string) bool {
	return path == "/lager/fullgods" || strings.HasPrefix(path, "/lager/fullgods/")
}

func errorCodeToSwedish(code string) string {
	switch strings.TrimSpace(code) {
	case "":
		return ""
	case "unauthorized":
		return "Kontot saknar behörighet i Substrum. Be en administratör lägga till din e-postadress i personalregistret."
	case "state":
		return "Inloggningen kunde inte verifieras (ogiltig eller utgången state-kontroll). Försök igen."
	case "cancelled":
		return "Inloggningen med Google avbröts."
	case "unverified":
		return "Din Google-e-postadress är inte verifierad."
	case "unconfigured":
		return "Google-inloggning är inte konfigurerad ännu (GOOGLE_CLIENT_ID och GOOGLE_CLIENT_SECRET saknas)."
	default:
		return "Inloggningen misslyckades. Försök igen."
	}
}
