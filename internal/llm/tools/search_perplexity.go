package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
)

// perplexitySearchAPIURL is a variable so tests can point the backend at a fake.
var perplexitySearchAPIURL = "https://api.perplexity.ai/chat/completions"

// perplexitySearch is the Perplexity backend of web_search. It always returns
// a synthesized answer with citations, plus the search results behind it.
func perplexitySearch(ctx context.Context, client *http.Client, apiKey string, req webSearchRequest) (*webSearchResult, error) {
	reqBody := map[string]any{
		"model":                    "sonar-pro",
		"messages":                 []map[string]string{{"role": "user", "content": req.Query}},
		"max_tokens":               1000,
		"temperature":              0.2,
		"return_images":            false,
		"return_related_questions": false,
	}
	if _, ok := recencyDuration[req.Recency]; ok {
		reqBody["search_recency_filter"] = req.Recency
	}
	if len(req.Domains) > 0 {
		reqBody["search_domain_filter"] = req.Domains
	}
	bodyBytes, err := json.Marshal(reqBody)
	if err != nil {
		return nil, fmt.Errorf("encode request: %w", err)
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, perplexitySearchAPIURL, bytes.NewReader(bodyBytes))
	if err != nil {
		return nil, fmt.Errorf("create request: %w", err)
	}
	httpReq.Header.Set("Authorization", "Bearer "+apiKey)
	httpReq.Header.Set("Content-Type", "application/json")

	body, err := doSearchRequest(client, httpReq)
	if err != nil {
		return nil, err
	}

	var result struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
		Citations     []string `json:"citations"`
		SearchResults []struct {
			Title   string `json:"title"`
			URL     string `json:"url"`
			Snippet string `json:"snippet"`
			Date    string `json:"date"`
		} `json:"search_results"`
	}
	if err := json.Unmarshal(body, &result); err != nil {
		return nil, fmt.Errorf("parse response: %w", err)
	}

	out := &webSearchResult{Citations: result.Citations}
	if len(result.Choices) > 0 {
		out.Answer = result.Choices[0].Message.Content
	}
	for _, r := range result.SearchResults {
		out.Items = append(out.Items, webSearchItem{Title: r.Title, URL: r.URL, Date: r.Date, Snippet: r.Snippet})
	}
	if len(out.Citations) == 0 {
		for _, it := range out.Items {
			out.Citations = append(out.Citations, it.URL)
		}
	}
	return out, nil
}
