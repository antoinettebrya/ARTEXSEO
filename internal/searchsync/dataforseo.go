package searchsync

import (
	"bytes"
	"context"
	"encoding/json"
	"math/big"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	dataForSEOBase       = "https://api.dataforseo.com"
	keywordMetricsPath   = "/v3/keywords_data/google_ads/search_volume/live"
	keywordSuggestPath   = "/v3/dataforseo_labs/google/keyword_suggestions/live"
	organicSERPPath      = "/v3/serp/google/organic/live/regular"
	dataForSEOVerifyPath = "/v3/appendix/user_data"
	keywordSuggestLimit  = 25
)

var (
	marketLanguage = regexp.MustCompile(`^[A-Za-z]{2,8}(?:[-_][A-Za-z]{2,8})?$`)
	marketTaskID   = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)
	serpItemType   = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)
)

type DataForSEOCredentials struct {
	Login    string `json:"login"`
	Password string `json:"password"`
}

type DataForSEOClient struct {
	http        *http.Client
	base        string
	credentials DataForSEOCredentials
}

func NewDataForSEO(credentials DataForSEOCredentials, options HTTPOptions) (*DataForSEOClient, error) {
	if !validSecret(credentials.Login, 512) || strings.Contains(credentials.Login, ":") ||
		!validSecret(credentials.Password, 8192) {
		return nil, &ProviderError{Code: "dataforseo_credentials_invalid"}
	}
	base, err := providerEndpoint(options.BaseURL, dataForSEOBase)
	if err != nil {
		return nil, err
	}
	return &DataForSEOClient{http: providerHTTPClient(options), base: base, credentials: credentials}, nil
}

type MarketScope struct {
	LocationCode int    `json:"location_code"`
	LanguageCode string `json:"language_code"`
	Device       string `json:"device"`
	SearchEngine string `json:"search_engine"`
}

// ValidateMarketScope validates the supported explicit provider dimensions.
// The application uses the same dimensions for cache keys and outbound requests.
func ValidateMarketScope(scope MarketScope) error {
	if scope.LocationCode <= 0 || !marketLanguage.MatchString(scope.LanguageCode) ||
		scope.Device != "desktop" && scope.Device != "mobile" || scope.SearchEngine != "google" {
		return &ProviderError{Code: "dataforseo_scope_invalid"}
	}
	return nil
}

type KeywordMetric struct {
	Keyword          string   `json:"keyword"`
	SearchVolume     *int64   `json:"search_volume"`
	Competition      *float64 `json:"competition,omitempty"`
	CompetitionLevel string   `json:"competition_level,omitempty"`
	CPC              *float64 `json:"cpc,omitempty"`
}

type SERPItem struct {
	Type        string `json:"type"`
	Rank        int    `json:"rank"`
	URL         string `json:"url"`
	Domain      string `json:"domain"`
	Title       string `json:"title"`
	Description string `json:"description,omitempty"`
}

type MarketResult struct {
	TaskID            string          `json:"task_id"`
	TaskStatus        int             `json:"task_status"`
	CostMicros        *int64          `json:"cost_micro_usd"`
	State             string          `json:"state"`
	Scope             MarketScope     `json:"scope"`
	AggregationDevice string          `json:"aggregation_device"`
	ObservedAt        time.Time       `json:"observed_at"`
	Keywords          []KeywordMetric `json:"keywords,omitempty"`
	SERP              []SERPItem      `json:"serp,omitempty"`
	SERPCounts        map[string]int  `json:"serp_counts,omitempty"`
	MissingKeywords   []string        `json:"missing_keywords,omitempty"`
}

type marketTask struct {
	ID          string          `json:"id"`
	Status      int             `json:"status_code"`
	Cost        *json.Number    `json:"cost"`
	ResultCount *int            `json:"result_count"`
	Result      json.RawMessage `json:"result"`
}

type marketEnvelope struct {
	Status     int          `json:"status_code"`
	Cost       *json.Number `json:"cost"`
	TasksCount *int         `json:"tasks_count"`
	TasksError int          `json:"tasks_error"`
	Tasks      []marketTask `json:"tasks"`
}

type marketLocale struct {
	LocationCode int    `json:"location_code"`
	LanguageCode string `json:"language_code"`
}

func (s MarketScope) locale() marketLocale {
	return marketLocale{LocationCode: s.LocationCode, LanguageCode: s.LanguageCode}
}

func (l marketLocale) matches(scope MarketScope) bool {
	return (l.LocationCode == 0 || l.LocationCode == scope.LocationCode) &&
		(l.LanguageCode == "" || strings.EqualFold(l.LanguageCode, scope.LanguageCode))
}

