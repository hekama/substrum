package gemini

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

var tinyPNG = []byte{
	0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A,
	0x00, 0x00, 0x00, 0x0D, 0x49, 0x48, 0x44, 0x52,
	0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x01,
	0x08, 0x06, 0x00, 0x00, 0x00, 0x1F, 0x15, 0xC4,
	0x89, 0x00, 0x00, 0x00, 0x0A, 0x49, 0x44, 0x41,
	0x54, 0x78, 0x9C, 0x63, 0x00, 0x01, 0x00, 0x00,
	0x05, 0x00, 0x01, 0x0D, 0x0A, 0x2D, 0xB4, 0x00,
	0x00, 0x00, 0x00, 0x49, 0x45, 0x4E, 0x44, 0xAE,
	0x42, 0x60, 0x82,
}

func strPtr(s string) *string { return &s }

func TestParsePalletFlagJSON(t *testing.T) {
	t.Run("valid complete JSON with normalization", func(t *testing.T) {
		raw := `{
			"batch_number": " 27883 26 12 2026 ",
			"article_number": "27883",
			"product_name": "Clean Energy Mango",
			"best_before_date": "26.12.2027",
			"gtin": "(01) 07350089451234",
			"sscc": "373500894500001234",
			"trays_per_pallet": 90,
			"units_per_pallet": 2160,
			"notes": ""
		}`
		got, err := ParsePalletFlagJSON(raw)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got.BatchNumber == nil || *got.BatchNumber != "27883 26 12 2026" {
			t.Fatalf("batch_number = %v", got.BatchNumber)
		}
		if got.BestBeforeDate == nil || *got.BestBeforeDate != "2027-12-26" {
			t.Fatalf("best_before_date = %v, want 2027-12-26", got.BestBeforeDate)
		}
		if got.GTIN == nil || *got.GTIN != "07350089451234" {
			t.Fatalf("gtin = %v, want 07350089451234", got.GTIN)
		}
		if got.TraysPerPallet == nil || *got.TraysPerPallet != 90 {
			t.Fatalf("trays_per_pallet = %v, want 90", got.TraysPerPallet)
		}
		if got.UnitsPerPallet == nil || *got.UnitsPerPallet != 2160 {
			t.Fatalf("units_per_pallet = %v, want 2160", got.UnitsPerPallet)
		}
	})

	t.Run("partial and null fields parsed cleanly", func(t *testing.T) {
		raw := "```json\n{\"batch_number\":\"2962024122026\",\"article_number\":null,\"gtin\":\"  \",\"best_before_date\":null,\"notes\":\"Suddig etikett\"}\n```"
		got, err := ParsePalletFlagJSON(raw)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got.BatchNumber == nil || *got.BatchNumber != "2962024122026" {
			t.Fatalf("batch_number = %v", got.BatchNumber)
		}
		if got.ArticleNumber != nil || got.GTIN != nil || got.BestBeforeDate != nil {
			t.Fatalf("expected nil optional fields, got %+v", got)
		}
		if got.Notes != "Suddig etikett" {
			t.Fatalf("notes = %q", got.Notes)
		}
	})

	t.Run("malformed JSON returns error", func(t *testing.T) {
		if _, err := ParsePalletFlagJSON("{not-valid-json"); err == nil {
			t.Fatal("expected error for malformed JSON")
		}
		if _, err := ParsePalletFlagJSON(""); err == nil {
			t.Fatal("expected error for empty string")
		}
	})
}

