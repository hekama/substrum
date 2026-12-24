package main

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"substrum/views"
)

func TestLayoutRendersDarkModeConfigAndToggle(t *testing.T) {
	var buf bytes.Buffer
	if err := views.Layout("Test", "articles").Render(context.Background(), &buf); err != nil {
		t.Fatalf("render layout: %v", err)
	}
	html := buf.String()

	for _, want := range []string{
		`darkMode: 'class'`,
		`substrum_theme`,
		`window.SubstrumTheme`,
		`data-theme-toggle`,
		`html.dark`,
		`dark:bg-slate-950`,
		`color-scheme: light !important`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("layout HTML missing dark-mode fragment %q", want)
		}
	}

	if got := strings.Count(html, `data-theme-toggle`); got < 2 {
		t.Errorf("expected desktop and mobile theme toggle buttons (>= 2), got %d", got)
	}
}
