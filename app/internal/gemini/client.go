package gemini

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
)

const (
	DefaultModel          = "gemini-2.5-flash"
	DefaultEndpointFormat = "https://generativelanguage.googleapis.com/v1beta/models/%s:generateContent"
	MaxImageBytes         = 10 << 20 // 10 MiB
	DefaultTimeout        = 20 * time.Second
)

var (
	ErrNotConfigured   = errors.New("GEMINI_API_KEY is not configured")
	ErrUnsupportedMIME = errors.New("unsupported image MIME type")

	defaultHTTPClient = &http.Client{Timeout: DefaultTimeout + 5*time.Second}
)

// PalletFlagData holds structured fields extracted by Gemini Vision from a
// Swedish/GS1 beverage pallet flag ("pallflagga").
type PalletFlagData struct {
	BatchNumber    *string `json:"batch_number"`
	ArticleNumber  *string `json:"article_number"`
	ProductName    *string `json:"product_name"`
	BestBeforeDate *string `json:"best_before_date"`
	GTIN           *string `json:"gtin"`
	SSCC           *string `json:"sscc"`
	TraysPerPallet *int    `json:"trays_per_pallet"`
	UnitsPerPallet *int    `json:"units_per_pallet"`
	Notes          string  `json:"notes"`
}

// Client calls the Gemini generateContent REST API using net/http.
type Client struct {
	APIKey         string
	Model          string
	EndpointFormat string
	HTTPClient     *http.Client
	Timeout        time.Duration
}

// NewClientFromEnv constructs a Client from GEMINI_API_KEY and optional GEMINI_MODEL.
func NewClientFromEnv() *Client {
	model := strings.TrimSpace(os.Getenv("GEMINI_MODEL"))
	if model == "" {
		model = DefaultModel
	}
	return &Client{
		APIKey:         strings.TrimSpace(os.Getenv("GEMINI_API_KEY")),
		Model:          model,
		EndpointFormat: DefaultEndpointFormat,
		HTTPClient:     &http.Client{Timeout: DefaultTimeout + 5*time.Second},
		Timeout:        DefaultTimeout,
	}
}

// IsConfigured reports whether GEMINI_API_KEY is set.
func (c *Client) IsConfigured() bool {
	return c != nil && strings.TrimSpace(c.APIKey) != ""
}

// ValidateImageMIME detects and validates the uploaded image MIME type.
// Only image/jpeg, image/png, and image/webp are accepted.
func ValidateImageMIME(data []byte, headerContentType string) (string, error) {
	if len(data) == 0 {
		return "", ErrUnsupportedMIME
	}
	detected := strings.ToLower(strings.TrimSpace(strings.Split(http.DetectContentType(data), ";")[0]))
	if isAllowedImageMIME(detected) {
		return detected, nil
	}
	headerCT := strings.ToLower(strings.TrimSpace(strings.Split(headerContentType, ";")[0]))
	if isAllowedImageMIME(headerCT) {
		return headerCT, nil
	}
	return "", fmt.Errorf("%w: %s", ErrUnsupportedMIME, detected)
}

func isAllowedImageMIME(mime string) bool {
	switch mime {
	case "image/jpeg", "image/png", "image/webp":
		return true
	default:
		return false
	}
}

const palletFlagPrompt = `Du läser ett foto av en svensk/GS1 pallflagga (produktionsetikett för dryckespall).
Extrahera följande fält så exakt som möjligt och returnera enbart giltig JSON enligt schemat:
- batch_number: Batchnummer / Lot-nummer (GS1 AI 10), t.ex. "2788326122026" eller "2962024122026". null om oläsbart.
- article_number: Artikelnummer / Banco-art.nr / kundart.nr om tryckt. null om oläsbart.
- product_name: Produktnamn / sort som står på etiketten. null om oläsbart.
- best_before_date: Bäst före-datum (GS1 AI 15) normaliserat till YYYY-MM-DD om läsbart. null om oläsbart.
- gtin: EAN/GTIN-kod (GS1 AI 01/02) som enbart siffror (ta bort mellanslag och parenteser). null om oläsbart.
- sscc: SSCC-kod (GS1 AI 00) som siffror om tryckt. null om ej synlig.
- trays_per_pallet: Antal tråg/kolli per pall (GS1 AI 37 / Antal) som heltal om tryckt. null om ej synligt.
- units_per_pallet: Totalt antal burkar/enheter per pall som heltal om tryckt. null om ej synligt.
- notes: Kort svensk kommentar om något fält är suddigt, beskuret eller svårläst (tom sträng om allt syns tydligt).`