// Verify uses a free account endpoint. It parses only the identity required
// to verify this credential and does not save the account response.
func (c *DataForSEOClient) Verify(ctx context.Context) error {
	_, rows, err := c.call(ctx, dataForSEOVerifyPath, nil)
	if err != nil {
		return err
	}
	var account struct {
		Login string `json:"login"`
	}
	if len(rows) != 1 || json.Unmarshal(rows[0], &account) != nil || !strings.EqualFold(account.Login, c.credentials.Login) {
		return &ProviderError{Code: "dataforseo_identity_mismatch"}
	}
	return nil
}

func normalizeKeyword(value string, maxChars int) (string, bool) {
	if !utf8.ValidString(value) || strings.ContainsFunc(value, unicode.IsControl) {
		return "", false
	}
	text := strings.ToLower(strings.Join(strings.Fields(value), " "))
	return text, text != "" && utf8.RuneCountInString(text) <= maxChars
}

// KeywordMetrics queries one Google Ads live task and distinguishes omitted
// observations from an actual, reported zero search volume.
func (c *DataForSEOClient) KeywordMetrics(ctx context.Context, scope MarketScope, keywords []string) (MarketResult, error) {
	if err := ValidateMarketScope(scope); err != nil {
		return MarketResult{}, err
	}
	if len(keywords) < 1 || len(keywords) > 1000 {
		return MarketResult{}, &ProviderError{Code: "dataforseo_keywords_invalid"}
	}
	keywordsWanted := make(map[string]bool, len(keywords))
	terms := make([]string, 0, len(keywords))
	for _, keyword := range keywords {
		term, valid := normalizeKeyword(keyword, 80)
		if !valid || len(strings.Fields(term)) > 10 {
			return MarketResult{}, &ProviderError{Code: "dataforseo_keywords_invalid"}
		}
		if !keywordsWanted[term] {
			keywordsWanted[term] = true
			terms = append(terms, term)
		}
	}
	params := struct {
		marketLocale
		Keywords []string `json:"keywords"`
	}{marketLocale: scope.locale(), Keywords: terms}
	result, rows, err := c.call(ctx, keywordMetricsPath, params)
	result.Scope, result.AggregationDevice = scope, "all"
	if err != nil {
		return result, err
	}
	seen := make(map[string]bool, len(rows))
	for _, raw := range rows {
		var item struct {
			marketLocale
			Keyword          string   `json:"keyword"`
			SearchVolume     *int64   `json:"search_volume"`
			Competition      *int     `json:"competition_index"`
			CompetitionLevel string   `json:"competition"`
			CPC              *float64 `json:"cpc"`
		}
		if json.Unmarshal(raw, &item) != nil || !item.matches(scope) {
			return result, invalidMarketResult(result)
		}
		term, valid := normalizeKeyword(item.Keyword, 80)
		metric := KeywordMetric{Keyword: term, SearchVolume: item.SearchVolume, CPC: item.CPC,
			CompetitionLevel: competitionLevel(item.CompetitionLevel)}
		if item.Competition != nil {
			competition := float64(*item.Competition) / 100
			metric.Competition = &competition
		}
		if !valid || !keywordsWanted[term] || seen[term] || !validKeywordMetric(metric) {
			return result, invalidMarketResult(result)
		}
		result.Keywords = append(result.Keywords, metric)
		seen[term] = true
	}
	for _, term := range terms {
		if !seen[term] {
			result.MissingKeywords = append(result.MissingKeywords, term)
		}
	}
	if len(result.Keywords) != 0 {
		result.State = "ready"
	}
	return result, nil
}

func validKeywordMetric(metric KeywordMetric) bool {
	return (metric.SearchVolume == nil || *metric.SearchVolume >= 0) &&
		(metric.CPC == nil || *metric.CPC >= 0) &&
		(metric.Competition == nil || *metric.Competition >= 0 && *metric.Competition <= 1)
}

func competitionLevel(level string) string {
	switch level {
	case "LOW", "MEDIUM", "HIGH":
		return level
	}
	return ""
}

