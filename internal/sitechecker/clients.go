package sitechecker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	clientsFileName = "clients.json"
	clientsFormat   = 1
	clientsLimit    = 500
)

// The parts that a client may do without in the monthly report.
const (
	reportPartSpeed   = "speed"
	reportPartDays    = "days"
	reportPartOutages = "outages"
)

var reportParts = []string{reportPartSpeed, reportPartDays, reportPartOutages}

var (
	errNoClient          = errors.New("there is no such client")
	errClientExists      = errors.New("there is a client with this name already")
	errClientName        = fmt.Errorf("the name must have 1 to %d characters", longestReportName)
	errClientSites       = errors.New("site_ids has a site that does not exist")
	errClientInterval    = errors.New("interval_seconds must be between 30 and 86400")
	errClientParts       = fmt.Errorf("without can have %s", strings.Join(reportParts, ", "))
	errTooManyClients    = fmt.Errorf("there can be at most %d clients", clientsLimit)
	errClientsNotSaved   = errors.New("the clients could not be saved")
	errClientsUnreadable = errors.New("the list of clients cannot be read, so nothing was changed")
)

// Client is a person or a company with some of the sites. They get one report
// about all of them.
type Client struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// Language is for the reports and the notes about every site of the client. An
	// empty one means the usual language of the reports.
	Language string   `json:"language"`
	SiteIDs  []string `json:"site_ids"`
	// Send means that the monthly report goes to Telegram with the others.
	Send bool `json:"send"`
	// Without names the parts that the report leaves out.
	Without   []string  `json:"without"`
	CreatedAt time.Time `json:"created_at"`
}

// ClientInput is what a person fills in.
type ClientInput struct {
	Name     string   `json:"name"`
	Language string   `json:"language"`
	SiteIDs  []string `json:"site_ids"`
	Send     bool     `json:"send"`
	Without  []string `json:"without"`
	// IntervalSeconds changes how often all sites of the client are checked. With
	// 0 each of them stays as it is.
	IntervalSeconds int `json:"interval_seconds"`
}

type storedClients struct {
	Format  int      `json:"format"`
	Clients []Client `json:"clients"`
}

// Clients is the list of the clients. A site belongs to one of them or to none.
type Clients struct {
	path    string
	service *MonitorService
	known   func(id string) bool
	logger  *slog.Logger

	saving  sync.Mutex
	mu      sync.Mutex
	clients []Client
	// damaged keeps the program from writing over a file that it cannot read.
	damaged bool
}

// NewClients reads the list. Call it before the workers of the service start.
func NewClients(dataDir string, service *MonitorService, repo *FileMonitorRepository, logger *slog.Logger) *Clients {
	clients := &Clients{
		path: filepath.Join(dataDir, clientsFileName), service: service, logger: logger,
		known: func(id string) bool { _, err := repo.store.Get(id); return err == nil },
	}
	clients.reloadLocked()
	service.clients = clients
	return clients
}

// reloadLocked reads the list again after something else changed the file.
func (c *Clients) reloadLocked() {
	c.clients, c.damaged = nil, false
	content, err := os.ReadFile(c.path)
	if errors.Is(err, fs.ErrNotExist) {
		return
	}
	var stored storedClients
	if err == nil {
		err = json.Unmarshal(content, &stored)
	}
	if err == nil && stored.Format != clientsFormat {
		err = fmt.Errorf("format %d is unknown", stored.Format)
	}
	if err != nil {
		c.damaged = true
		c.logger.Error("The list of clients cannot be read", "file", c.path, "error", err)
		return
	}
	c.clients = stored.Clients
}

// List returns the clients by name, with the sites that still exist.
func (c *Clients) List() []Client {
	c.mu.Lock()
	defer c.mu.Unlock()
	clients := make([]Client, len(c.clients))
	for index, client := range c.clients {
		clients[index] = c.present(client)
	}
	slices.SortFunc(clients, func(a, b Client) int {
		return compareString(strings.ToLower(a.Name)+a.ID, strings.ToLower(b.Name)+b.ID)
	})
	return clients
}

func (c *Clients) present(client Client) Client {
	sites := []string{}
	for _, id := range client.SiteIDs {
		if c.known(id) {
			sites = append(sites, id)
		}
	}
	client.SiteIDs = sites
	if client.Without == nil {
		client.Without = []string{}
	}
	return client
}

// Of finds the client of a site, and Get the client itself.
func (c *Clients) Of(siteID string) (Client, bool) {
	return c.find(func(client Client) bool { return slices.Contains(client.SiteIDs, siteID) })
}

func (c *Clients) Get(id string) (Client, bool) {
	return c.find(func(client Client) bool { return client.ID == id })
}

func (c *Clients) find(is func(client Client) bool) (Client, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if index := slices.IndexFunc(c.clients, is); index >= 0 {
		return c.present(c.clients[index]), true
	}
	return Client{}, false
}