// generateJSON executes a multimodal Gemini generateContent request with structured JSON output
// and returns the raw response bytes.
func (c *Client) generateJSON(ctx context.Context, prompt, mimeType string, imageBytes []byte, schemaProps map[string]any, requiredFields []string) ([]byte, error) {
	if c == nil || strings.TrimSpace(c.APIKey) == "" {
		return nil, ErrNotConfigured
	}
	if !isAllowedImageMIME(strings.ToLower(strings.TrimSpace(mimeType))) {
		return nil, fmt.Errorf("%w: %s", ErrUnsupportedMIME, mimeType)
	}
	if len(imageBytes) == 0 || len(imageBytes) > MaxImageBytes {
		return nil, fmt.Errorf("ogiltig bildstorlek (%d bytes)", len(imageBytes))
	}

	model := strings.TrimSpace(c.Model)
	if model == "" {
		model = DefaultModel
	}
	endpointFmt := strings.TrimSpace(c.EndpointFormat)
	if endpointFmt == "" {
		endpointFmt = DefaultEndpointFormat
	}
	timeout := c.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	callCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	httpClient := c.HTTPClient
	if httpClient == nil {
		httpClient = defaultHTTPClient
	}

	reqBody := map[string]any{
		"contents": []map[string]any{
			{
				"parts": []map[string]any{
					{"text": prompt},
					{
						"inline_data": map[string]any{
							"mime_type": mimeType,
							"data":      base64.StdEncoding.EncodeToString(imageBytes),
						},
					},
				},
			},
		},
		"generationConfig": map[string]any{
			"temperature":      0,
			"responseMimeType": "application/json",
			"responseSchema": map[string]any{
				"type":       "OBJECT",
				"properties": schemaProps,
				"required":   requiredFields,
			},
		},
	}

	rawReq, err := json.Marshal(reqBody)
	if err != nil {
		return nil, fmt.Errorf("marshal gemini request: %w", err)
	}

	endpoint := fmt.Sprintf(endpointFmt, model)
	httpReq, err := http.NewRequestWithContext(callCtx, http.MethodPost, endpoint, bytes.NewReader(rawReq))
	if err != nil {
		return nil, fmt.Errorf("build gemini request: %w", err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("x-goog-api-key", strings.TrimSpace(c.APIKey))

	resp, err := httpClient.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("call gemini api: %w", err)
	}
	defer resp.Body.Close()

	respBytes, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, fmt.Errorf("read gemini response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("gemini api status %d: %s", resp.StatusCode, strings.TrimSpace(string(respBytes)))
	}
	return respBytes, nil
}

func extractGenerateContentText(respBytes []byte) (string, error) {
	var apiResp struct {
		Candidates []struct {
			Content struct {
				Parts []struct {
					Text string `json:"text"`
				} `json:"parts"`
			} `json:"content"`
		} `json:"candidates"`
	}
	if err := json.Unmarshal(respBytes, &apiResp); err != nil {
		return "", fmt.Errorf("decode gemini envelope: %w", err)
	}
	if len(apiResp.Candidates) == 0 || len(apiResp.Candidates[0].Content.Parts) == 0 {
		return "", errors.New("tomt svar från Gemini")
	}
	return apiResp.Candidates[0].Content.Parts[0].Text, nil
}

func stripMarkdownCodeFence(raw string) string {
	s := strings.TrimSpace(raw)
	if strings.HasPrefix(s, "```") {
		s = strings.TrimPrefix(s, "```json")
		s = strings.TrimPrefix(s, "```JSON")
		s = strings.TrimPrefix(s, "```")
		s = strings.TrimSuffix(s, "```")
		s = strings.TrimSpace(s)
	}
	return s
}

// ExtractPalletFlag sends an in-memory image to Gemini generateContent and parses the structured JSON response.
func (c *Client) ExtractPalletFlag(ctx context.Context, mimeType string, imageBytes []byte) (PalletFlagData, error) {
	schemaProps := map[string]any{
		"batch_number":     map[string]any{"type": "STRING", "nullable": true},
		"article_number":   map[string]any{"type": "STRING", "nullable": true},
		"product_name":     map[string]any{"type": "STRING", "nullable": true},
		"best_before_date": map[string]any{"type": "STRING", "nullable": true},
		"gtin":             map[string]any{"type": "STRING", "nullable": true},
		"sscc":             map[string]any{"type": "STRING", "nullable": true},
		"trays_per_pallet": map[string]any{"type": "INTEGER", "nullable": true},
		"units_per_pallet": map[string]any{"type": "INTEGER", "nullable": true},
		"notes":            map[string]any{"type": "STRING"},
	}
	respBytes, err := c.generateJSON(ctx, palletFlagPrompt, mimeType, imageBytes, schemaProps, []string{"notes"})
	if err != nil {
		return PalletFlagData{}, err
	}
	return ParseGenerateContentResponse(respBytes)
}

// ParseGenerateContentResponse extracts and parses the JSON text inside a Gemini generateContent API payload.
func ParseGenerateContentResponse(respBytes []byte) (PalletFlagData, error) {
	rawText, err := extractGenerateContentText(respBytes)
	if err != nil {
		return PalletFlagData{}, err
	}
	return ParsePalletFlagJSON(rawText)
}

// ParsePalletFlagJSON parses and sanitizes the JSON string returned by Gemini for a pallet flag.
func ParsePalletFlagJSON(raw string) (PalletFlagData, error) {
	s := stripMarkdownCodeFence(raw)
	if s == "" {
		return PalletFlagData{}, errors.New("tomt JSON-svar från Gemini")
	}

	var data PalletFlagData
	if err := json.Unmarshal([]byte(s), &data); err != nil {
		return PalletFlagData{}, fmt.Errorf("ogiltig JSON från Gemini: %w", err)
	}

	data.BatchNumber = cleanOptionalString(data.BatchNumber)
	data.ArticleNumber = cleanOptionalString(data.ArticleNumber)
	data.ProductName = cleanOptionalString(data.ProductName)
	data.BestBeforeDate = cleanOptionalString(data.BestBeforeDate)
	if data.BestBeforeDate != nil {
		if norm := NormalizeDate(*data.BestBeforeDate); norm != "" {
			data.BestBeforeDate = &norm
		}
	}
	data.GTIN = cleanOptionalDigits(data.GTIN)
	data.SSCC = cleanOptionalDigits(data.SSCC)
	data.Notes = strings.TrimSpace(data.Notes)

	return data, nil
}

func cleanOptionalString(p *string) *string {
	if p == nil {
		return nil
	}
	v := strings.TrimSpace(*p)
	if v == "" || strings.EqualFold(v, "null") {
		return nil
	}
	return &v
}

func cleanOptionalDigits(p *string) *string {
	if p == nil {
		return nil
	}
	d := NormalizeDigits(*p)
	if d == "" {
		return nil
	}
	return &d
}
