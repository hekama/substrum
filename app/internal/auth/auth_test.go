package auth

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

type memoryStore struct {
	staffByEmail map[string]*User
	sessions     map[string]*User
	deleted      []string
}

func newMemoryStore() *memoryStore {
	return &memoryStore{
		staffByEmail: map[string]*User{},
		sessions:     map[string]*User{},
	}
}

func (m *memoryStore) CreateSession(_ context.Context, staffID int64, ttl time.Duration) (string, time.Time, error) {
	for _, u := range m.staffByEmail {
		if u.ID == staffID {
			tok, err := GenerateRandomToken()
			if err != nil {
				return "", time.Time{}, err
			}
			m.sessions[tok] = u
			return tok, time.Now().UTC().Add(ttl), nil
		}
	}
	return "", time.Time{}, errors.New("staff not found")
}

func (m *memoryStore) GetSessionUser(_ context.Context, token string) (*User, error) {
	u, ok := m.sessions[token]
	if !ok {
		return nil, ErrSessionNotFound
	}
	return u, nil
}

func (m *memoryStore) DeleteSession(_ context.Context, token string) error {
	delete(m.sessions, token)
	m.deleted = append(m.deleted, token)
	return nil
}

func (m *memoryStore) AuthorizeGoogleUser(_ context.Context, email, googleSub string) (*User, error) {
	u, ok := m.staffByEmail[strings.ToLower(strings.TrimSpace(email))]
	if !ok {
		return nil, ErrUnauthorizedEmail
	}
	if u.GoogleSub == "" {
		u.GoogleSub = googleSub
	}
	return u, nil
}

func (m *memoryStore) DefaultDevUser(_ context.Context) (*User, error) {
	return &User{ID: 1, Name: "Dev Admin", Email: "dev@example.com", Role: "admin", IsAdmin: true, IsDevMock: true}, nil
}

