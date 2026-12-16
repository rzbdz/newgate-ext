package claudecode

// Search backends for Claude Code's WebSearch side-query.
//
// Claude Code executes WebSearch by making a separate Anthropic Messages request whose only
// tool is the server-side {"type":"web_search_20250305","name":"web_search"} (measured on
// 2.1.348, 2026-12-16). Upstreams that implement that server tool answer with
// server_tool_use + web_search_tool_result blocks; most aggregator/third-party upstreams
// ignore it and answer plain text, so the client shows no results at all.
//
// The default fix is a local search backend that answers the side-query in the upstream's
// place. Bing RSS is the default because it needs no API key and answered reliably from
// the test host with a browser User-Agent (Google's HTML endpoint is a JS wall; DuckDuckGo
// and SearXNG instances were blocked or timed out). A keyed provider can be selected with
// `newgate websearch backend google|serper|tavily|brave`; the keys come from environment
// variables so they never land in state.json.
//
// Every backend returns a normalized []searchResult and domain filtering is applied here
// once, so allowed_domains/blocked_domains behave the same regardless of provider.

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/rzbdz/newgate-ext/lib/httpx"
	i18n "github.com/rzbdz/newgate/lib/i18n"
)

// searchResult is one normalized result from any backend.
type searchResult struct {
	Title   string `json:"title"`
	URL     string `json:"url"`
	Snippet string `json:"snippet"`
	Date    string `json:"date,omitempty"`
}

// searchBackend is the pluggable provider interface.
type searchBackend interface {
	Name() string
	Search(ctx context.Context, query string, max int) ([]searchResult, error)
}

const (
	defaultWebSearchBackend = "bing"
	defaultWebSearchResults = 8
	webSearchHTTPTimeout    = 15 * time.Second
	// bingLang forces English result pages: the default host is cn.bing.com and without this
	// it answers mostly Chinese sites even for English queries.
	bingDefaultEndpoint = "https://www.bing.com/search"
	webSearchUserAgent  = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"
)

// webSearchHTTPClient is a package variable so tests can substitute a transport without
// touching the network (the repo rule: tests do not go out).
var webSearchHTTPClient = &http.Client{
	Timeout:   webSearchHTTPTimeout,
	Transport: httpx.LoopbackAwareTransport(),
}

// webSearchHTTPGet is a small seam for tests that need a fake response.
var webSearchHTTPGet = func(ctx context.Context, req *http.Request) (*http.Response, error) {
	if req.Header.Get("User-Agent") == "" {
		req.Header.Set("User-Agent", webSearchUserAgent)
	}
	if req.Header.Get("Accept-Language") == "" {
		req.Header.Set("Accept-Language", "en-US,en;q=0.9")
	}
	return webSearchHTTPClient.Do(req.WithContext(ctx))
}

// webSearchBackendByName selects a backend. Unknown names fall back to bing (fail-open:
// a typo in a machine-local setting must not break search; status shows what is active).
func webSearchBackendByName(name string) searchBackend {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "google", "google_cse", "google-cse", "cse":
		return googleCSEBackend{}
	case "serper":
		return serperBackend{}
	case "tavily":
		return tavilyBackend{}
	case "brave":
		return braveBackend{}
	default:
		return bingBackend{}
	}
}

// runWebSearch runs a query through the selected backend and applies the client's domain
// filters. The returned error is a user-facing explanation (no secrets).
func runWebSearch(ctx context.Context, backendName, query string, allowed, blocked []string, max int) ([]searchResult, error) {
	if max <= 0 {
		max = defaultWebSearchResults
	}
	backend := webSearchBackendByName(backendName)
	results, err := backend.Search(ctx, query, max)
	if err != nil {
		return nil, err
	}
	results = filterSearchResults(results, allowed, blocked)
	if len(results) > max {
		results = results[:max]
	}
	return results, nil
}

// filterSearchResults keeps only results whose host matches allowed_domains (when given)
// and does not match blocked_domains. Host matching is suffix-aware: "go.dev" matches
// "go.dev" and "pkg.go.dev".
func filterSearchResults(in []searchResult, allowed, blocked []string) []searchResult {
	if len(allowed) == 0 && len(blocked) == 0 {
		return in
	}
	out := make([]searchResult, 0, len(in))
	for _, r := range in {
		host := hostOf(r.URL)
		if host == "" {
			continue
		}
		if len(allowed) > 0 && !hostMatchesAny(host, allowed) {
			continue
		}
		if len(blocked) > 0 && hostMatchesAny(host, blocked) {
			continue
		}
		out = append(out, r)
	}
	return out
}

func hostOf(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return ""
	}
	h := strings.ToLower(u.Hostname())
	return strings.TrimPrefix(h, "www.")
}

func hostMatchesAny(host string, domains []string) bool {
	for _, d := range domains {
		d = strings.ToLower(strings.TrimSpace(d))
		d = strings.TrimPrefix(d, "www.")
		if d == "" {
			continue
		}
		if host == d || strings.HasSuffix(host, "."+d) {
			return true
		}
	}
	return false
}

