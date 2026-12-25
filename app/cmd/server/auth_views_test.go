package main

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"substrum/internal/auth"
	"substrum/views"
)

func TestLoginPageAndAuthenticatedNavbarRender(t *testing.T) {
	t.Run("login page renders Google sign-in button and Swedish error", func(t *testing.T) {
		var buf bytes.Buffer
		err := views.LoginPage("Kontot saknar behörighet i Substrum.", true).Render(context.Background(), &buf)
		if err != nil {
			t.Fatalf("render LoginPage: %v", err)
		}
		html := buf.String()
		for _, want := range []string{
			`lang="sv"`,
			`Logga in med Google`,
			`href="/auth/google/login"`,
			`Kontot saknar behörighet i Substrum.`,
		} {
			if !strings.Contains(html, want) {
				t.Errorf("LoginPage HTML missing %q", want)
			}
		}
	})

	t.Run("authenticated navbar displays user name, role, and logout button", func(t *testing.T) {
		ctx := auth.WithUser(context.Background(), &auth.User{
			ID:      72,
			Name:    "Henrik Ingo",
			Email:   "henrik.ingo@13protein.com",
			Role:    "admin",
			IsAdmin: true,
		})
		var buf bytes.Buffer
		if err := views.Layout("Test", "batches").Render(ctx, &buf); err != nil {
			t.Fatalf("render Layout with user: %v", err)
		}
		html := buf.String()
		for _, want := range []string{
			`Henrik Ingo`,
			`Admin`,
			`action="/logout"`,
			`Logga ut`,
		} {
			if !strings.Contains(html, want) {
				t.Errorf("authenticated Layout HTML missing %q", want)
			}
		}
	})
}