func (c *Clients) check(input ClientInput) (ClientInput, error) {
	input.Name = strings.Join(strings.Fields(input.Name), " ")
	if size := utf8.RuneCountInString(input.Name); size < 1 || size > longestReportName {
		return input, errClientName
	}
	if missing := reportFonts().title.missing(input.Name); missing != "" {
		return input, &errUndrawable{missing}
	}
	if input.Language != "" && languageOf(input.Language) == nil {
		return input, errInvalidLanguage
	}
	if input.IntervalSeconds != 0 && (input.IntervalSeconds < 30 || input.IntervalSeconds > 86400) {
		return input, errClientInterval
	}
	sites := []string{}
	for _, id := range input.SiteIDs {
		if !c.known(id) {
			return input, errClientSites
		}
		if !slices.Contains(sites, id) {
			sites = append(sites, id)
		}
	}
	input.SiteIDs = sites
	parts := []string{}
	for _, part := range input.Without {
		if !slices.Contains(reportParts, part) {
			return input, errClientParts
		}
		if !slices.Contains(parts, part) {
			parts = append(parts, part)
		}
	}
	input.Without = parts
	return input, nil
}

// Save adds a client, or changes the one with the ID. The sites leave the
// client that they had before.
func (c *Clients) Save(ctx context.Context, id string, input ClientInput) (Client, error) {
	input, err := c.check(input)
	if err != nil {
		return Client{}, err
	}
	c.saving.Lock()
	defer c.saving.Unlock()
	var saved Client
	if err := c.change(func(clients []Client) ([]Client, error) {
		index := slices.IndexFunc(clients, func(client Client) bool { return client.ID == id })
		if id != "" && index < 0 {
			return nil, errNoClient
		}
		if slices.ContainsFunc(clients, func(client Client) bool { return client.ID != id && strings.EqualFold(client.Name, input.Name) }) {
			return nil, errClientExists
		}
		if id == "" {
			if len(clients) >= clientsLimit {
				return nil, errTooManyClients
			}
			index = len(clients)
			clients = append(clients, Client{ID: newID("cli"), CreatedAt: time.Now().UTC()})
		}
		for other := range clients {
			clients[other].SiteIDs = slices.DeleteFunc(slices.Clone(clients[other].SiteIDs), func(site string) bool {
				return slices.Contains(input.SiteIDs, site) || !c.known(site)
			})
		}
		client := &clients[index]
		client.Name, client.Language, client.SiteIDs, client.Send, client.Without = input.Name, input.Language, input.SiteIDs, input.Send, input.Without
		saved = c.present(*client)
		return clients, nil
	}); err != nil {
		return Client{}, err
	}
	return saved, c.apply(ctx, saved, input.IntervalSeconds)
}

// apply brings the language and the rhythm of a client to the sites.
func (c *Clients) apply(ctx context.Context, client Client, interval int) error {
	var trouble error
	for _, id := range client.SiteIDs {
		monitor, err := c.service.Get(ctx, id)
		if err != nil {
			continue // somebody deleted it a moment ago
		}
		patch := MonitorPatch{}
		if monitor.ClientLanguage != client.Language {
			patch.ClientLanguage = &client.Language
		}
		if interval != 0 && monitor.IntervalSeconds != interval && monitor.Signal == nil {
			patch.IntervalSeconds = &interval
		}
		if patch == (MonitorPatch{}) {
			continue
		}
		if _, err := c.service.update(ctx, id, patch); err != nil && !errors.Is(err, ErrMonitorNotFound) {
			trouble = err
		}
	}
	return trouble
}

// Delete forgets a client. The sites and their history stay.
func (c *Clients) Delete(id string) error {
	c.saving.Lock()
	defer c.saving.Unlock()
	return c.change(func(clients []Client) ([]Client, error) {
		index := slices.IndexFunc(clients, func(client Client) bool { return client.ID == id })
		if index < 0 {
			return nil, errNoClient
		}
		return slices.Delete(clients, index, index+1), nil
	})
}

// Speak keeps one language for a client: somebody chose it for one site, and it
// counts for the others as well.
func (c *Clients) Speak(ctx context.Context, siteID, language string) error {
	c.saving.Lock()
	defer c.saving.Unlock()
	client, found := c.Of(siteID)
	if !found || client.Language == language {
		return nil
	}
	if err := c.change(func(clients []Client) ([]Client, error) {
		for index := range clients {
			if clients[index].ID == client.ID {
				clients[index].Language = language
			}
		}
		return clients, nil
	}); err != nil {
		return err
	}
	client.Language = language
	return c.apply(ctx, client, 0)
}

// change writes a new list before it counts.
func (c *Clients) change(change func(clients []Client) ([]Client, error)) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.damaged {
		return errClientsUnreadable
	}
	clients, err := change(slices.Clone(c.clients))
	if err != nil {
		return err
	}
	content, err := json.MarshalIndent(storedClients{Format: clientsFormat, Clients: clients}, "", "  ")
	if err == nil {
		err = replaceFile(c.path, content)
	}
	if err != nil {
		return fmt.Errorf("%w: %w", errClientsNotSaved, err)
	}
	c.clients = clients
	return nil
}