// KeywordSuggestions requests a bounded set of market seed expansions. These
// observations are site-level market evidence and do not describe a site's URL.
func (c *DataForSEOClient) KeywordSuggestions(ctx context.Context, scope MarketScope, seed string) (MarketResult, error) {
	if err := ValidateMarketScope(scope); err != nil {
		return MarketResult{}, err
	}
	seed, valid := normalizeKeyword(seed, 200)
	if !valid {
		return MarketResult{}, &ProviderError{Code: "dataforseo_keyword_invalid"}
	}
	params := struct {
		marketLocale
		Keyword string `json:"keyword"`
		Limit   int    `json:"limit"`
	}{marketLocale: scope.locale(), Keyword: seed, Limit: keywordSuggestLimit}
	result, rows, err := c.call(ctx, keywordSuggestPath, params)
	result.Scope, result.AggregationDevice = scope, "all"
	if err != nil {
		return result, err
	}
	if len(rows) == 0 {
		return result, nil
	}
	var payload struct {
		marketLocale
		Seed  string `json:"seed_keyword"`
		Items []struct {
			marketLocale
			Keyword string `json:"keyword"`
			Info    struct {
				SearchVolume     *int64   `json:"search_volume"`
				Competition      *float64 `json:"competition"`
				CompetitionLevel string   `json:"competition_level"`
				CPC              *float64 `json:"cpc"`
			} `json:"keyword_info"`
		} `json:"items"`
	}
	if len(rows) != 1 || json.Unmarshal(rows[0], &payload) != nil || !payload.matches(scope) ||
		!matchesMarketKeyword(payload.Seed, seed) || len(payload.Items) > keywordSuggestLimit {
		return result, invalidMarketResult(result)
	}
	seen := make(map[string]bool, len(payload.Items))
	for _, item := range payload.Items {
		term, valid := normalizeKeyword(item.Keyword, 200)
		metric := KeywordMetric{Keyword: term, SearchVolume: item.Info.SearchVolume, CPC: item.Info.CPC,
			Competition: item.Info.Competition, CompetitionLevel: competitionLevel(item.Info.CompetitionLevel)}
		if !valid || !item.matches(scope) || !validKeywordMetric(metric) {
			return result, invalidMarketResult(result)
		}
		if !seen[term] {
			result.Keywords = append(result.Keywords, metric)
			seen[term] = true
		}
	}
	if len(result.Keywords) != 0 {
		result.State = "ready"
	}
	return result, nil
}

func matchesMarketKeyword(provided, wanted string) bool {
	if provided == "" {
		return true
	}
	text, valid := normalizeKeyword(provided, 200)
	return valid && text == wanted
}

// OrganicSERP requests the first page for one Google keyword and keeps
// result-type counts and absolute ranks. Only organic items enter evidence.
func (c *DataForSEOClient) OrganicSERP(ctx context.Context, scope MarketScope, keyword string) (MarketResult, error) {
	if err := ValidateMarketScope(scope); err != nil {
		return MarketResult{}, err
	}
	keyword, valid := normalizeKeyword(keyword, 200)
	if !valid {
		return MarketResult{}, &ProviderError{Code: "dataforseo_keyword_invalid"}
	}
	params := struct {
		marketLocale
		Keyword string `json:"keyword"`
		Device  string `json:"device"`
		Depth   int    `json:"depth"`
	}{marketLocale: scope.locale(), Keyword: keyword, Device: scope.Device, Depth: 10}
	result, rows, err := c.call(ctx, organicSERPPath, params)
	result.Scope, result.AggregationDevice = scope, scope.Device
	result.SERPCounts = map[string]int{}
	if err != nil || len(rows) == 0 {
		return result, err
	}
	var payload struct {
		marketLocale
		Keyword string `json:"keyword"`
		Type    string `json:"type"`
		Items   []struct {
			Type        string `json:"type"`
			Rank        int    `json:"rank_absolute"`
			URL         string `json:"url"`
			Domain      string `json:"domain"`
			Title       string `json:"title"`
			Description string `json:"description"`
		} `json:"items"`
	}
	if len(rows) != 1 || json.Unmarshal(rows[0], &payload) != nil || !payload.matches(scope) ||
		!matchesMarketKeyword(payload.Keyword, keyword) || payload.Type != "" && payload.Type != "organic" || len(payload.Items) > 200 {
		return result, invalidMarketResult(result)
	}
	ranks := make(map[int]bool, len(payload.Items))
	for _, item := range payload.Items {
		if !serpItemType.MatchString(item.Type) {
			return result, invalidMarketResult(result)
		}
		result.SERPCounts[item.Type]++
		if item.Type != "organic" {
			continue
		}
		webURL, err := url.Parse(item.URL)
		if err != nil || !validSecret(item.URL, 2048) || webURL.User != nil ||
			(webURL.Scheme != "https" && webURL.Scheme != "http") || webURL.Hostname() == "" ||
			!strings.EqualFold(webURL.Hostname(), item.Domain) || item.Rank < 1 || ranks[item.Rank] {
			return result, invalidMarketResult(result)
		}
		ranks[item.Rank] = true
		result.SERP = append(result.SERP, SERPItem{Type: item.Type, Rank: item.Rank, URL: item.URL,
			Domain: strings.ToLower(item.Domain), Title: providerExcerpt(item.Title, 300),
			Description: providerExcerpt(item.Description, 800)})
	}
	if len(payload.Items) != 0 {
		result.State = "ready"
	}
	return result, nil
}

func providerExcerpt(value string, chars int) string {
	text := strings.Join(strings.Fields(value), " ")
	runes := []rune(text)
	return string(runes[:min(len(runes), chars)])
}

