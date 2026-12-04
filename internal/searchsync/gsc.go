package searchsync

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
)

const (
	gscBaseURL           = "https://www.googleapis.com"
	gscTokenURL          = "https://oauth2.googleapis.com/token"
	gscOAuthFailureLimit = 4 << 10
	gscMaxRows           = 100_000
	gscMaxPages          = 128
)

// GSCMaxWindowDays bounds an inclusive collection window.
const GSCMaxWindowDays = 62

var gscDomain = regexp.MustCompile(`(?i)^(?:[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$`)

type GSCCredentials struct {
	ClientID     string `json:"client_id"`
	ClientSecret string `json:"client_secret"`
	RefreshToken string `json:"refresh_token"`
}

type GSCClient struct {
	http                *http.Client
	base, tokenEndpoint string
	credentials         GSCCredentials
	pageSize            int
}

func NewGSC(credentials GSCCredentials, options HTTPOptions) (*GSCClient, error) {
	if !validSecret(credentials.ClientID, 1024) || !validSecret(credentials.ClientSecret, 4096) ||
		!validSecret(credentials.RefreshToken, 8192) {
		return nil, &ProviderError{Code: "gsc_credentials_invalid"}
	}
	base, err := providerEndpoint(options.BaseURL, gscBaseURL)
	if err != nil {
		return nil, err
	}
	token, err := providerEndpoint(options.TokenURL, gscTokenURL)
	if err != nil {
		return nil, err
	}
	pageSize := options.PageSize
	if pageSize == 0 {
		pageSize = 5000
	}
	if pageSize < 1 || pageSize > 25000 {
		return nil, &ProviderError{Code: "gsc_page_size_invalid"}
	}
	return &GSCClient{http: providerHTTPClient(options), base: base, tokenEndpoint: token, credentials: credentials, pageSize: pageSize}, nil
}

// GSCRequest uses inclusive dates in Search Console's Pacific calendar.
// An empty path list requests the site's own origin, never other hosts on a
// domain property. An explicit path list restricts the provider query itself.
type GSCRequest struct {
	SiteResearch bool     `json:"site_research,omitempty"`
	Property     string   `json:"property"`
	Origin       string   `json:"origin"`
	StartDate    string   `json:"start_date"`
	EndDate      string   `json:"end_date"`
	Paths        []string `json:"paths,omitempty"`
}

const (
	GSCFinal      = "final"
	GSCEmpty      = "empty"
	GSCIncomplete = "incomplete"
	GSCNoData     = "no_data"
)

type GSCDay struct {
	Day   string `json:"day"`
	State string `json:"state"`
}

type GSCRow struct {
	Day         string  `json:"day"`
	Page        string  `json:"page"`
	Query       string  `json:"query,omitempty"`
	Clicks      int64   `json:"clicks"`
	Impressions int64   `json:"impressions"`
	Position    float64 `json:"position"`
}

type GSCResult struct {
	Coverage            []GSCDay  `json:"coverage"`
	URLRows             []GSCRow  `json:"url_rows"`
	QueryRows           []GSCRow  `json:"query_rows"`
	FirstIncompleteDate string    `json:"first_incomplete_date,omitempty"`
	ObservedAt          time.Time `json:"observed_at"`
	URLAggregation      string    `json:"url_aggregation"`
	QueryAggregation    string    `json:"query_aggregation"`
	Complete            bool      `json:"complete"`
}

type gscResponse struct {
	Aggregation string `json:"responseAggregationType"`
	Metadata    struct {
		FirstIncompleteDate string `json:"first_incomplete_date"`
	} `json:"metadata"`
	Rows []gscRawRow `json:"rows"`
}

type gscRawRow struct {
	Keys        []string `json:"keys"`
	Clicks      *float64 `json:"clicks"`
	Impressions *float64 `json:"impressions"`
	Position    *float64 `json:"position"`
}

type gscQuery struct {
	StartDate   string   `json:"startDate"`
	EndDate     string   `json:"endDate"`
	Type        string   `json:"type"`
	Dimensions  []string `json:"dimensions"`
	DataState   string   `json:"dataState"`
	Aggregation string   `json:"aggregationType"`
	RowLimit    int      `json:"rowLimit"`
	StartRow    int      `json:"startRow"`
	Filters     []struct {
		Filters []gscFilter `json:"filters"`
	} `json:"dimensionFilterGroups,omitempty"`
}

