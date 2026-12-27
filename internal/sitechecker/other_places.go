package sitechecker

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/publicsuffix"
)

// Globalping runs one request from computers in other countries. It is a free
// and open network: https://globalping.io.

const (
	globalpingBaseURL = "https://api.globalping.io"
	globalpingPoll    = 700 * time.Millisecond
	// The service itself allows 5 to 30 seconds for a request.
	globalpingShortest = 5 * time.Second
	globalpingLongest  = 12 * time.Second
	globalpingRedirect = 3
	globalpingAnswer   = 4 << 20

	placesQuietShort = time.Minute
	placesQuietLong  = time.Hour
	placesErrorText  = 200
)

var (
	errPlacesOff      = errors.New("other places are turned off")
	errPlacesQuiet    = errors.New("the service for other places asked to wait")
	errPlacesPrivate  = errors.New("other places can open only public addresses without a query")
	errPlacesNeedKey  = errors.New("the service for other places wants a key for an address with a path")
	errPlacesNoAnswer = errors.New("no other place answered")
)

// PlaceAnswer says how a site looks from another place.
type PlaceAnswer struct {
	City       string `json:"city"`
	Country    string `json:"country"`
	OK         bool   `json:"ok"`
	StatusCode int    `json:"status_code,omitempty"`
	LatencyMS  int64  `json:"latency_ms,omitempty"`
	Error      string `json:"error,omitempty"`
	// Refused tells that the site turned this place away as a robot or a
	// stranger. That says nothing about the site itself.
	Refused bool `json:"refused,omitempty"`
}

// OtherPlaces asks computers in other countries to open a site.
type OtherPlaces struct {
	client    *http.Client
	baseURL   string
	token     string
	userAgent string
	countries []string
	poll      time.Duration

	mu         sync.Mutex
	quietUntil time.Time
}

// NewOtherPlaces returns nil if the settings turn other places off.
func NewOtherPlaces(cfg Config, policy *NetworkPolicy) *OtherPlaces {
	if len(cfg.OtherPlaces) == 0 {
		return nil
	}
	return &OtherPlaces{
		client:    &http.Client{Transport: NewSecureTransport(cfg, policy), CheckRedirect: policy.CheckRedirect},
		baseURL:   globalpingBaseURL,
		token:     cfg.GlobalpingToken,
		userAgent: cfg.UserAgent,
		countries: cfg.OtherPlaces,
		poll:      globalpingPoll,
	}
}

// canAsk keeps private names and possible secrets at home: anybody who knows
// the number of a measurement can read its address.
func canAskOtherPlaces(address string) bool {
	parsed, err := url.Parse(address)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.User != nil || parsed.RawQuery != "" {
		return false
	}
	host := strings.TrimSuffix(parsed.Hostname(), ".")
	if ip, err := netip.ParseAddr(host); err == nil {
		return ip.IsGlobalUnicast() && !ip.IsPrivate()
	}
	if host, err = domainNames.ToASCII(host); err != nil {
		return false
	}
	suffix, managed := publicsuffix.PublicSuffix(host)
	return host != suffix && (managed || strings.Contains(suffix, "."))
}

// Ask returns one answer for each place that could try. It follows redirects
// as the checks do.
func (p *OtherPlaces) Ask(ctx context.Context, address string, expectedStatus int, timeout time.Duration) ([]PlaceAnswer, error) {
	if p == nil {
		return nil, errPlacesOff
	}
	if !canAskOtherPlaces(address) {
		return nil, errPlacesPrivate
	}
	if p.quiet() {
		return nil, errPlacesQuiet
	}
	places := make([]map[string]any, len(p.countries))
	for index, country := range p.countries {
		// People at home are closer to visitors than servers are, and none of them
		// shares a data center with this program.
		places[index] = map[string]any{"country": country, "tags": []string{"eyeball-network"}}
	}
	var locations any = places
	timeout = min(max(timeout, globalpingShortest), globalpingLongest)
	for hop := 0; ; hop++ {
		measured, err := p.measure(ctx, address, timeout, locations)
		if errors.Is(err, errNoProbes) && hop == 0 {
			for _, place := range places {
				delete(place, "tags")
			}
			measured, err = p.measure(ctx, address, timeout, locations)
		}
		if err != nil {
			return nil, err
		}
		next := measured.redirect(address, expectedStatus)
		if next != "" && slices.ContainsFunc(measured.answers(expectedStatus), func(answer PlaceAnswer) bool { return answer.OK }) {
			next = "" // some places are already where they should be
		}
		if next == "" || hop == globalpingRedirect || !canAskOtherPlaces(next) {
			answers := measured.answers(expectedStatus)
			if len(answers) == 0 || next != "" {
				return nil, errPlacesNoAnswer
			}
			return answers, nil
		}
		// The same computers go on to the next address.
		address, locations = next, measured.ID
	}
}

