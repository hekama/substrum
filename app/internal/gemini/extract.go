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
	"strings"
	"time"
)

// ErrUnknownExtractType is returned when an unsupported extract_type is requested.
var ErrUnknownExtractType = errors.New("unknown extract_type")

// ExtractFieldResult is the structured JSON response from Gemini for single-field OCR/vision extraction.
type ExtractFieldResult struct {
	Value      *string `json:"value"`
	Confidence string  `json:"confidence"` // "high", "medium", or "low"
	Notes      string  `json:"notes"`
}

// ExtractPromptSpec defines a registered extraction type and its Gemini instruction prompt.
type ExtractPromptSpec struct {
	Type        string
	Description string
	Prompt      string
}

// extractPromptRegistry maps extract_type identifiers to their Gemini prompts.
// Add new traceability extraction types (e.g. can_batch, ingredient_lot, tray_batch) here.
var extractPromptRegistry = map[string]ExtractPromptSpec{
	"lid_batch": {
		Type:        "lid_batch",
		Description: "Batch-/lotnummer från lockpallflagga eller lockkartong",
		Prompt: `Du läser ett foto av en pallflagga, kartongetikett eller förpackningsetikett för burklock (can ends / lids) i dryckesproduktion.
Extrahera lockets batchnummer / lot-kod (t.ex. GS1 AI 10, "Batch", "Lot", "Batchnr", eller tillverkningskod som "261007L21", "Silver 261007L21", "261234-A").
Returnera enbart giltig JSON enligt schemat:
- value: Den avlästa batch-/lotkoden exakt som tryckt, eller null om ingen kod kan läsas.
- confidence: "high" om tydligt och entydigt, "medium" om något oskarpt, "low" om osäkert eller oläsbart.
- notes: Kort svensk kommentar om etiketten är suddig eller tvetydig (tom sträng om tydlig).`,
	},
}

// LookupExtractPrompt returns the prompt spec for a registered extract_type.
func LookupExtractPrompt(extractType string) (ExtractPromptSpec, bool) {
	key := strings.ToLower(strings.TrimSpace(extractType))
	spec, ok := extractPromptRegistry[key]
	return spec, ok
}

// SupportedExtractTypes returns all registered extract_type keys.
func SupportedExtractTypes() []string {
	keys := make([]string, 0, len(extractPromptRegistry))
	for k := range extractPromptRegistry {
		keys = append(keys, k)
	}
	return keys
}

// ExtractField sends an in-memory image to Gemini generateContent using the registered prompt
// for extractType and returns the parsed JSON result.
func (c *Client) ExtractField(ctx context.Context, extractType, mimeType string, imageBytes []byte) (ExtractFieldResult, error) {
	spec, ok := LookupExtractPrompt(extractType)
	if !ok {
		return ExtractFieldResult{}, fmt.Errorf("%w: %q", ErrUnknownExtractType, extractType)
	}
	if c == nil || strings.TrimSpace(c.APIKey) == "" {
		return ExtractFieldResult{}, ErrNotConfigured
	}
	if !isAllowedImageMIME(strings.ToLower(strings.TrimSpace(mimeType))) {
		return ExtractFieldResult{}, fmt.Errorf("%w: %s", ErrUnsupportedMIME, mimeType)
	}
	if len(imageBytes) == 0 || len(imageBytes) > MaxImageBytes {
		return ExtractFieldResult{}, fmt.Errorf("ogiltig bildstorlek (%d bytes)", len(imageBytes))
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
		httpClient = &http.Client{Timeout: timeout + 5*time.Second}
	}

	reqBody := map[string]any{
		"contents": []map[string]any{
			{
				"parts": []map[string]any{
					{"text": spec.Prompt},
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
				"type": "OBJECT",
				"properties": map[string]any{
					"value": map[string]any{
						"type":     "STRING",
						"nullable": true,
					},
					"confidence": map[string]any{
						"type": "STRING",
						"enum": []string{"high", "medium", "low"},
					},
					"notes": map[string]any{
						"type": "STRING",
					},
				},
				"required": []string{"confidence", "notes"},
			},
		},
	}

	rawReq, err := json.Marshal(reqBody)
	if err != nil {
		return ExtractFieldResult{}, fmt.Errorf("marshal gemini extract request: %w", err)
	}

	endpoint := fmt.Sprintf(endpointFmt, model)
	httpReq, err := http.NewRequestWithContext(callCtx, http.MethodPost, endpoint, bytes.NewReader(rawReq))
	if err != nil {
		return ExtractFieldResult{}, fmt.Errorf("build gemini extract request: %w", err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("x-goog-api-key", strings.TrimSpace(c.APIKey))

	resp, err := httpClient.Do(httpReq)
	if err != nil {
		return ExtractFieldResult{}, fmt.Errorf("call gemini api: %w", err)
	}
	defer resp.Body.Close()

	respBytes, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return ExtractFieldResult{}, fmt.Errorf("read gemini response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return ExtractFieldResult{}, fmt.Errorf("gemini api status %d: %s", resp.StatusCode, strings.TrimSpace(string(respBytes)))
	}

	return ParseExtractFieldResponse(respBytes)
}

// ParseExtractFieldResponse extracts and parses the JSON payload inside a Gemini generateContent envelope.
func ParseExtractFieldResponse(respBytes []byte) (ExtractFieldResult, error) {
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
		return ExtractFieldResult{}, fmt.Errorf("decode gemini envelope: %w", err)
	}
	if len(apiResp.Candidates) == 0 || len(apiResp.Candidates[0].Content.Parts) == 0 {
		return ExtractFieldResult{}, errors.New("tomt svar från Gemini")
	}
	return ParseExtractFieldJSON(apiResp.Candidates[0].Content.Parts[0].Text)
}

// ParseExtractFieldJSON parses and sanitizes a generic Gemini field extraction JSON string.
func ParseExtractFieldJSON(raw string) (ExtractFieldResult, error) {
	s := strings.TrimSpace(raw)
	if strings.HasPrefix(s, "```") {
		s = strings.TrimPrefix(s, "```json")
		s = strings.TrimPrefix(s, "```JSON")
		s = strings.TrimPrefix(s, "```")
		s = strings.TrimSuffix(s, "```")
		s = strings.TrimSpace(s)
	}
	if s == "" {
		return ExtractFieldResult{}, errors.New("tomt JSON-svar från Gemini")
	}

	var res ExtractFieldResult
	if err := json.Unmarshal([]byte(s), &res); err != nil {
		return ExtractFieldResult{}, fmt.Errorf("ogiltig JSON från Gemini: %w", err)
	}

	res.Value = cleanOptionalString(res.Value)
	res.Notes = strings.TrimSpace(res.Notes)

	switch strings.ToLower(strings.TrimSpace(res.Confidence)) {
	case "high", "medium", "low":
		res.Confidence = strings.ToLower(strings.TrimSpace(res.Confidence))
	default:
		if res.Value != nil {
			res.Confidence = "medium"
		} else {
			res.Confidence = "low"
		}
	}

	return res, nil
}