type gscFilter struct {
	Dimension  string `json:"dimension"`
	Operator   string `json:"operator"`
	Expression string `json:"expression"`
}

// ValidateGSCProperty verifies the relationship between a configured site and
// a domain or canonical URL-prefix property before any Google request.
func ValidateGSCProperty(property, origin string) error {
	site, ok := gscPageURL(origin)
	if !ok || gscPath(site) != "/" || !validSecret(property, 2048) {
		return &ProviderError{Code: "gsc_property_invalid"}
	}
	if domain, domainProperty := strings.CutPrefix(property, "sc-domain:"); domainProperty {
		host := strings.ToLower(site.Hostname())
		domain = strings.ToLower(domain)
		if !gscDomain.MatchString(domain) || net.ParseIP(domain) != nil ||
			host != domain && !strings.HasSuffix(host, "."+domain) {
			return &ProviderError{Code: "gsc_property_out_of_scope"}
		}
		return nil
	}
	prefix, ok := gscPageURL(property)
	if !ok || !sameGSCOrigin(site, prefix) {
		return &ProviderError{Code: "gsc_property_out_of_scope"}
	}
	return nil
}

func gscPageURL(value string) (*url.URL, bool) {
	u, err := url.Parse(value)
	if err != nil || len(value) > 2048 || u.Hostname() == "" || u.User != nil ||
		(u.Scheme != "https" && u.Scheme != "http") || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return nil, false
	}
	p := gscPath(u)
	encoded := strings.ToLower(u.EscapedPath())
	return u, !strings.ContainsFunc(p, unicode.IsControl) && !strings.ContainsAny(p, "\\?#") &&
		!strings.Contains(encoded, "%2f") && !strings.Contains(encoded, "%5c") && !strings.Contains(encoded, "%25") &&
		(p == "/" || path.Clean(p) == strings.TrimSuffix(p, "/"))
}

func gscPath(u *url.URL) string {
	if u.Path == "" {
		return "/"
	}
	return u.Path
}

func sameGSCOrigin(a, b *url.URL) bool {
	return a.Scheme == b.Scheme && strings.EqualFold(a.Host, b.Host)
}

func (c *GSCClient) accessToken(ctx context.Context) (string, error) {
	body := url.Values{
		"grant_type":    {"refresh_token"},
		"client_id":     {c.credentials.ClientID},
		"client_secret": {c.credentials.ClientSecret},
		"refresh_token": {c.credentials.RefreshToken},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.tokenEndpoint, strings.NewReader(body.Encode()))
	if err != nil {
		return "", &ProviderError{Code: "gsc_oauth_request_invalid"}
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	var response struct {
		AccessToken string `json:"access_token"`
		TokenType   string `json:"token_type"`
	}
	if err := providerDecodeWithRejection(ctx, c.http, req, "gsc_oauth", false, &response, gscOAuthRejection); err != nil {
		return "", err
	}
	if !validSecret(response.AccessToken, 8192) || (response.TokenType != "" && !strings.EqualFold(response.TokenType, "bearer")) {
		return "", &ProviderError{Code: "gsc_oauth_invalid_response"}
	}
	return response.AccessToken, nil
}

func gscOAuthRejection(res *http.Response) error {
	fallback := providerHTTPError("gsc_oauth", false, res.StatusCode)
	switch res.StatusCode {
	case http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden:
	default:
		return fallback
	}
	if res.ContentLength > gscOAuthFailureLimit {
		return fallback
	}
	body, err := io.ReadAll(io.LimitReader(res.Body, gscOAuthFailureLimit+1))
	if err != nil || len(body) > gscOAuthFailureLimit {
		return fallback
	}
	// Only known error identifiers become public reason codes. Descriptions
	// and other upstream fields may contain credential material.
	var failure struct {
		Code    string `json:"error"`
		Subtype string `json:"error_subtype"`
	}
	if json.Unmarshal(body, &failure) != nil {
		return fallback
	}
	var code string
	switch failure.Code {
	case "invalid_grant":
		code = "gsc_oauth_invalid_grant"
		if failure.Subtype == "invalid_rapt" {
			code = "gsc_oauth_policy_denied"
		}
	case "invalid_client", "deleted_client", "unauthorized_client":
		code = "gsc_oauth_invalid_client"
	case "invalid_scope":
		code = "gsc_oauth_invalid_scope"
	case "admin_policy_enforced", "org_internal":
		code = "gsc_oauth_policy_denied"
	case "invalid_request", "unsupported_grant_type":
		code = "gsc_oauth_invalid_request"
	default:
		return fallback
	}
	return &ProviderError{Code: code, HTTPStatus: res.StatusCode}
}

// VerifyProperty checks the provider's current permission for this exact
// property. A credential alone does not turn a connection into a verified one.
func (c *GSCClient) VerifyProperty(ctx context.Context, property, origin string) error {
	if err := ValidateGSCProperty(property, origin); err != nil {
		return err
	}
	token, err := c.accessToken(ctx)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.siteURL(property), nil)
	if err != nil {
		return &ProviderError{Code: "gsc_property_invalid"}
	}
	req.Header.Set("Authorization", "Bearer "+token)
	var response struct {
		SiteURL    string `json:"siteUrl"`
		Permission string `json:"permissionLevel"`
	}
	if err := providerDecode(ctx, c.http, req, "gsc", false, &response); err != nil {
		if e, ok := err.(*ProviderError); ok && (e.HTTPStatus == http.StatusForbidden || e.HTTPStatus == http.StatusNotFound) {
			e.Code = "gsc_property_denied"
		}
		return err
	}
	if response.SiteURL != property || !slices.Contains([]string{"siteOwner", "siteFullUser", "siteRestrictedUser"}, response.Permission) {
		return &ProviderError{Code: "gsc_property_denied"}
	}
	return nil
}