var errNoProbes = errors.New("no computers in these places")

type globalpingMeasurement struct {
	ID      string `json:"id"`
	Status  string `json:"status"`
	Results []struct {
		Probe struct {
			City    string `json:"city"`
			Country string `json:"country"`
		} `json:"probe"`
		Result struct {
			Status        string         `json:"status"`
			RawOutput     string         `json:"rawOutput"`
			FailureSource string         `json:"failureSource"`
			StatusCode    int            `json:"statusCode"`
			Headers       map[string]any `json:"headers"`
			Timings       struct {
				Total float64 `json:"total"`
			} `json:"timings"`
			TLS *struct {
				Authorized bool   `json:"authorized"`
				Error      string `json:"error"`
			} `json:"tls"`
		} `json:"result"`
	} `json:"results"`
}

func (p *OtherPlaces) measure(ctx context.Context, address string, timeout time.Duration, locations any) (*globalpingMeasurement, error) {
	target, err := url.Parse(address)
	if err != nil {
		return nil, err
	}
	host := strings.TrimSuffix(target.Hostname(), ".")
	if name, err := domainNames.ToASCII(host); err == nil {
		host = name
	}
	request := map[string]any{"method": http.MethodGet}
	// The service treats an address without a path as the main page.
	if path := target.EscapedPath(); path != "" && path != "/" {
		request["path"] = path
	}
	options := map[string]any{"protocol": strings.ToUpper(target.Scheme), "request": request}
	if port, err := strconv.Atoi(target.Port()); err == nil {
		options["port"] = port
	}
	body, err := json.Marshal(map[string]any{
		"type": "http", "target": host, "locations": locations, "timeout": int(timeout / time.Second), "measurementOptions": options,
	})
	if err != nil {
		return nil, err
	}
	var measured globalpingMeasurement
	if err := p.call(ctx, http.MethodPost, "/v1/measurements", body, http.StatusAccepted, &measured); err != nil {
		return nil, err
	}
	if measured.ID == "" {
		return nil, errPlacesNoAnswer
	}
	id := measured.ID
	for {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(p.poll):
		}
		measured = globalpingMeasurement{}
		if err := p.call(ctx, http.MethodGet, "/v1/measurements/"+url.PathEscape(id), nil, http.StatusOK, &measured); err != nil {
			return nil, err
		}
		if measured.Status != "in-progress" {
			measured.ID = id
			return &measured, nil
		}
	}
}

func (p *OtherPlaces) call(ctx context.Context, method, path string, body []byte, expected int, answer any) error {
	req, err := http.NewRequestWithContext(ctx, method, p.baseURL+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", p.userAgent)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if p.token != "" {
		req.Header.Set("Authorization", "Bearer "+p.token)
	}
	resp, err := p.client.Do(req)
	if err != nil {
		if ctx.Err() == nil {
			p.waitBefore(placesQuietShort)
		}
		return fmt.Errorf("reach the service for other places: %w", alertTransportCause(err))
	}
	defer resp.Body.Close()
	content, err := io.ReadAll(io.LimitReader(resp.Body, globalpingAnswer))
	if err != nil {
		return fmt.Errorf("read the answer about other places: %w", err)
	}
	switch {
	case resp.StatusCode == expected:
		if err := json.Unmarshal(content, answer); err != nil {
			return fmt.Errorf("read the answer about other places: %w", err)
		}
		return nil
	case resp.StatusCode == http.StatusUnprocessableEntity:
		return errNoProbes
	case resp.StatusCode == http.StatusUnauthorized && p.token == "":
		return errPlacesNeedKey
	case resp.StatusCode == http.StatusTooManyRequests:
		seconds, _ := strconv.Atoi(cmp.Or(resp.Header.Get("Retry-After"), resp.Header.Get("X-RateLimit-Reset")))
		p.waitBefore(time.Duration(seconds) * time.Second)
		return errPlacesQuiet
	case resp.StatusCode >= http.StatusInternalServerError:
		p.waitBefore(placesQuietShort)
	}
	return fmt.Errorf("the service for other places answered with status %d", resp.StatusCode)
}

