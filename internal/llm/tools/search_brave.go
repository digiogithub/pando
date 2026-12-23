package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

// braveSearchAPIURL is a variable so tests can point the backend at a fake.
var braveSearchAPIURL = "https://api.search.brave.com/res/v1/web/search"

// braveFreshness maps web_search recency values onto Brave's freshness codes.
var braveFreshness = map[string]string{"day": "pd", "week": "pw", "month": "pm", "year": "py"}

// braveSearch is the Brave Search backend of web_search.
func braveSearch(ctx context.Context, client *http.Client, apiKey string, req webSearchRequest) (*webSearchResult, error) {
	q := url.Values{}
	q.Set("q", req.Query+siteOperators(req.Domains))
	q.Set("count", fmt.Sprint(min(req.MaxResults, 20)))
	if f, ok := braveFreshness[req.Recency]; ok {
		q.Set("freshness", f)
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, braveSearchAPIURL+"?"+q.Encode(), nil)
	if err != nil {
		return nil, fmt.Errorf("create request: %w", err)
	}
	httpReq.Header.Set("X-Subscription-Token", apiKey)
	httpReq.Header.Set("Accept", "application/json")

	body, err := doSearchRequest(client, httpReq)
	if err != nil {
		return nil, err
	}

	var result struct {
		Web struct {
			Results []struct {
				Title       string `json:"title"`
				URL         string `json:"url"`
				Description string `json:"description"`
				PageAge     string `json:"page_age"`
				Age         string `json:"age"`
			} `json:"results"`
		} `json:"web"`
	}
	if err := json.Unmarshal(body, &result); err != nil {
		return nil, fmt.Errorf("parse response: %w", err)
	}

	out := &webSearchResult{}
	for _, item := range result.Web.Results {
		date := item.PageAge
		if date == "" {
			date = item.Age
		}
		out.Items = append(out.Items, webSearchItem{
			Title:   item.Title,
			URL:     item.URL,
			Date:    date,
			Snippet: item.Description,
		})
	}
	return out, nil
}

// siteOperators turns a domain filter into search-engine site: operators.
func siteOperators(domains []string) string {
	switch len(domains) {
	case 0:
		return ""
	case 1:
		return " site:" + domains[0]
	}
	parts := make([]string, len(domains))
	for i, d := range domains {
		parts[i] = "site:" + d
	}
	return " (" + strings.Join(parts, " OR ") + ")"
}

// doSearchRequest runs req and returns the body of a 200 response. Any other
// status is an error so web_search can fall back to the next engine.
func doSearchRequest(client *http.Client, req *http.Request) ([]byte, error) {
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("request failed: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 5*1024*1024))
	if err != nil {
		return nil, fmt.Errorf("read response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		msg := strings.TrimSpace(string(body))
		if len(msg) > 300 {
			msg = msg[:300] + "..."
		}
		return nil, fmt.Errorf("HTTP %d: %s", resp.StatusCode, msg)
	}
	return body, nil
}