func (c *GSCClient) siteURL(property string) string {
	return c.base + "/webmasters/v3/sites/" + url.PathEscape(property)
}

// Search reads one set of finalized day/page aggregates and an independent
// set of reported queries. Query rows can be suppressed and never stand in for
// the page totals. Return with an error means the result cannot be published.
func (c *GSCClient) Search(ctx context.Context, request GSCRequest) (GSCResult, error) {
	start, errStart := time.Parse(time.DateOnly, request.StartDate)
	end, errEnd := time.Parse(time.DateOnly, request.EndDate)
	if errStart != nil || errEnd != nil || end.Before(start) || end.Sub(start) >= GSCMaxWindowDays*24*time.Hour {
		return GSCResult{}, &ProviderError{Code: "gsc_window_invalid"}
	}
	scope, err := newGSCPageScope(request)
	if err != nil {
		return GSCResult{}, err
	}
	token, err := c.accessToken(ctx)
	if err != nil {
		return GSCResult{}, err
	}
	endpoint := c.siteURL(request.Property) + "/searchAnalytics/query"
	coverage, err := c.query(ctx, endpoint, token, gscQuery{
		StartDate: request.StartDate, EndDate: request.EndDate, Type: "web",
		Dimensions: []string{"date"}, DataState: "all", Aggregation: "byProperty", RowLimit: GSCMaxWindowDays,
	})
	if err != nil {
		return GSCResult{}, err
	}
	result := GSCResult{
		FirstIncompleteDate: coverage.Metadata.FirstIncompleteDate,
		Coverage:            []GSCDay{},
		URLRows:             []GSCRow{},
		QueryRows:           []GSCRow{},
		URLAggregation:      "byPage",
		QueryAggregation:    "byPage_reported_queries",
	}
	if result.FirstIncompleteDate != "" && !gscDateWithin(result.FirstIncompleteDate, request.StartDate, request.EndDate) ||
		coverage.Aggregation != "byProperty" && coverage.Aggregation != "" {
		return GSCResult{}, &ProviderError{Code: "gsc_invalid_coverage"}
	}
	daysReported := make(map[string]bool, len(coverage.Rows))
	for _, row := range coverage.Rows {
		if len(row.Keys) != 1 || !gscDateWithin(row.Keys[0], request.StartDate, request.EndDate) || daysReported[row.Keys[0]] {
			return GSCResult{}, &ProviderError{Code: "gsc_invalid_coverage"}
		}
		daysReported[row.Keys[0]] = true
	}
	result.Complete = true
	for date := start; !date.After(end); date = date.AddDate(0, 0, 1) {
		key := date.Format(time.DateOnly)
		if result.FirstIncompleteDate != "" && key >= result.FirstIncompleteDate {
			result.Complete = false
			result.Coverage = append(result.Coverage, GSCDay{Day: key, State: GSCIncomplete})
			continue
		}
		if !daysReported[key] {
			result.Complete = false
			result.Coverage = append(result.Coverage, GSCDay{Day: key, State: GSCNoData})
			continue
		}
		pages, err := c.pageRows(ctx, endpoint, token, key, scope, false)
		if err != nil {
			result.Complete = false
			return result, err
		}
		result.URLRows = append(result.URLRows, pages...)
		queries, err := c.pageRows(ctx, endpoint, token, key, scope, true)
		if err != nil {
			result.Complete = false
			return result, err
		}
		result.QueryRows = append(result.QueryRows, queries...)
		if len(result.URLRows)+len(result.QueryRows) > gscMaxRows {
			result.Complete = false
			return result, &ProviderError{Code: "gsc_row_limit"}
		}
		state := GSCFinal
		if len(pages) == 0 && len(queries) == 0 {
			state = GSCEmpty
		}
		result.Coverage = append(result.Coverage, GSCDay{Day: key, State: state})
	}
	result.ObservedAt = time.Now().UTC()
	return result, nil
}