// ---------- Bing RSS (default, no key) ----------

type bingBackend struct{}

func (bingBackend) Name() string { return "bing" }

// bingEndpoint allows tests (and a private Bing-compatible mirror) to point at a local
// server; empty means the real Bing endpoint.
func bingEndpoint() string {
	if v := strings.TrimSpace(os.Getenv("NEWGATE_WEBSEARCH_BING_ENDPOINT")); v != "" {
		return v
	}
	return bingDefaultEndpoint
}

type bingRSS struct {
	Channel struct {
		Items []struct {
			Title       string `xml:"title"`
			Link        string `xml:"link"`
			Description string `xml:"description"`
			PubDate     string `xml:"pubDate"`
		} `xml:"item"`
	} `xml:"channel"`
}

func (bingBackend) Search(ctx context.Context, query string, max int) ([]searchResult, error) {
	u, err := url.Parse(bingEndpoint())
	if err != nil {
		return nil, i18n.Ef(err, "invalid Bing endpoint: {err}", nil)
	}
	q := u.Query()
	q.Set("q", query)
	q.Set("format", "rss")
	q.Set("ensearch", "1")
	q.Set("setlang", "en-us")
	q.Set("cc", "US")
	q.Set("count", strconv.Itoa(max))
	u.RawQuery = q.Encode()
	req, err := http.NewRequest(http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}
	resp, err := webSearchHTTPGet(ctx, req)
	if err != nil {
		return nil, i18n.Ef(err, "Bing search request failed: {err}", nil)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, i18n.E("Bing search returned HTTP {code}", i18n.A{"code": resp.StatusCode})
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return nil, i18n.Ef(err, "reading Bing search response failed: {err}", nil)
	}
	return parseBingRSS(body)
}

func parseBingRSS(body []byte) ([]searchResult, error) {
	var feed bingRSS
	if err := xml.Unmarshal(body, &feed); err != nil {
		return nil, i18n.Ef(err, "parsing Bing RSS failed: {err}", nil)
	}
	out := make([]searchResult, 0, len(feed.Channel.Items))
	for _, it := range feed.Channel.Items {
		link := strings.TrimSpace(it.Link)
		if link == "" {
			continue
		}
		out = append(out, searchResult{
			Title:   strings.TrimSpace(stripHTML(it.Title)),
			URL:     link,
			Snippet: strings.TrimSpace(stripHTML(it.Description)),
			Date:    strings.TrimSpace(it.PubDate),
		})
	}
	return out, nil
}

var htmlTagRE = regexp.MustCompile(`<[^>]{1,200}>`)

func stripHTML(s string) string {
	s = htmlTagRE.ReplaceAllString(s, "")
	replacer := strings.NewReplacer(
		"&amp;", "&", "&lt;", "<", "&gt;", ">", "&quot;", `"`,
		"&#x27;", "'", "&#39;", "'", "&nbsp;", " ",
	)
	s = replacer.Replace(s)
	return strings.Join(strings.Fields(s), " ")
}

// ---------- keyed backends ----------

// googleCSEBackend uses the Google Custom Search JSON API (the supported way to get Google
// results programmatically; the HTML endpoint serves an empty JS shell).
type googleCSEBackend struct{}

func (googleCSEBackend) Name() string { return "google" }

func (googleCSEBackend) Search(ctx context.Context, query string, max int) ([]searchResult, error) {
	key := strings.TrimSpace(os.Getenv("NEWGATE_WEBSEARCH_GOOGLE_KEY"))
	cx := strings.TrimSpace(os.Getenv("NEWGATE_WEBSEARCH_GOOGLE_CX"))
	if key == "" || cx == "" {
		return nil, i18n.E("Google search needs NEWGATE_WEBSEARCH_GOOGLE_KEY and NEWGATE_WEBSEARCH_GOOGLE_CX", nil)
	}
	q := url.Values{}
	q.Set("key", key)
	q.Set("cx", cx)
	q.Set("q", query)
	q.Set("num", strconv.Itoa(clampMax(max)))
	req, err := http.NewRequest(http.MethodGet, "https://www.googleapis.com/customsearch/v1?"+q.Encode(), nil)
	if err != nil {
		return nil, err
	}
	resp, err := webSearchHTTPGet(ctx, req)
	if err != nil {
		return nil, i18n.Ef(err, "Google search request failed: {err}", nil)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, i18n.E("Google search returned HTTP {code}", i18n.A{"code": resp.StatusCode})
	}
	var doc struct {
		Items []struct {
			Title   string `json:"title"`
			Link    string `json:"link"`
			Snippet string `json:"snippet"`
		} `json:"items"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 2<<20)).Decode(&doc); err != nil {
		return nil, i18n.Ef(err, "parsing Google search response failed: {err}", nil)
	}
	out := make([]searchResult, 0, len(doc.Items))
	for _, it := range doc.Items {
		out = append(out, searchResult{Title: it.Title, URL: it.Link, Snippet: it.Snippet})
	}
	return out, nil
}

type serperBackend struct{}

func (serperBackend) Name() string { return "serper" }

func (serperBackend) Search(ctx context.Context, query string, max int) ([]searchResult, error) {
	key := strings.TrimSpace(os.Getenv("NEWGATE_WEBSEARCH_SERPER_KEY"))
	if key == "" {
		return nil, i18n.E("Serper search needs NEWGATE_WEBSEARCH_SERPER_KEY", nil)
	}
	payload, _ := json.Marshal(map[string]interface{}{"q": query, "num": clampMax(max)})
	req, err := http.NewRequest(http.MethodPost, "https://google.serper.dev/search", strings.NewReader(string(payload)))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-API-KEY", key)
	resp, err := webSearchHTTPGet(ctx, req)
	if err != nil {
		return nil, i18n.Ef(err, "Serper search request failed: {err}", nil)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, i18n.E("Serper search returned HTTP {code}", i18n.A{"code": resp.StatusCode})
	}
	var doc struct {
		Organic []struct {
			Title   string `json:"title"`
			Link    string `json:"link"`
			Snippet string `json:"snippet"`
		} `json:"organic"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 2<<20)).Decode(&doc); err != nil {
		return nil, i18n.Ef(err, "parsing Serper response failed: {err}", nil)
	}
	out := make([]searchResult, 0, len(doc.Organic))
	for _, it := range doc.Organic {
		out = append(out, searchResult{Title: it.Title, URL: it.Link, Snippet: it.Snippet})
	}
	return out, nil
}