func TestRequireAuthMiddleware(t *testing.T) {
	store := newMemoryStore()
	admin := &User{ID: 72, Name: "Henrik Ingo", Email: "henrik@13protein.com", Role: "admin", IsAdmin: true}
	store.staffByEmail[admin.Email] = admin
	validToken, _, _ := store.CreateSession(context.Background(), admin.ID, time.Hour)

	svc := NewService(Config{
		GoogleClientID:     "cid",
		GoogleClientSecret: "csecret",
		AppBaseURL:         "https://substrum.run.app",
		DevAuthBypass:      false,
	}, store, nil)

	var gotUser *User
	protected := svc.RequireAuth(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, _ := UserFromContext(r.Context())
		gotUser = u
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("secret"))
	}))

	t.Run("unauthenticated standard request redirects to /login", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/batches", nil)
		rec := httptest.NewRecorder()
		protected.ServeHTTP(rec, req)

		if rec.Code != http.StatusSeeOther {
			t.Fatalf("status = %d, want 303", rec.Code)
		}
		if loc := rec.Header().Get("Location"); loc != "/login" {
			t.Fatalf("Location = %q, want /login", loc)
		}
	})

	t.Run("unauthenticated HTMX request returns HX-Redirect /login", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/batches/queue", nil)
		req.Header.Set("HX-Request", "true")
		rec := httptest.NewRecorder()
		protected.ServeHTTP(rec, req)

		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("status = %d, want 401", rec.Code)
		}
		if hx := rec.Header().Get("HX-Redirect"); hx != "/login" {
			t.Fatalf("HX-Redirect = %q, want /login", hx)
		}
	})

	t.Run("unauthenticated SSE request returns 401", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/planning/events", nil)
		req.Header.Set("Accept", "text/event-stream")
		rec := httptest.NewRecorder()
		protected.ServeHTTP(rec, req)

		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("status = %d, want 401", rec.Code)
		}
	})

	t.Run("public paths pass through without session", func(t *testing.T) {
		for _, p := range []string{"/login", "/auth/google/login", "/static/js/components.js", "/manifest.json", "/sw.js", "/healthz"} {
			req := httptest.NewRequest(http.MethodGet, p, nil)
			rec := httptest.NewRecorder()
			protected.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Errorf("public path %s returned %d, want 200", p, rec.Code)
			}
		}
	})

	t.Run("valid session loads staff user into context", func(t *testing.T) {
		gotUser = nil
		req := httptest.NewRequest(http.MethodGet, "/batches", nil)
		req.AddCookie(&http.Cookie{Name: SessionCookieName, Value: validToken})
		rec := httptest.NewRecorder()
		protected.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", rec.Code)
		}
		if gotUser == nil || gotUser.ID != 72 || gotUser.Email != "henrik@13protein.com" {
			t.Fatalf("context user = %+v, want Henrik Ingo", gotUser)
		}
	})

	t.Run("DEV_AUTH_BYPASS allows unauthenticated local dev access", func(t *testing.T) {
		devSvc := NewService(Config{
			AppBaseURL:    "http://localhost:8080",
			DevAuthBypass: true,
		}, store, nil)
		var devUser *User
		devHandler := devSvc.RequireAuth(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			devUser, _ = UserFromContext(r.Context())
			w.WriteHeader(http.StatusOK)
		}))

		req := httptest.NewRequest(http.MethodGet, "/batches", nil)
		rec := httptest.NewRecorder()
		devHandler.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", rec.Code)
		}
		if devUser == nil || !devUser.IsDevMock {
			t.Fatalf("expected dev mock user in context, got %+v", devUser)
		}
	})

	t.Run("warehouse user strictly isolated to /lager/fullgods", func(t *testing.T) {
		wh := &User{ID: 88, Name: "Truckförare", Email: "lager@13protein.com", Role: "warehouse", IsAdmin: false}
		store.staffByEmail[wh.Email] = wh
		whToken, _, _ := store.CreateSession(context.Background(), wh.ID, time.Hour)

		// Allowed: /lager/fullgods and subpaths
		for _, allowed := range []string{"/lager/fullgods", "/lager/fullgods/scan", "/lager/fullgods/lookup", "/lager/fullgods/save"} {
			req := httptest.NewRequest(http.MethodGet, allowed, nil)
			req.AddCookie(&http.Cookie{Name: SessionCookieName, Value: whToken})
			rec := httptest.NewRecorder()
			protected.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Errorf("warehouse access to %s = %d, want 200", allowed, rec.Code)
			}
		}

		// Root "/" redirects warehouse user to /lager/fullgods
		rootReq := httptest.NewRequest(http.MethodGet, "/", nil)
		rootReq.AddCookie(&http.Cookie{Name: SessionCookieName, Value: whToken})
		rootRec := httptest.NewRecorder()
		protected.ServeHTTP(rootRec, rootReq)
		if rootRec.Code != http.StatusSeeOther || rootRec.Header().Get("Location") != "/lager/fullgods" {
			t.Fatalf("warehouse / = %d loc=%q, want 303 /lager/fullgods", rootRec.Code, rootRec.Header().Get("Location"))
		}

		// Forbidden on all production, document, and admin routes
		for _, denied := range []string{"/batches", "/articles", "/planning", "/staff", "/documents/tapprapport/10", "/events", "/live-test"} {
			req := httptest.NewRequest(http.MethodGet, denied, nil)
			req.AddCookie(&http.Cookie{Name: SessionCookieName, Value: whToken})
			rec := httptest.NewRecorder()
			protected.ServeHTTP(rec, req)
			if rec.Code != http.StatusForbidden {
				t.Errorf("warehouse access to %s = %d, want 403", denied, rec.Code)
			}
		}

		// Admin can access /lager/fullgods for testing
		adminReq := httptest.NewRequest(http.MethodGet, "/lager/fullgods", nil)
		adminReq.AddCookie(&http.Cookie{Name: SessionCookieName, Value: validToken})
		adminRec := httptest.NewRecorder()
		protected.ServeHTTP(adminRec, adminReq)
		if adminRec.Code != http.StatusOK {
			t.Errorf("admin access to /lager/fullgods = %d, want 200", adminRec.Code)
		}

		// Non-warehouse operator (op1) cannot access /lager/fullgods
		op := &User{ID: 89, Name: "Operatör", Email: "op1@13protein.com", Role: "op1", IsAdmin: false}
		store.staffByEmail[op.Email] = op
		opToken, _, _ := store.CreateSession(context.Background(), op.ID, time.Hour)
		opReq := httptest.NewRequest(http.MethodGet, "/lager/fullgods", nil)
		opReq.AddCookie(&http.Cookie{Name: SessionCookieName, Value: opToken})
		opRec := httptest.NewRecorder()
		protected.ServeHTTP(opRec, opReq)
		if opRec.Code != http.StatusForbidden {
			t.Errorf("op1 access to /lager/fullgods = %d, want 403", opRec.Code)
		}
	})

	t.Run("GET /veckoprogram is publicly readable while mutations require auth", func(t *testing.T) {
		// Unauthenticated GET /veckoprogram and /documents/veckoprogram succeed with no user in context
		for _, p := range []string{"/veckoprogram?week=2026-W53", "/documents/veckoprogram?week=2026-W53&line=B02"} {
			gotUser = nil
			req := httptest.NewRequest(http.MethodGet, p, nil)
			rec := httptest.NewRecorder()
			protected.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("unauthenticated GET %s = %d, want 200", p, rec.Code)
			}
			if gotUser != nil {
				t.Fatalf("expected nil user for unauthenticated GET %s, got %+v", p, gotUser)
			}
		}

		// Authenticated admin GET /veckoprogram attaches admin user to context
		gotUser = nil
		adminReq := httptest.NewRequest(http.MethodGet, "/veckoprogram", nil)
		adminReq.AddCookie(&http.Cookie{Name: SessionCookieName, Value: validToken})
		adminRec := httptest.NewRecorder()
		protected.ServeHTTP(adminRec, adminReq)
		if adminRec.Code != http.StatusOK {
			t.Fatalf("admin GET /veckoprogram = %d, want 200", adminRec.Code)
		}
		if gotUser == nil || !gotUser.IsAdminUser() {
			t.Fatalf("expected admin user in context on GET /veckoprogram, got %+v", gotUser)
		}

		// Warehouse user can also read GET /veckoprogram
		wh := &User{ID: 91, Name: "Lagerläsare", Email: "lager2@13protein.com", Role: "warehouse", IsAdmin: false}
		store.staffByEmail[wh.Email] = wh
		whToken, _, _ := store.CreateSession(context.Background(), wh.ID, time.Hour)
		gotUser = nil
		whReq := httptest.NewRequest(http.MethodGet, "/veckoprogram", nil)
		whReq.AddCookie(&http.Cookie{Name: SessionCookieName, Value: whToken})
		whRec := httptest.NewRecorder()
		protected.ServeHTTP(whRec, whReq)
		if whRec.Code != http.StatusOK {
			t.Fatalf("warehouse GET /veckoprogram = %d, want 200", whRec.Code)
		}
		if gotUser == nil || !gotUser.IsWarehouse() {
			t.Fatalf("expected warehouse user in context on GET /veckoprogram, got %+v", gotUser)
		}

		// Unauthenticated POST /veckoprogram/settings is blocked
		postReq := httptest.NewRequest(http.MethodPost, "/veckoprogram/settings", nil)
		postReq.Header.Set("HX-Request", "true")
		postRec := httptest.NewRecorder()
		protected.ServeHTTP(postRec, postReq)
		if postRec.Code != http.StatusUnauthorized {
			t.Fatalf("unauthenticated HTMX POST /veckoprogram/settings = %d, want 401", postRec.Code)
		}

		// Warehouse POST /veckoprogram/settings is forbidden
		whPost := httptest.NewRequest(http.MethodPost, "/veckoprogram/settings", nil)
		whPost.AddCookie(&http.Cookie{Name: SessionCookieName, Value: whToken})
		whPostRec := httptest.NewRecorder()
		protected.ServeHTTP(whPostRec, whPost)
		if whPostRec.Code != http.StatusForbidden {
			t.Fatalf("warehouse POST /veckoprogram/settings = %d, want 403", whPostRec.Code)
		}
	})
}