func gscDateWithin(day, start, end string) bool {
	_, err := time.Parse(time.DateOnly, day)
	return err == nil && day >= start && day <= end
}

type gscPageScope struct {
	prefix     string
	origin     *url.URL
	paths      map[string]bool
	expression string
}

const GSCNoPathCoverage = "gsc_scope_no_intersection"

// ScopeGSCPaths selects the exact requested paths covered by a verified
// property. A disjoint request never widens to a property-wide query.
func ScopeGSCPaths(property, siteOrigin string, paths []string) ([]string, error) {
	if err := ValidateGSCProperty(property, siteOrigin); err != nil {
		return nil, err
	}
	var propertyPrefix string
	if prefix, ok := gscPageURL(property); ok {
		if p := gscPath(prefix); p != "/" {
			propertyPrefix = p
		}
	}
	if len(paths) == 0 {
		if propertyPrefix != "" {
			return nil, &ProviderError{Code: "gsc_property_requires_paths"}
		}
		return nil, nil
	}
	origin, _ := gscPageURL(siteOrigin)
	base := origin.Scheme + "://" + origin.Host
	covered := make([]string, 0, len(paths))
	for _, p := range paths {
		parsed, ok := gscPageURL(base + p)
		if !ok || !strings.HasPrefix(p, "/") || !sameGSCOrigin(origin, parsed) {
			return nil, &ProviderError{Code: "gsc_path_out_of_scope"}
		}
		if inGSCPrefix(gscPath(parsed), propertyPrefix) {
			covered = append(covered, p)
		}
	}
	if len(covered) == 0 {
		return nil, &ProviderError{Code: GSCNoPathCoverage}
	}
	return covered, nil
}

func newGSCPageScope(request GSCRequest) (gscPageScope, error) {
	if request.SiteResearch {
		if len(request.Paths) != 0 || ValidateGSCProperty(request.Property, request.Origin) != nil {
			return gscPageScope{}, &ProviderError{Code: "gsc_property_out_of_scope"}
		}
		origin, _ := gscPageURL(request.Origin)
		base := regexp.QuoteMeta(origin.Scheme + "://" + origin.Host)
		scope := gscPageScope{origin: origin, expression: "^" + base + "(/|$)"}
		if property, ok := gscPageURL(request.Property); ok && gscPath(property) != "/" {
			scope.prefix = gscPath(property)
			scope.expression = "^" + base + regexp.QuoteMeta(property.EscapedPath())
			if !strings.HasSuffix(property.EscapedPath(), "/") {
				scope.expression += "(/|$)"
			}
		}
		return scope, nil
	}
	paths, err := ScopeGSCPaths(request.Property, request.Origin, request.Paths)
	if err != nil {
		return gscPageScope{}, err
	}
	origin, _ := gscPageURL(request.Origin)
	scope := gscPageScope{origin: origin, paths: make(map[string]bool, len(paths))}
	base := origin.Scheme + "://" + origin.Host
	if len(paths) == 0 {
		scope.expression = "^" + regexp.QuoteMeta(base) + "(/|$)"
		return scope, nil
	}
	terms := make([]string, 0, len(paths))
	for _, p := range paths {
		parsed, _ := gscPageURL(base + p)
		if scope.paths[gscPath(parsed)] {
			continue
		}
		scope.paths[gscPath(parsed)] = true
		terms = append(terms, regexp.QuoteMeta(parsed.EscapedPath()))
		if gscPath(parsed) != parsed.EscapedPath() && !strings.Contains(gscPath(parsed), "%") {
			terms = append(terms, regexp.QuoteMeta(gscPath(parsed)))
		}
	}
	scope.expression = "^" + regexp.QuoteMeta(base) + "(" + strings.Join(terms, "|") + ")$"
	if len(scope.expression) > 4096 {
		return gscPageScope{}, &ProviderError{Code: "gsc_filter_limit"}
	}
	return scope, nil
}