type tavilyBackend struct{}

func (tavilyBackend) Name() string { return "tavily" }

func (tavilyBackend) Search(ctx context.Context, query string, max int) ([]searchResult, error) {
	key := strings.TrimSpace(os.Getenv("NEWGATE_WEBSEARCH_TAVILY_KEY"))
	if key == "" {
		return nil, i18n.E("Tavily search needs NEWGATE_WEBSEARCH_TAVILY_KEY", nil)
	}
	payload, _ := json.Marshal(map[string]interface{}{
		"api_key": key, "query": query, "max_results": clampMax(max),
	})
	req, err := http.NewRequest(http.MethodPost, "https://api.tavily.com/search", strings.NewReader(string(payload)))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := webSearchHTTPGet(ctx, req)
	if err != nil {
		return nil, i18n.Ef(err, "Tavily search request failed: {err}", nil)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, i18n.E("Tavily search returned HTTP {code}", i18n.A{"code": resp.StatusCode})
	}
	var doc struct {
		Results []struct {
			Title   string `json:"title"`
			URL     string `json:"url"`
			Content string `json:"content"`
		} `json:"results"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 2<<20)).Decode(&doc); err != nil {
		return nil, i18n.Ef(err, "parsing Tavily response failed: {err}", nil)
	}
	out := make([]searchResult, 0, len(doc.Results))
	for _, it := range doc.Results {
		out = append(out, searchResult{Title: it.Title, URL: it.URL, Snippet: it.Content})
	}
	return out, nil
}

type braveBackend struct{}

func (braveBackend) Name() string { return "brave" }

func (braveBackend) Search(ctx context.Context, query string, max int) ([]searchResult, error) {
	key := strings.TrimSpace(os.Getenv("NEWGATE_WEBSEARCH_BRAVE_KEY"))
	if key == "" {
		return nil, i18n.E("Brave search needs NEWGATE_WEBSEARCH_BRAVE_KEY", nil)
	}
	q := url.Values{}
	q.Set("q", query)
	q.Set("count", strconv.Itoa(clampMax(max)))
	req, err := http.NewRequest(http.MethodGet, "https://api.search.brave.com/res/v1/web/search?"+q.Encode(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("X-Subscription-Token", key)
	resp, err := webSearchHTTPGet(ctx, req)
	if err != nil {
		return nil, i18n.Ef(err, "Brave search request failed: {err}", nil)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, i18n.E("Brave search returned HTTP {code}", i18n.A{"code": resp.StatusCode})
	}
	var doc struct {
		Web struct {
			Results []struct {
				Title       string `json:"title"`
				URL         string `json:"url"`
				Description string `json:"description"`
				Age         string `json:"age"`
			} `json:"results"`
		} `json:"web"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 2<<20)).Decode(&doc); err != nil {
		return nil, i18n.Ef(err, "parsing Brave response failed: {err}", nil)
	}
	out := make([]searchResult, 0, len(doc.Web.Results))
	for _, it := range doc.Web.Results {
		out = append(out, searchResult{Title: it.Title, URL: it.URL, Snippet: it.Description, Date: it.Age})
	}
	return out, nil
}

func clampMax(max int) int {
	if max < 1 {
		return 1
	}
	if max > 10 {
		return 10
	}
	return max
}

// String makes the backend list printable in errors/tests.
func backendNames() []string { return []string{"bing", "google", "serper", "tavily", "brave"} }

var _ = fmt.Sprintf