func TestClientExtractPalletFlag(t *testing.T) {
	t.Run("missing API key returns ErrNotConfigured", func(t *testing.T) {
		c := &Client{APIKey: ""}
		_, err := c.ExtractPalletFlag(context.Background(), "image/png", tinyPNG)
		if !errors.Is(err, ErrNotConfigured) {
			t.Fatalf("err = %v, want ErrNotConfigured", err)
		}
	})

	t.Run("validates MIME type strictly", func(t *testing.T) {
		if _, err := ValidateImageMIME([]byte("hello plain text"), "text/plain"); !errors.Is(err, ErrUnsupportedMIME) {
			t.Fatalf("text/plain err = %v, want ErrUnsupportedMIME", err)
		}
		mime, err := ValidateImageMIME(tinyPNG, "application/octet-stream")
		if err != nil || mime != "image/png" {
			t.Fatalf("PNG validate = (%q, %v), want image/png", mime, err)
		}
	})

	t.Run("sends x-goog-api-key and parses response", func(t *testing.T) {
		var gotKey string
		var gotBody map[string]any
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotKey = r.Header.Get("x-goog-api-key")
			_ = json.NewDecoder(r.Body).Decode(&gotBody)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"candidates":[{"content":{"parts":[{"text":"{\"batch_number\":\"2788326122026\",\"article_number\":\"27883\",\"best_before_date\":\"2027-12-26\",\"gtin\":\"7350089451234\",\"notes\":\"\"}"}]}}]}`))
		}))
		defer srv.Close()

		c := &Client{
			APIKey:         "test-key",
			Model:          DefaultModel,
			EndpointFormat: srv.URL + "/%s",
			HTTPClient:     srv.Client(),
		}
		got, err := c.ExtractPalletFlag(context.Background(), "image/png", tinyPNG)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if gotKey != "test-key" {
			t.Fatalf("x-goog-api-key = %q, want test-key", gotKey)
		}
		genCfg, _ := gotBody["generationConfig"].(map[string]any)
		if genCfg["responseMimeType"] != "application/json" {
			t.Fatalf("expected responseMimeType application/json, got %+v", genCfg)
		}
		if got.BatchNumber == nil || *got.BatchNumber != "2788326122026" || got.GTIN == nil || *got.GTIN != "7350089451234" {
			t.Fatalf("unexpected extracted data: %+v", got)
		}
	})

	t.Run("handles non-200 API response gracefully", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "quota exceeded", http.StatusTooManyRequests)
		}))
		defer srv.Close()

		c := &Client{APIKey: "k", EndpointFormat: srv.URL + "/%s", HTTPClient: srv.Client()}
		_, err := c.ExtractPalletFlag(context.Background(), "image/png", tinyPNG)
		if err == nil || !strings.Contains(err.Error(), "429") {
			t.Fatalf("expected 429 error, got %v", err)
		}
	})
}

func TestVerifyPalletFlag(t *testing.T) {
	expected := BatchExpected{
		BatchNumber:   "2788326122026",
		ArticleNumber: "27883",
		ProductName:   "Clean Drink",
		BestBefore:    "2027-12-26",
		GTIN:          "7350089450001",
		GTINPallet:    "17350089450008",
	}

	t.Run("exact and whitespace-normalized match returns AllMatched", func(t *testing.T) {
		extracted := PalletFlagData{
			BatchNumber:    strPtr("27883 26 12 2026"),
			ArticleNumber:  strPtr("27883"),
			BestBeforeDate: strPtr("26.12.2027"),
			GTIN:           strPtr("17350089 450008"),
		}
		res := VerifyPalletFlag(extracted, expected)
		if !res.AllMatched || res.HasMismatch || res.HasMissing {
			t.Fatalf("expected AllMatched, got %+v", res)
		}
		if len(res.Fields) != 4 {
			t.Fatalf("expected 4 comparison fields, got %d", len(res.Fields))
		}
		for _, f := range res.Fields {
			if f.Status != StatusMatch {
				t.Errorf("field %s status = %q, want match", f.Field, f.Status)
			}
			if f.Field == "Bäst före" {
				if f.Extracted != "26-12-2027" || f.Expected != "26-12-2027" {
					t.Errorf("Bäst före display = (%q, %q), want (26-12-2027, 26-12-2027)", f.Extracted, f.Expected)
				}
			}
		}
	})

	t.Run("DD-MM-YYYY extracted matches YYYY-MM-DD expected and displays DD-MM-YYYY", func(t *testing.T) {
		extracted := PalletFlagData{
			BatchNumber:    strPtr("2788326122026"),
			ArticleNumber:  strPtr("27883"),
			BestBeforeDate: strPtr("26-12-2027"),
			GTIN:           strPtr("17350089450008"),
		}
		res := VerifyPalletFlag(extracted, expected)
		if !res.AllMatched || res.HasMismatch || res.HasMissing {
			t.Fatalf("expected AllMatched for DD-MM-YYYY vs YYYY-MM-DD, got %+v", res)
		}
		var foundDate bool
		for _, f := range res.Fields {
			if f.Field == "Bäst före" {
				foundDate = true
				if f.Extracted != "26-12-2027" || f.Expected != "26-12-2027" || f.Status != StatusMatch {
					t.Fatalf("Bäst före row = %+v, want DD-MM-YYYY match", f)
				}
			}
		}
		if !foundDate {
			t.Fatal("Bäst före row missing")
		}
	})

	t.Run("date mismatch and wrong article number flagged as mismatch", func(t *testing.T) {
		extracted := PalletFlagData{
			BatchNumber:    strPtr("2788326122026"),
			ArticleNumber:  strPtr("99999"),
			BestBeforeDate: strPtr("2028-01-15"),
			GTIN:           strPtr("17350089450008"),
		}
		res := VerifyPalletFlag(extracted, expected)
		if res.AllMatched || !res.HasMismatch {
			t.Fatalf("expected mismatch, got %+v", res)
		}
		statusByField := map[string]string{}
		for _, f := range res.Fields {
			statusByField[f.Field] = f.Status
			if f.Field == "Bäst före" && (f.Extracted != "15-01-2028" || f.Expected != "26-12-2027") {
				t.Errorf("mismatched Bäst före display = (%q, %q), want (15-01-2028, 26-12-2027)", f.Extracted, f.Expected)
			}
		}
		if statusByField["Batchnummer"] != StatusMatch {
			t.Errorf("Batchnummer = %q, want match", statusByField["Batchnummer"])
		}
		if statusByField["Artikelnummer"] != StatusMismatch {
			t.Errorf("Artikelnummer = %q, want mismatch", statusByField["Artikelnummer"])
		}
		if statusByField["Bäst före"] != StatusMismatch {
			t.Errorf("Bäst före = %q, want mismatch", statusByField["Bäst före"])
		}
		if statusByField["GTIN"] != StatusMatch {
			t.Errorf("GTIN = %q, want match", statusByField["GTIN"])
		}
	})

	t.Run("missing extracted field marked missing without false mismatch", func(t *testing.T) {
		extracted := PalletFlagData{
			BatchNumber:    strPtr("2788326122026"),
			ArticleNumber:  nil,
			BestBeforeDate: strPtr("2027-12-26"),
		}
		res := VerifyPalletFlag(extracted, expected)
		if res.AllMatched || res.HasMismatch || !res.HasMissing {
			t.Fatalf("expected missing without mismatch, got %+v", res)
		}
	})
}

func TestLookupExtractPromptAndParseExtractFieldJSON(t *testing.T) {
	t.Run("registry validates known lid_batch and rejects unknown", func(t *testing.T) {
		spec, ok := LookupExtractPrompt("lid_batch")
		if !ok || spec.Type != "lid_batch" || spec.Prompt == "" {
			t.Fatalf("expected valid lid_batch spec, got (%+v, %v)", spec, ok)
		}
		if _, ok := LookupExtractPrompt(" LID_BATCH "); !ok {
			t.Fatal("expected case-insensitive trimmed lookup to succeed")
		}
		if _, ok := LookupExtractPrompt("unknown_type"); ok {
			t.Fatal("expected unknown_type to fail lookup")
		}
	})

	t.Run("parses valid, nullable, and fenced JSON with and without comparison fields", func(t *testing.T) {
		got, err := ParseExtractFieldJSON(`{"value":" 261234-A ","confidence":"HIGH","notes":" Tydlig "}`)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got.Value == nil || *got.Value != "261234-A" || got.Confidence != "high" || got.Notes != "Tydlig" ||
			got.ProductName != nil || got.MatchStatus != "" || got.MatchNote != "" {
			t.Fatalf("unexpected parsed result: %+v", got)
		}

		withCmp, err := ParseExtractFieldJSON(`{"value":"261007L21","product_name":" 202 CDL Silver ","confidence":"high","notes":"","match_status":"MATCH","match_note":" Stämmer: '202 CDL Silver' matchar 'Lock 202 Silver'. "}`)
		if err != nil {
			t.Fatalf("unexpected error with comparison fields: %v", err)
		}
		if withCmp.Value == nil || *withCmp.Value != "261007L21" ||
			withCmp.ProductName == nil || *withCmp.ProductName != "202 CDL Silver" ||
			withCmp.MatchStatus != "match" ||
			withCmp.MatchNote != "Stämmer: '202 CDL Silver' matchar 'Lock 202 Silver'." {
			t.Fatalf("unexpected comparison parsed result: %+v", withCmp)
		}

		mismatchRes, err := ParseExtractFieldJSON(`{"value":"261007L21","product_name":"CDL 202 Black Ends","confidence":"high","notes":"","match_status":"mismatch","match_note":"Avvikelse: Etiketten anger 'Svart', men BOM kräver 'Silver'."}`)
		if err != nil {
			t.Fatalf("unexpected error on mismatch JSON: %v", err)
		}
		if mismatchRes.MatchStatus != "mismatch" || mismatchRes.ProductName == nil || *mismatchRes.ProductName != "CDL 202 Black Ends" {
			t.Fatalf("unexpected mismatch parsed result: %+v", mismatchRes)
		}

		nullRes, err := ParseExtractFieldJSON("```json\n{\"value\":null,\"product_name\":null,\"confidence\":\"low\",\"notes\":\"Suddig\",\"match_status\":\"bogus\"}\n```")
		if err != nil {
			t.Fatalf("unexpected error on null JSON: %v", err)
		}
		if nullRes.Value != nil || nullRes.ProductName != nil || nullRes.Confidence != "low" || nullRes.Notes != "Suddig" || nullRes.MatchStatus != "" {
			t.Fatalf("unexpected null parsed result: %+v", nullRes)
		}
	})

	t.Run("rejects malformed JSON", func(t *testing.T) {
		if _, err := ParseExtractFieldJSON("{bad"); err == nil {
			t.Fatal("expected error for malformed JSON")
		}
	})
}

