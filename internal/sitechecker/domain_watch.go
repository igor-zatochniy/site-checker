package sitechecker

import (
	"cmp"
	"context"
	"log/slog"
	"slices"
	"time"
)

const (
	domainLookupStart = 10 * time.Second
	domainLookupPause = 30 * time.Second
	domainLookupBatch = 50
	// Registries do not like many questions at once.
	domainQuestionPause = 2 * time.Second

	domainLookupEvery = 24 * time.Hour
	domainLookupRetry = time.Hour
)

// DomainRepository is storage that keeps the end of a domain with each site.
type DomainRepository interface {
	// ClaimDomainLookups returns sites whose domain nobody asked about for a
	// day. They come again after the retry time, unless StoreDomain follows.
	ClaimDomainLookups(ctx context.Context, limit int, retry time.Duration) ([]Monitor, error)
	// StoreDomain keeps the answer if the site still has the same address.
	StoreDomain(ctx context.Context, monitor Monitor, record DomainRecord, again time.Duration) error
}

type domainAnswers interface {
	Lookup(ctx context.Context, domain string) (DomainRecord, error)
}

// RunDomainWatch asks once a day when the domains of the sites end.
func RunDomainWatch(ctx context.Context, repo DomainRepository, registries domainAnswers, logger *slog.Logger) {
	pause := time.NewTimer(domainLookupStart)
	defer pause.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-pause.C:
		}
		if err := lookUpDomains(ctx, repo, registries, domainQuestionPause, logger); err != nil && ctx.Err() == nil {
			logger.Warn("Failed to look up domains", "error", err)
		}
		pause.Reset(domainLookupPause)
	}
}

func lookUpDomains(ctx context.Context, repo DomainRepository, registries domainAnswers, pause time.Duration, logger *slog.Logger) error {
	monitors, err := repo.ClaimDomainLookups(ctx, domainLookupBatch, domainLookupRetry)
	if err != nil {
		return err
	}
	type answer struct {
		record DomainRecord
		err    error
	}
	answers := make(map[string]answer) // several sites can share a domain
	for _, monitor := range monitors {
		domain := registeredDomain(monitor.URL)
		known, asked := answers[domain]
		if domain != "" && !asked {
			if len(answers) > 0 {
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-time.After(pause):
				}
			}
			known.record, known.err = registries.Lookup(ctx, domain)
			answers[domain] = known
			if known.err != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				logger.Info("The registry did not say when a domain ends", "domain", domain, "error", known.err)
			}
		}
		again := domainLookupEvery
		if known.err != nil {
			if monitor.Domain != "" {
				continue // what was known before still counts
			}
			known.record, again = DomainRecord{Name: known.record.Name, Unanswered: true}, domainLookupRetry
		}
		if err := repo.StoreDomain(ctx, monitor, known.record, again); err != nil {
			return err
		}
	}
	return nil
}

func (r *InMemoryMonitorRepository) ClaimDomainLookups(_ context.Context, limit int, retry time.Duration) ([]Monitor, error) {
	return r.store.ClaimDomainLookups(limit, retry, time.Now().UTC()), nil
}

func (r *InMemoryMonitorRepository) StoreDomain(_ context.Context, monitor Monitor, record DomainRecord, again time.Duration) error {
	r.store.StoreDomain(monitor, record, again, time.Now().UTC())
	return nil
}

func (r *FileMonitorRepository) StoreDomain(ctx context.Context, monitor Monitor, record DomainRecord, again time.Duration) error {
	if err := r.InMemoryMonitorRepository.StoreDomain(ctx, monitor, record, again); err != nil {
		return err
	}
	nudge(r.changed)
	return nil
}

func (s *MonitorStore) ClaimDomainLookups(limit int, retry time.Duration, now time.Time) []Monitor {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := func(monitor Monitor) time.Time {
		if again, known := s.domainLookups[monitor.ID]; known {
			return again
		}
		if monitor.DomainCheckedAt.IsZero() {
			return time.Time{}
		}
		return monitor.DomainCheckedAt.Add(domainLookupEvery)
	}
	var due []Monitor
	for _, monitor := range s.byID {
		if monitor.Enabled && monitor.Signal == nil && !next(monitor).After(now) {
			due = append(due, monitor)
		}
	}
	slices.SortFunc(due, func(a, b Monitor) int {
		return cmp.Or(next(a).Compare(next(b)), compareString(a.ID, b.ID))
	})
	due = due[:min(limit, len(due))]
	for _, monitor := range due {
		s.domainLookups[monitor.ID] = now.Add(retry)
	}
	return due
}

func (s *MonitorStore) StoreDomain(asked Monitor, record DomainRecord, again time.Duration, now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	monitor, exists := s.byID[asked.ID]
	if !exists || monitor.URL != asked.URL {
		return
	}
	monitor.Domain, monitor.DomainExpiresAt, monitor.DomainCheckedAt = record.Name, record.ExpiresAt, now
	if record.Unanswered {
		monitor.DomainCheckedAt = time.Time{}
	}
	s.byID[asked.ID] = monitor
	s.domainLookups[asked.ID] = now.Add(again)
}