func TestGoogleOAuthFlowAndLogout(t *testing.T) {
	store := newMemoryStore()
	store.staffByEmail["henrik@13protein.com"] = &User{
		ID:      72,
		Name:    "Henrik Ingo",
		Email:   "henrik@13protein.com",
		Role:    "admin",
		IsAdmin: true,
	}

	svc := NewService(Config{
		GoogleClientID:     "test-client-id",
		GoogleClientSecret: "test-client-secret",
		AppBaseURL:         "https://substrum-123.run.app",
		DevAuthBypass:      false,
	}, store, nil)

	mux := http.NewServeMux()
	svc.RegisterRoutes(mux)

	// 1. Start OAuth login -> state cookie + Google redirect URL
	req := httptest.NewRequest(http.MethodGet, "/auth/google/login", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusFound {
		t.Fatalf("login redirect status = %d, want 302", rec.Code)
	}
	loc, err := url.Parse(rec.Header().Get("Location"))
	if err != nil {
		t.Fatalf("parse redirect URL: %v", err)
	}
	if !strings.Contains(loc.Host, "accounts.google.com") {
		t.Fatalf("unexpected OAuth host: %s", loc.Host)
	}
	if got := loc.Query().Get("redirect_uri"); got != "https://substrum-123.run.app/auth/google/callback" {
		t.Fatalf("redirect_uri = %q", got)
	}
	var stateCookie *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == StateCookieName {
			stateCookie = c
		}
	}
	if stateCookie == nil || !stateCookie.HttpOnly || !stateCookie.Secure {
		t.Fatalf("expected HttpOnly+Secure state cookie, got %+v", stateCookie)
	}

	// 2. Callback with invalid state -> rejected
	badReq := httptest.NewRequest(http.MethodGet, "/auth/google/callback?state=wrong&code=abc", nil)
	badReq.AddCookie(stateCookie)
	badRec := httptest.NewRecorder()
	mux.ServeHTTP(badRec, badReq)
	if badRec.Code != http.StatusSeeOther || badRec.Header().Get("Location") != "/login?err=state" {
		t.Fatalf("bad state response = %d %q", badRec.Code, badRec.Header().Get("Location"))
	}

	// 3. Callback with unauthorized email -> rejected cleanly
	svc.exchangeAndInfo = func(_ context.Context, _ string) (GoogleUserInfo, error) {
		return GoogleUserInfo{
			Sub:           "google-sub-unauth",
			Email:         "intruder@example.com",
			EmailVerified: true,
			Name:          "Intruder",
		}, nil
	}
	unauthReq := httptest.NewRequest(http.MethodGet, "/auth/google/callback?state="+url.QueryEscape(stateCookie.Value)+"&code=abc", nil)
	unauthReq.AddCookie(stateCookie)
	unauthRec := httptest.NewRecorder()
	mux.ServeHTTP(unauthRec, unauthReq)
	if unauthRec.Code != http.StatusSeeOther || unauthRec.Header().Get("Location") != "/login?err=unauthorized" {
		t.Fatalf("unauthorized email response = %d %q", unauthRec.Code, unauthRec.Header().Get("Location"))
	}
	for _, c := range unauthRec.Result().Cookies() {
		if c.Name == SessionCookieName && c.Value != "" {
			t.Fatalf("session cookie must not be set for unauthorized email")
		}
	}

	// 4. Callback with authorized email -> creates session + sets Secure HttpOnly Lax cookie
	svc.exchangeAndInfo = func(_ context.Context, _ string) (GoogleUserInfo, error) {
		return GoogleUserInfo{
			Sub:           "google-sub-henrik",
			Email:         "Henrik@13protein.com",
			EmailVerified: true,
			Name:          "Henrik Ingo",
		}, nil
	}
	okReq := httptest.NewRequest(http.MethodGet, "/auth/google/callback?state="+url.QueryEscape(stateCookie.Value)+"&code=valid-code", nil)
	okReq.AddCookie(stateCookie)
	okRec := httptest.NewRecorder()
	mux.ServeHTTP(okRec, okReq)
	if okRec.Code != http.StatusSeeOther || okRec.Header().Get("Location") != "/" {
		t.Fatalf("authorized callback = %d %q", okRec.Code, okRec.Header().Get("Location"))
	}

	// 4b. Callback with warehouse user -> redirects straight to /lager/fullgods
	store.staffByEmail["lager@13protein.com"] = &User{
		ID:      90,
		Name:    "Truckförare",
		Email:   "lager@13protein.com",
		Role:    "warehouse",
		IsAdmin: false,
	}
	svc.exchangeAndInfo = func(_ context.Context, _ string) (GoogleUserInfo, error) {
		return GoogleUserInfo{
			Sub:           "google-sub-lager",
			Email:         "lager@13protein.com",
			EmailVerified: true,
			Name:          "Truckförare",
		}, nil
	}
	whReq := httptest.NewRequest(http.MethodGet, "/auth/google/callback?state="+url.QueryEscape(stateCookie.Value)+"&code=wh-code", nil)
	whReq.AddCookie(stateCookie)
	whRec := httptest.NewRecorder()
	mux.ServeHTTP(whRec, whReq)
	if whRec.Code != http.StatusSeeOther || whRec.Header().Get("Location") != "/lager/fullgods" {
		t.Fatalf("warehouse callback = %d %q, want 303 /lager/fullgods", whRec.Code, whRec.Header().Get("Location"))
	}
	var sessionCookie *http.Cookie
	for _, c := range okRec.Result().Cookies() {
		if c.Name == SessionCookieName {
			sessionCookie = c
		}
	}
	if sessionCookie == nil || sessionCookie.Value == "" || !sessionCookie.HttpOnly || !sessionCookie.Secure || sessionCookie.SameSite != http.SameSiteLaxMode {
		t.Fatalf("unexpected session cookie: %+v", sessionCookie)
	}
	if store.staffByEmail["henrik@13protein.com"].GoogleSub != "google-sub-henrik" {
		t.Fatalf("google_sub not saved on first login")
	}

	// 5. POST /logout deletes session and clears cookie
	logoutReq := httptest.NewRequest(http.MethodPost, "/logout", nil)
	logoutReq.AddCookie(sessionCookie)
	logoutRec := httptest.NewRecorder()
	mux.ServeHTTP(logoutRec, logoutReq)
	if logoutRec.Code != http.StatusSeeOther || logoutRec.Header().Get("Location") != "/login" {
		t.Fatalf("logout response = %d %q", logoutRec.Code, logoutRec.Header().Get("Location"))
	}
	if _, err := store.GetSessionUser(context.Background(), sessionCookie.Value); !errors.Is(err, ErrSessionNotFound) {
		t.Fatalf("session still valid after logout")
	}
}