func (c *DataForSEOClient) call(ctx context.Context, resource string, params any) (MarketResult, []json.RawMessage, error) {
	method, paid := http.MethodGet, params != nil
	var data []byte
	if paid {
		var err error
		method = http.MethodPost
		data, err = json.Marshal([]any{params})
		if err != nil {
			return MarketResult{}, nil, &ProviderError{Code: "dataforseo_request_invalid"}
		}
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+resource, bytes.NewReader(data))
	if err != nil {
		return MarketResult{}, nil, &ProviderError{Code: "dataforseo_request_invalid"}
	}
	req.SetBasicAuth(c.credentials.Login, c.credentials.Password)
	req.Header.Set("Content-Type", "application/json")
	var envelope marketEnvelope
	if err := providerDecode(ctx, c.http, req, "dataforseo", paid, &envelope); err != nil {
		return MarketResult{}, nil, err
	}
	if envelope.Status != 20000 {
		return MarketResult{}, nil, marketTaskError(envelope.Status, "", costMicros(envelope.Cost))
	}
	if len(envelope.Tasks) != 1 || envelope.TasksCount != nil && *envelope.TasksCount != len(envelope.Tasks) {
		return MarketResult{}, nil, &ProviderError{Code: "dataforseo_invalid_tasks", HTTPStatus: 200, Unknown: paid, CostMicros: costMicros(envelope.Cost)}
	}
	task := envelope.Tasks[0]
	if !marketTaskID.MatchString(task.ID) {
		return MarketResult{}, nil, &ProviderError{Code: "dataforseo_invalid_task_id", HTTPStatus: 200, Unknown: paid, CostMicros: costMicros(task.Cost)}
	}
	cost := costMicros(task.Cost)
	if task.Cost == nil {
		cost = costMicros(envelope.Cost)
	}
	result := MarketResult{TaskID: task.ID, TaskStatus: task.Status, CostMicros: cost, ObservedAt: time.Now().UTC(), State: "empty"}
	// No Search Results is a documented terminal result, distinct from partial,
	// pending or failed tasks. Its charge remains exactly as reported.
	if paid && task.Status == 40102 {
		return result, nil, nil
	}
	if task.Status != 20000 {
		result.State = "failed"
		return result, nil, marketTaskError(task.Status, task.ID, cost)
	}
	var rows []json.RawMessage
	if envelope.TasksError != 0 || len(task.Result) == 0 || json.Unmarshal(task.Result, &rows) != nil ||
		task.ResultCount != nil && *task.ResultCount != len(rows) {
		return result, nil, invalidMarketResult(result)
	}
	return result, rows, nil
}

func invalidMarketResult(result MarketResult) *ProviderError {
	return &ProviderError{Code: "dataforseo_invalid_result", HTTPStatus: 200, TaskStatus: result.TaskStatus,
		TaskID: result.TaskID, CostMicros: result.CostMicros}
}

func marketTaskError(status int, taskID string, cost *int64) *ProviderError {
	result := &ProviderError{Code: "dataforseo_task_rejected", HTTPStatus: 200,
		TaskStatus: status, TaskID: taskID, CostMicros: cost}
	switch status {
	case 40100, 40104, 40204:
		result.Code = "dataforseo_access_denied"
	case 40200, 40203, 40205, 40206:
		result.Code = "dataforseo_quota_exceeded"
	case 40202, 40209:
		result.Code, result.Retryable = "dataforseo_rate_limited", true
	case 40106:
		result.Code = "dataforseo_partial_result"
	case 40101, 40103, 50301, 50302, 50303:
		result.Code = "dataforseo_task_unavailable"
		result.Retryable = cost != nil && *cost == 0
	case 0, 20100, 40601, 40602, 50000, 50001, 50401:
		result.Code, result.Unknown = "dataforseo_delivery_unknown", true
	}
	return result
}

// Convert USD decimals exactly and round positive sub-micro charges upwards.
// Absent or invalid quotes remain unknown rather than becoming zero.
func costMicros(value *json.Number) *int64 {
	if value == nil || len(value.String()) > 32 {
		return nil
	}
	decimal := value.String()
	if i := strings.IndexAny(decimal, "Ee"); i >= 0 {
		exponent, err := strconv.Atoi(decimal[i+1:])
		if err != nil || exponent < -18 || exponent > 18 {
			return nil
		}
	}
	micros, ok := new(big.Rat).SetString(decimal)
	if !ok || micros.Sign() < 0 {
		return nil
	}
	micros.Mul(micros, big.NewRat(1_000_000, 1))
	remainder := new(big.Int)
	whole, _ := new(big.Int).QuoRem(micros.Num(), micros.Denom(), remainder)
	if remainder.Sign() > 0 {
		whole.Add(whole, big.NewInt(1))
	}
	if !whole.IsInt64() {
		return nil
	}
	result := whole.Int64()
	return &result
}