func inGSCPrefix(page, prefix string) bool {
	if prefix == "" {
		return true
	}
	if strings.HasSuffix(prefix, "/") {
		return strings.HasPrefix(page, prefix)
	}
	return page == prefix || strings.HasPrefix(page, prefix+"/")
}

func (s gscPageScope) allows(value string) bool {
	page, ok := gscPageURL(value)
	return ok && sameGSCOrigin(s.origin, page) && inGSCPrefix(gscPath(page), s.prefix) && (len(s.paths) == 0 || s.paths[gscPath(page)])
}

func (c *GSCClient) pageRows(ctx context.Context, endpoint, token, date string, scope gscPageScope, detail bool) ([]GSCRow, error) {
	query := gscQuery{
		StartDate: date, EndDate: date, Type: "web",
		Dimensions: []string{"page"}, DataState: "final", Aggregation: "auto", RowLimit: c.pageSize,
	}
	if detail {
		query.Dimensions = append(query.Dimensions, "query")
	}
	query.Filters = []struct {
		Filters []gscFilter `json:"filters"`
	}{{Filters: []gscFilter{{Dimension: "page", Operator: "includingRegex", Expression: scope.expression}}}}
	rows := make([]GSCRow, 0)
	seen := map[[2]string]bool{}
	for page := 0; page < gscMaxPages && query.StartRow <= gscMaxRows; page++ {
		reply, err := c.query(ctx, endpoint, token, query)
		if err != nil {
			return nil, err
		}
		if len(reply.Rows) > query.RowLimit || len(reply.Rows) != 0 && reply.Aggregation != "byPage" {
			return nil, &ProviderError{Code: "gsc_invalid_page"}
		}
		for _, raw := range reply.Rows {
			if len(raw.Keys) != len(query.Dimensions) || !scope.allows(raw.Keys[0]) ||
				raw.Clicks == nil || raw.Impressions == nil || raw.Position == nil ||
				!gscWholeCount(*raw.Clicks) || !gscWholeCount(*raw.Impressions) ||
				*raw.Impressions == 0 || *raw.Clicks > *raw.Impressions || *raw.Position < 1 {
				return nil, &ProviderError{Code: "gsc_invalid_row"}
			}
			row := GSCRow{Day: date, Page: raw.Keys[0], Clicks: int64(*raw.Clicks),
				Impressions: int64(*raw.Impressions), Position: *raw.Position}
			if detail {
				row.Query = raw.Keys[1]
				if !validSecret(row.Query, 4096) {
					return nil, &ProviderError{Code: "gsc_invalid_row"}
				}
			}
			key := [2]string{row.Page, row.Query}
			if seen[key] {
				return nil, &ProviderError{Code: "gsc_duplicate_row"}
			}
			seen[key] = true
			rows = append(rows, row)
		}
		if len(reply.Rows) < query.RowLimit {
			return rows, nil
		}
		query.StartRow += query.RowLimit
	}
	return nil, &ProviderError{Code: "gsc_row_limit"}
}

func gscWholeCount(value float64) bool {
	return value >= 0 && value <= 1<<53 && math.Trunc(value) == value
}

func (c *GSCClient) query(ctx context.Context, endpoint, token string, query gscQuery) (gscResponse, error) {
	body, err := json.Marshal(query)
	if err != nil {
		return gscResponse{}, &ProviderError{Code: "gsc_query_invalid"}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return gscResponse{}, &ProviderError{Code: "gsc_query_invalid"}
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	var reply gscResponse
	if err := providerDecode(ctx, c.http, req, "gsc", false, &reply); err != nil {
		if e, ok := err.(*ProviderError); ok && e.HTTPStatus == http.StatusForbidden {
			e.Code = "gsc_property_denied"
		}
		return gscResponse{}, err
	}
	if reply.Aggregation == "" && reply.Rows == nil {
		return gscResponse{}, &ProviderError{Code: "gsc_invalid_response"}
	}
	return reply, nil
}
