package sitechecker

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/idna"
	"golang.org/x/net/publicsuffix"
)

const (
	// The list of registries that answer questions over RDAP, the successor of
	// WHOIS. IANA keeps it.
	registryListURL     = "https://data.iana.org/rdap/dns.json"
	registryListAge     = 7 * 24 * time.Hour
	registryTimeout     = 15 * time.Second
	largestRegistryList = 4 << 20
	largestDomainAnswer = 1 << 20
)

// domainNames also lets names with an underscore through, as DNS does.
var domainNames = idna.New(idna.MapForLookup(), idna.StrictDomainName(false))

// DomainRecord is what a registry says about a domain. ExpiresAt is unset if
// the registry keeps the date to itself, as the ones of .de and .eu do.
type DomainRecord struct {
	Name      string
	ExpiresAt time.Time
	// Unanswered tells that the registry was asked and said nothing yet.
	Unanswered bool
}

// DomainRegistries asks the registries of domains when a registration ends.
type DomainRegistries struct {
	client    *http.Client
	userAgent string
	listURL   string

	mu       sync.Mutex
	servers  map[string]string
	loadedAt time.Time
}

func NewDomainRegistries(cfg Config, policy *NetworkPolicy) *DomainRegistries {
	return &DomainRegistries{
		client: &http.Client{
			Transport: NewSecureTransport(cfg, policy), CheckRedirect: policy.CheckRedirect, Timeout: registryTimeout,
		},
		userAgent: cfg.UserAgent,
		listURL:   registryListURL,
	}
}

// registeredDomain returns the name that somebody pays for, such as
// example.co.uk for shop.example.co.uk. It is empty for an IP address and for a
// name that a service gives away, such as example.duckdns.org.
func registeredDomain(address string) string {
	parsed, err := url.Parse(address)
	if err != nil {
		return ""
	}
	host := strings.TrimSuffix(parsed.Hostname(), ".")
	if _, err := netip.ParseAddr(host); err == nil {
		return ""
	}
	host, err = domainNames.ToASCII(host)
	if err != nil {
		return ""
	}
	if _, managedByRegistry := publicsuffix.PublicSuffix(host); !managedByRegistry {
		return ""
	}
	domain, err := publicsuffix.EffectiveTLDPlusOne(host)
	if err != nil {
		return ""
	}
	return domain
}

// Lookup returns an error only if it makes sense to ask again soon.
func (r *DomainRegistries) Lookup(ctx context.Context, domain string) (DomainRecord, error) {
	record := DomainRecord{Name: domain}
	if readable, err := domainNames.ToUnicode(domain); err == nil {
		record.Name = readable
	}
	server, err := r.serverOf(ctx, domain[strings.LastIndexByte(domain, '.')+1:])
	if err != nil || server == "" {
		return record, err
	}
	content, status, err := r.get(ctx, server+"domain/"+url.PathEscape(domain), largestDomainAnswer)
	switch {
	case err != nil:
		return record, err
	case status == http.StatusNotFound:
		return record, nil
	case status != http.StatusOK:
		return record, fmt.Errorf("the registry answered with status %d", status)
	}
	var answer struct {
		Events []struct {
			Action string `json:"eventAction"`
			Date   string `json:"eventDate"`
		} `json:"events"`
	}
	if err := json.Unmarshal(content, &answer); err != nil {
		return record, fmt.Errorf("read the answer of the registry: %w", err)
	}
	for _, event := range answer.Events {
		if strings.EqualFold(event.Action, "expiration") {
			record.ExpiresAt = registryTime(event.Date)
		}
	}
	return record, nil
}

func registryTime(text string) time.Time {
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04:05", "2006-01-02 15:04:05", time.DateOnly} {
		if moment, err := time.Parse(layout, text); err == nil {
			return moment.UTC()
		}
	}
	return time.Time{}
}

// serverOf returns the address of a registry. It is empty if the registry does
// not answer such questions.
func (r *DomainRegistries) serverOf(ctx context.Context, zone string) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.servers == nil || time.Since(r.loadedAt) > registryListAge {
		servers, err := r.loadServers(ctx)
		if err == nil {
			r.servers, r.loadedAt = servers, time.Now()
		} else if r.servers == nil {
			return "", fmt.Errorf("load the list of registries: %w", err)
		}
	}
	return r.servers[strings.ToLower(zone)], nil
}

func (r *DomainRegistries) loadServers(ctx context.Context) (map[string]string, error) {
	content, status, err := r.get(ctx, r.listURL, largestRegistryList)
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, fmt.Errorf("status %d", status)
	}
	var list struct {
		Services [][][]string `json:"services"`
	}
	if err := json.Unmarshal(content, &list); err != nil {
		return nil, err
	}
	servers := make(map[string]string)
	for _, service := range list.Services {
		if len(service) < 2 {
			continue
		}
		for _, address := range service[1] {
			if !strings.HasPrefix(address, "https://") {
				continue
			}
			for _, zone := range service[0] {
				servers[strings.ToLower(zone)] = strings.TrimSuffix(address, "/") + "/"
			}
			break
		}
	}
	if len(servers) == 0 {
		return nil, fmt.Errorf("the list is empty")
	}
	return servers, nil
}

func (r *DomainRegistries) get(ctx context.Context, address string, limit int64) ([]byte, int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("User-Agent", r.userAgent)
	req.Header.Set("Accept", "application/rdap+json, application/json")
	resp, err := r.client.Do(req)
	if err != nil {
		return nil, 0, alertTransportCause(err)
	}
	defer resp.Body.Close()
	content, err := io.ReadAll(io.LimitReader(resp.Body, limit))
	return content, resp.StatusCode, err
}