func (p *OtherPlaces) quiet() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return time.Now().Before(p.quietUntil)
}

func (p *OtherPlaces) waitBefore(pause time.Duration) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.quietUntil = time.Now().Add(min(max(pause, placesQuietShort), placesQuietLong))
}

// redirect returns the next address if the places were sent on.
func (m *globalpingMeasurement) redirect(address string, expectedStatus int) string {
	for _, item := range m.Results {
		code := item.Result.StatusCode
		if item.Result.Status != "finished" || code == expectedStatus || code < 300 || code > 399 {
			continue
		}
		location, _ := item.Result.Headers["location"].(string)
		base, err := url.Parse(address)
		if err != nil || location == "" {
			continue
		}
		if next, err := base.Parse(location); err == nil {
			next.Fragment = ""
			return next.String()
		}
	}
	return ""
}

func (m *globalpingMeasurement) answers(expectedStatus int) []PlaceAnswer {
	var answers []PlaceAnswer
	for _, item := range m.Results {
		answer := PlaceAnswer{City: storableText(item.Probe.City), Country: storableText(item.Probe.Country)}
		result := item.Result
		switch {
		case result.Status == "finished" && result.StatusCode != 0:
			answer.StatusCode, answer.LatencyMS = result.StatusCode, int64(result.Timings.Total)
			switch {
			case result.TLS != nil && !result.TLS.Authorized:
				answer.Error = "certificate problem: " + storableText(result.TLS.Error)
			case result.StatusCode != expectedStatus:
				answer.Error = fmt.Sprintf("unexpected status %d", result.StatusCode)
				if check, _ := result.Headers[strings.ToLower(robotCheckHeader)].(string); check == robotCheckValue {
					answer.Error = errRobotCheck
				}
				answer.Refused = answer.Error == errRobotCheck || slices.Contains(refusingStatuses, result.StatusCode)
			default:
				answer.OK = true
			}
		case result.Status == "failed" && result.FailureSource != "internal":
			answer.Error = placeError(result.RawOutput)
		default:
			continue // this computer could not try
		}
		answers = append(answers, answer)
	}
	return answers
}

// refusingStatuses come from a firewall more often than from a broken site.
var refusingStatuses = []int{http.StatusForbidden, http.StatusNotAcceptable, http.StatusTooManyRequests, http.StatusUnavailableForLegalReasons}

var placeErrors = []struct {
	pattern *regexp.Regexp
	text    string
}{
	{regexp.MustCompile(`(?i)ENOTFOUND|EAI_AGAIN|getaddrinfo|resolve|NXDOMAIN`), "no such host"},
	{regexp.MustCompile(`(?i)timeout|timed out|ETIMEDOUT`), "timeout"},
	{regexp.MustCompile(`(?i)ECONNREFUSED`), "connection refused"},
	{regexp.MustCompile(`(?i)ECONNRESET|socket hang up|EPIPE`), "connection reset"},
	{regexp.MustCompile(`(?i)certificate|CERT_|SSL|TLS`), "certificate problem"},
}

// placeError puts the words of the service into those of the checks, so that
// the panel and Telegram explain them in the same way.
func placeError(output string) string {
	for _, known := range placeErrors {
		if known.pattern.MatchString(output) {
			return known.text
		}
	}
	text := []rune(storableText(strings.Join(strings.Fields(output), " ")))
	return cmp.Or(string(text[:min(len(text), placesErrorText)]), "no answer")
}