func TestClientExtractField(t *testing.T) {
	t.Run("rejects unknown extract_type before calling API", func(t *testing.T) {
		c := &Client{APIKey: "test-key"}
		_, err := c.ExtractField(context.Background(), "does_not_exist", "image/png", tinyPNG, "")
		if !errors.Is(err, ErrUnknownExtractType) {
			t.Fatalf("err = %v, want ErrUnknownExtractType", err)
		}
	})

	t.Run("calls Gemini without compareExpected and strips spurious match fields", func(t *testing.T) {
		var gotKey string
		var gotBody string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotKey = r.Header.Get("x-goog-api-key")
			raw, _ := io.ReadAll(r.Body)
			gotBody = string(raw)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"candidates":[{"content":{"parts":[{"text":"{\"value\":\"Silver 261007L21\",\"product_name\":\"202 CDL Silver\",\"confidence\":\"high\",\"notes\":\"\",\"match_status\":\"match\",\"match_note\":\"ignored\"}"}]}}]}`))
		}))
		defer srv.Close()

		c := &Client{APIKey: "k-123", EndpointFormat: srv.URL + "/%s", HTTPClient: srv.Client()}
		res, err := c.ExtractField(context.Background(), "lid_batch", "image/png", tinyPNG, "")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if gotKey != "k-123" || res.Value == nil || *res.Value != "Silver 261007L21" || res.Confidence != "high" {
			t.Fatalf("unexpected result: key=%q res=%+v", gotKey, res)
		}
		if res.ProductName == nil || *res.ProductName != "202 CDL Silver" {
			t.Fatalf("expected product_name even without compareExpected, got %+v", res)
		}
		if res.MatchStatus != "" || res.MatchNote != "" {
			t.Fatalf("expected empty match fields when compareExpected is blank, got %+v", res)
		}
		if strings.Contains(gotBody, "Product comparison required") {
			t.Fatalf("prompt should not include comparison block when compareExpected is empty")
		}
	})

	t.Run("appends semantic comparison instructions and parses match fields when compareExpected is set", func(t *testing.T) {
		var gotBody string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			raw, _ := io.ReadAll(r.Body)
			gotBody = string(raw)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"candidates":[{"content":{"parts":[{"text":"{\"value\":\"261007L21\",\"product_name\":\"CDL 202 Black Ends/Black Tab\",\"confidence\":\"high\",\"notes\":\"\",\"match_status\":\"match\",\"match_note\":\"Stämmer: Svart lock 202 matchar BOM.\"}"}]}}]}`))
		}))
		defer srv.Close()

		c := &Client{APIKey: "k-123", EndpointFormat: srv.URL + "/%s", HTTPClient: srv.Client()}
		res, err := c.ExtractField(context.Background(), "lid_batch", "image/png", tinyPNG, "CDL 202 Black Ends/Black Tab")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !strings.Contains(gotBody, "CDL 202 Black Ends/Black Tab") || !strings.Contains(gotBody, "match_status") || !strings.Contains(gotBody, "product_name") {
			t.Fatalf("request body missing expected comparison prompt/schema: %s", gotBody)
		}
		if res.MatchStatus != "match" || res.MatchNote == "" || res.ProductName == nil || *res.ProductName != "CDL 202 Black Ends/Black Tab" {
			t.Fatalf("unexpected comparison result: %+v", res)
		}
	})
}
