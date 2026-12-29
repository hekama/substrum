package gemini

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// ErrUnknownExtractType is returned when an unsupported extract_type is requested.
var ErrUnknownExtractType = errors.New("unknown extract_type")

// ExtractFieldResult is the structured JSON response from Gemini for single-field OCR/vision extraction.
type ExtractFieldResult struct {
	Value       *string `json:"value"`
	Confidence  string  `json:"confidence"`             // "high", "medium", or "low"
	Notes       string  `json:"notes"`
	ProductName *string `json:"product_name,omitempty"`
	MatchStatus string  `json:"match_status,omitempty"` // "match", "mismatch", "uncertain", or ""
	MatchNote   string  `json:"match_note,omitempty"`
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
		Prompt: `You are reading a photo of a pallet flag, carton label, or packaging label for beverage can lids (can ends / lids / burklock).
Extract the following fields and return ONLY valid JSON matching the schema:
- value: The printed batch/lot code exactly as shown (look for GS1 AI 10, "Batch", "Lot", "Batchnr", "Parti", or manufacturing codes such as "261007L21", "Silver 261007L21", "261234-A"), or null if unreadable.
- product_name: The exact printed product name/description on the label (e.g. lid type, size, color, tab color such as "CDL 202 Black Ends/Black Tab" or "202 CDL Silver"), or null if not visible.
- confidence: "high" if clear and unambiguous, "medium" if slightly blurry, "low" if uncertain or unreadable.
- notes: A brief comment in Swedish if the label is blurry or ambiguous (empty string if clear).`,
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
// for extractType and returns the parsed JSON result. When compareExpected is non-empty,
// Gemini also semantically compares the extracted product_name against compareExpected.
func (c *Client) ExtractField(ctx context.Context, extractType, mimeType string, imageBytes []byte, compareExpected string) (ExtractFieldResult, error) {
	spec, ok := LookupExtractPrompt(extractType)
	if !ok {
		return ExtractFieldResult{}, fmt.Errorf("%w: %q", ErrUnknownExtractType, extractType)
	}

	expected := strings.TrimSpace(compareExpected)
	promptText := spec.Prompt
	schemaProps := map[string]any{
		"value": map[string]any{
			"type":     "STRING",
			"nullable": true,
		},
		"product_name": map[string]any{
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
		"match_status": map[string]any{
			"type":     "STRING",
			"enum":     []string{StatusMatch, StatusMismatch, "uncertain"},
			"nullable": true,
		},
		"match_note": map[string]any{
			"type": "STRING",
		},
	}
	requiredFields := []string{"confidence", "notes"}

	if expected != "" {
		promptText += fmt.Sprintf(`

Product comparison required:
Expected product from the batch's frozen BOM: %q
Semantically compare the extracted product_name on the label against the expected product above.
- Account for Swedish vs English equivalents (e.g., "Silver" = "Silver", "Svart" = "Black", "Guld" = "Gold", "Lock" = "Ends"/"Lid", "Flärp" = "Tab") and supplier shorthand vs internal BOM naming.
- Flag any real discrepancy in color, tab color, size/diameter (e.g. 202 vs 200), or product type as "mismatch".
- Use "match" when the label clearly describes the same lid/product as expected.
- Use "uncertain" if product_name is missing, obscured, or cannot be confidently verified against the expected product.
- Set match_status to "match", "mismatch", or "uncertain".
- Set match_note to a brief explanation in Swedish (e.g. "Stämmer: '202 CDL Silver' matchar 'Lock 202 Silver'." or "Avvikelse: Etiketten anger 'Svart', men BOM kräver 'Silver'.").`, expected)
		requiredFields = append(requiredFields, "match_status", "match_note")
	}

	respBytes, err := c.generateJSON(ctx, promptText, mimeType, imageBytes, schemaProps, requiredFields)
	if err != nil {
		return ExtractFieldResult{}, err
	}

	res, err := ParseExtractFieldResponse(respBytes)
	if err != nil {
		return ExtractFieldResult{}, err
	}
	if expected == "" {
		res.MatchStatus = ""
		res.MatchNote = ""
	}
	return res, nil
}

// ParseExtractFieldResponse extracts and parses the JSON payload inside a Gemini generateContent envelope.
func ParseExtractFieldResponse(respBytes []byte) (ExtractFieldResult, error) {
	rawText, err := extractGenerateContentText(respBytes)
	if err != nil {
		return ExtractFieldResult{}, err
	}
	return ParseExtractFieldJSON(rawText)
}

// ParseExtractFieldJSON parses and sanitizes a generic Gemini field extraction JSON string.
func ParseExtractFieldJSON(raw string) (ExtractFieldResult, error) {
	s := stripMarkdownCodeFence(raw)
	if s == "" {
		return ExtractFieldResult{}, errors.New("tomt JSON-svar från Gemini")
	}

	var res ExtractFieldResult
	if err := json.Unmarshal([]byte(s), &res); err != nil {
		return ExtractFieldResult{}, fmt.Errorf("ogiltig JSON från Gemini: %w", err)
	}

	res.Value = cleanOptionalString(res.Value)
	res.Notes = strings.TrimSpace(res.Notes)
	res.ProductName = cleanOptionalString(res.ProductName)
	res.MatchNote = strings.TrimSpace(res.MatchNote)

	switch strings.ToLower(strings.TrimSpace(res.MatchStatus)) {
	case "match", "mismatch", "uncertain":
		res.MatchStatus = strings.ToLower(strings.TrimSpace(res.MatchStatus))
	default:
		res.MatchStatus = ""
	}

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
