package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// exaSearchAPIURL is a variable so tests can point the backend at a fake.
var exaSearchAPIURL = "https://api.exa.ai/search"

// exaHighlightMaxChars caps the highlight text Exa returns per result. The
// old exa_search tool asked for 4000 chars per result for up to 100 results;
// web_search only renders a short snippet, so it asks for far less.
const exaHighlightMaxChars = 1000

// recencyDuration maps web_search recency values onto a look-back window.
var recencyDuration = map[string]time.Duration{
	"day":   24 * time.Hour,
	"week":  7 * 24 * time.Hour,
	"month": 30 * 24 * time.Hour,
	"year":  365 * 24 * time.Hour,
}

// exaSearch is the Exa backend of web_search.
func exaSearch(ctx context.Context, client *http.Client, apiKey string, req webSearchRequest) (*webSearchResult, error) {
	reqBody := map[string]any{
		"query":      req.Query,
		"numResults": req.MaxResults,
		"type":       "auto",
		"contents": map[string]any{
			"highlights": map[string]any{"maxCharacters": exaHighlightMaxChars},
		},
	}
	if len(req.Domains) > 0 {
		reqBody["includeDomains"] = req.Domains
	}
	if d, ok := recencyDuration[req.Recency]; ok {
		reqBody["startPublishedDate"] = time.Now().UTC().Add(-d).Format(time.RFC3339)
	}
	bodyBytes, err := json.Marshal(reqBody)
	if err != nil {
		return nil, fmt.Errorf("encode request: %w", err)
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, exaSearchAPIURL, bytes.NewReader(bodyBytes))
	if err != nil {
		return nil, fmt.Errorf("create request: %w", err)
	}
	httpReq.Header.Set("x-api-key", apiKey)
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "application/json")

	body, err := doSearchRequest(client, httpReq)
	if err != nil {
		return nil, err
	}

	var result struct {
		Results []struct {
			Title         string   `json:"title"`
			URL           string   `json:"url"`
			PublishedDate string   `json:"publishedDate"`
			Highlights    []string `json:"highlights"`
			Text          string   `json:"text"`
		} `json:"results"`
	}
	if err := json.Unmarshal(body, &result); err != nil {
		return nil, fmt.Errorf("parse response: %w", err)
	}

	out := &webSearchResult{}
	for _, item := range result.Results {
		snippet := strings.Join(item.Highlights, " … ")
		if snippet == "" {
			snippet = item.Text
		}
		date := item.PublishedDate
		if len(date) >= 10 {
			date = date[:10]
		}
		out.Items = append(out.Items, webSearchItem{
			Title:   item.Title,
			URL:     item.URL,
			Date:    date,
			Snippet: snippet,
		})
	}
	return out, nil
}