func TestPostgresSessionAndGoogleAuthDBIntegration(t *testing.T) {
	dbURL := os.Getenv("DATABASE_URL")
	if dbURL == "" {
		t.Skip("DATABASE_URL not set")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	pool, err := pgxpool.New(ctx, dbURL)
	if err != nil {
		t.Fatalf("connect db: %v", err)
	}
	defer pool.Close()

	suffix := fmt.Sprintf("auth-%d", time.Now().UnixNano())
	activeEmail := suffix + "@example.com"
	inactiveEmail := "inactive-" + suffix + "@example.com"
	var activeID, inactiveID int64

	defer func() {
		cleanCtx, cleanCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cleanCancel()
		if activeID > 0 {
			_, _ = pool.Exec(cleanCtx, `DELETE FROM staff WHERE id = $1`, activeID)
		}
		if inactiveID > 0 {
			_, _ = pool.Exec(cleanCtx, `DELETE FROM staff WHERE id = $1`, inactiveID)
		}
	}()

	err = pool.QueryRow(
		ctx,
		`INSERT INTO staff (personal_id, name, email, app_role, is_admin, active)
		 VALUES ($1, 'Test Auth User', $2, 'qa', FALSE, TRUE)
		 RETURNING id`,
		"PID-"+suffix, activeEmail,
	).Scan(&activeID)
	if err != nil {
		t.Fatalf("insert active staff: %v", err)
	}

	err = pool.QueryRow(
		ctx,
		`INSERT INTO staff (personal_id, name, email, app_role, is_admin, active)
		 VALUES ($1, 'Inactive Auth User', $2, 'op1', FALSE, FALSE)
		 RETURNING id`,
		"PID-IN-"+suffix, inactiveEmail,
	).Scan(&inactiveID)
	if err != nil {
		t.Fatalf("insert inactive staff: %v", err)
	}

	store := NewPostgresStore(pool)

	// 1. Unknown and inactive emails are rejected
	if _, err := store.AuthorizeGoogleUser(ctx, "nobody@example.com", "sub-x"); !errors.Is(err, ErrUnauthorizedEmail) {
		t.Fatalf("unknown email err = %v, want ErrUnauthorizedEmail", err)
	}
	if _, err := store.AuthorizeGoogleUser(ctx, inactiveEmail, "sub-in"); !errors.Is(err, ErrUnauthorizedEmail) {
		t.Fatalf("inactive email err = %v, want ErrUnauthorizedEmail", err)
	}

	// 2. Active email (case-insensitive) succeeds and stores google_sub
	sub := "google-sub-" + suffix
	user, err := store.AuthorizeGoogleUser(ctx, strings.ToUpper(activeEmail), sub)
	if err != nil {
		t.Fatalf("AuthorizeGoogleUser active: %v", err)
	}
	if user.ID != activeID || user.Role != "qa" || user.GoogleSub != sub {
		t.Fatalf("unexpected authorized user: %+v", user)
	}

	var storedSub string
	if err := pool.QueryRow(ctx, `SELECT COALESCE(google_sub, '') FROM staff WHERE id = $1`, activeID).Scan(&storedSub); err != nil {
		t.Fatalf("read stored google_sub: %v", err)
	}
	if storedSub != sub {
		t.Fatalf("stored google_sub = %q, want %q", storedSub, sub)
	}

	// 3. Create session, look it up, verify expiration & deletion
	token, _, err := store.CreateSession(ctx, activeID, time.Hour)
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	loaded, err := store.GetSessionUser(ctx, token)
	if err != nil {
		t.Fatalf("GetSessionUser: %v", err)
	}
	if loaded.ID != activeID || loaded.Email != activeEmail {
		t.Fatalf("loaded session user = %+v", loaded)
	}

	// Force-expire session in DB -> lookup must reject
	if _, err := pool.Exec(ctx, `UPDATE sessions SET expires_at = NOW() - INTERVAL '1 minute' WHERE id = $1`, token); err != nil {
		t.Fatalf("expire session: %v", err)
	}
	if _, err := store.GetSessionUser(ctx, token); !errors.Is(err, ErrSessionNotFound) {
		t.Fatalf("expired session err = %v, want ErrSessionNotFound", err)
	}

	// Fresh session + delete -> lookup must reject
	token2, _, err := store.CreateSession(ctx, activeID, time.Hour)
	if err != nil {
		t.Fatalf("CreateSession 2: %v", err)
	}
	if err := store.DeleteSession(ctx, token2); err != nil {
		t.Fatalf("DeleteSession: %v", err)
	}
	if _, err := store.GetSessionUser(ctx, token2); !errors.Is(err, ErrSessionNotFound) {
		t.Fatalf("deleted session err = %v, want ErrSessionNotFound", err)
	}
}
