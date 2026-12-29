package main

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"substrum/internal/format"
	"substrum/internal/production"
)

const settingsCategoryLineSpeed = "line_speed"

// AppSetting represents a row in the PostgreSQL settings table.
type AppSetting struct {
	Key         string
	Category    string
	Label       string
	Value       string
	ValueType   string
	Unit        string
	Description string
	UpdatedBy   string
}

func lineSpeedSettingKey(line string) string {
	return "line_speed_" + strings.ToUpper(strings.TrimSpace(line))
}

func defaultLineSpeedUPM(line string) float64 {
	switch strings.ToUpper(strings.TrimSpace(line)) {
	case "B02":
		return 420
	case "B01":
		return 300
	case "P01":
		return 200
	default:
		return 420
	}
}

func parsePositiveFloat(raw string) (float64, error) {
	s := strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(raw, " ", ""), ",", "."))
	if s == "" {
		return 0, errors.New("värde saknas")
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) || v <= 0 {
		return 0, errors.New("måste vara ett positivt tal")
	}
	return v, nil
}

func getSettingFloat(ctx context.Context, pool dbQuerier, key string, fallback float64) (float64, error) {
	var raw string
	err := pool.QueryRow(ctx, `SELECT value FROM settings WHERE key = $1`, key).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return fallback, nil
	}
	if err != nil {
		return fallback, fmt.Errorf("query setting %q: %w", key, err)
	}
	v, err := parsePositiveFloat(raw)
	if err != nil {
		return fallback, nil
	}
	return v, nil
}

func getLineSpeedUPM(ctx context.Context, pool dbQuerier, line string) (float64, error) {
	norm := resolveVeckoprogramLine(line)
	return getSettingFloat(ctx, pool, lineSpeedSettingKey(norm), defaultLineSpeedUPM(norm))
}

func upsertSetting(ctx context.Context, pool *pgxpool.Pool, s AppSetting) error {
	if strings.TrimSpace(s.Key) == "" {
		return errors.New("setting key is required")
	}
	if s.Category == "" {
		s.Category = "general"
	}
	if s.ValueType == "" {
		s.ValueType = "text"
	}
	_, err := pool.Exec(
		ctx,
		`INSERT INTO settings (key, category, label, value, value_type, unit, description, updated_by, updated_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, NOW())
		 ON CONFLICT (key) DO UPDATE SET
			value = EXCLUDED.value,
			updated_by = EXCLUDED.updated_by,
			updated_at = NOW()`,
		s.Key, s.Category, s.Label, s.Value, s.ValueType, s.Unit, s.Description, s.UpdatedBy,
	)
	if err != nil {
		return fmt.Errorf("upsert setting %q: %w", s.Key, err)
	}
	return nil
}

func updateLineSpeedUPM(ctx context.Context, pool *pgxpool.Pool, line string, speedUPM float64, updatedBy string) error {
	norm := strings.ToUpper(strings.TrimSpace(line))
	if !production.IsValidLine(norm) {
		return fmt.Errorf("ogiltig linje: %q", line)
	}
	if math.IsNaN(speedUPM) || math.IsInf(speedUPM, 0) || speedUPM <= 0 || speedUPM > 50000 {
		return errors.New("linjehastighet måste vara mellan 1 och 50 000 enh/min")
	}
	return upsertSetting(ctx, pool, AppSetting{
		Key:         lineSpeedSettingKey(norm),
		Category:    settingsCategoryLineSpeed,
		Label:       fmt.Sprintf("Linjehastighet %s (%s)", production.LineLabel(norm), norm),
		Value:       format.TrimFloat(speedUPM, 2),
		ValueType:   "number",
		Unit:        "enh/min",
		Description: fmt.Sprintf("Nominell produktionshastighet för linje %s i enheter per minut", norm),
		UpdatedBy:   updatedBy,
	})
}
