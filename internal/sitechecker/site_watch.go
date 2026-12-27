package sitechecker

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Some trouble shows before it stops a site: a certificate or a domain that
// ends soon, and answers that take too long. None of it is an outage, so it
// changes neither the uptime nor the incidents. People get a few messages.

const (
	defaultSlowAfterMS    = 3000
	minSlowAfterMS        = 100
	maxSlowAfterMS        = 60_000
	maxExpectedTextLength = 200

	// One slow answer says nothing. Two thirds of them in a quarter of an hour do.
	slowWindow       = 15 * time.Minute
	slowWindowChecks = 3
)

// The days before the end when people get a message. A domain also gets one on
// the day it ends; a certificate that ended already fails the check.
var (
	certificateWarningDays = []int{14, 7, 3, 1}
	domainWarningDays      = []int{30, 14, 7, 3, 1, 0}
)

// SiteCertificate says how long the certificate of a site is valid.
type SiteCertificate struct {
	IssuedAt  time.Time
	ExpiresAt time.Time
}

// sentWarnings is what people have already heard about a site.
type sentWarnings struct {
	Certificate sentDateWarning `json:"certificate,omitzero"`
	Domain      sentDateWarning `json:"domain,omitzero"`
	SlowSince   time.Time       `json:"slow_since,omitzero"`
	// OnlyHereSince is set once people heard that only this program cannot open
	// the site.
	OnlyHereSince time.Time `json:"only_here_since,omitzero"`
}

// sentDateWarning is the last message about one date. A new date, for example
// after a renewal, starts from the beginning.
type sentDateWarning struct {
	ExpiresAt time.Time `json:"expires_at"`
	Days      int       `json:"days"`
}

func (w sentDateWarning) covers(expiresAt time.Time, days int) bool {
	return w.ExpiresAt.Equal(expiresAt) && w.Days <= days
}

// siteWarning is a message about a site that has no incident.
type siteWarning struct {
	Payload AlertPayload
	Key     string
}

// certificateStep returns the smallest number of days from the list that is
// not over yet. A certificate for 45 days renews itself 15 days before its
// end, so it gets its first message later than one for a year.
func certificateStep(certificate SiteCertificate, now time.Time) (int, bool) {
	steps := certificateWarningDays
	if !certificate.IssuedAt.IsZero() {
		lifetime := certificate.ExpiresAt.Sub(certificate.IssuedAt)
		steps = slices.DeleteFunc(slices.Clone(steps), func(days int) bool { return daysOf(days) > lifetime/4 })
	}
	return reachedStep(steps, certificate.ExpiresAt, now)
}

func reachedStep(steps []int, expiresAt, now time.Time) (int, bool) {
	if expiresAt.IsZero() {
		return 0, false
	}
	reached, found := 0, false
	for _, days := range steps {
		if expiresAt.Sub(now) <= daysOf(days) {
			reached, found = days, true
		}
	}
	return reached, found
}

func daysOf(days int) time.Duration {
	return time.Duration(days) * 24 * time.Hour
}

// certificateTrouble and domainTrouble tell that the end is near enough for a
// message. The panel follows the same rules.
func (m Monitor) certificateTrouble(now time.Time) (int, bool) {
	return certificateStep(SiteCertificate{IssuedAt: m.CertificateIssuedAt, ExpiresAt: m.CertificateExpiresAt}, now)
}

func (m Monitor) domainTrouble(now time.Time) (int, bool) {
	return reachedStep(domainWarningDays, m.DomainExpiresAt, now)
}

// learn takes from a check what is not about being up or down.
func (m *Monitor) learn(record CheckRecord) {
	switch {
	case !record.Elsewhere:
		m.OnlyHereSince, m.OnlyHereError = time.Time{}, ""
	case m.OnlyHereSince.IsZero():
		m.OnlyHereSince, m.OnlyHereError = record.CheckedAt.UTC(), record.ErrorHere
	default:
		m.OnlyHereError = record.ErrorHere
	}
	// A check without an answer says nothing about the certificate.
	if record.StatusCode != 0 && !record.Elsewhere {
		m.CertificateIssuedAt, m.CertificateExpiresAt = record.Certificate.IssuedAt, record.Certificate.ExpiresAt
	}
}

// slowTurnPossible keeps the history closed for the usual check.
func (m Monitor) slowTurnPossible(record CheckRecord) bool {
	return record.Success && !record.Elsewhere && m.SlowAfterMS > 0 && m.SlowSince.IsZero() == (record.LatencyMS > int64(m.SlowAfterMS))
}

func (m Monitor) slowWindow() time.Duration {
	return max(slowWindow, slowWindowChecks*time.Duration(m.IntervalSeconds)*time.Second)
}

// slowTurn finds out from the latest checks, oldest first, whether a fast site
// became slow or a slow one fast again. It returns the usual answer time.
func (m *Monitor) slowTurn(checks []CheckRecord, now time.Time) (int64, bool) {
	window := m.slowWindow()
	var answers []CheckRecord
	for _, check := range checks {
		if check.Success && !check.Elsewhere && now.Sub(check.CheckedAt) < window {
			answers = append(answers, check)
		}
	}
	if len(answers) < slowWindowChecks || now.Sub(answers[0].CheckedAt) < window/2 {
		return 0, false
	}
	tooSlow := func(check CheckRecord) bool { return check.LatencyMS > int64(m.SlowAfterMS) }
	slow := 0
	latencies := make([]int64, len(answers))
	for index, check := range answers {
		latencies[index] = check.LatencyMS
		if tooSlow(check) {
			slow++
		}
	}
	slices.Sort(latencies)
	usual := latencies[len(latencies)/2]
	switch {
	case m.SlowSince.IsZero() && slow*3 >= len(answers)*2:
		m.SlowSince = answers[slices.IndexFunc(answers, tooSlow)].CheckedAt.UTC()
		return usual, true
	case !m.SlowSince.IsZero() && (len(answers)-slow)*3 >= len(answers)*2:
		m.SlowSince = time.Time{}
		return usual, true
	default:
		return 0, false
	}
}

// warnAboutSite decides which messages people need after a check, and
// remembers them. UsualLatency is zero if the site did not change its pace.
func warnAboutSite(monitor Monitor, record CheckRecord, usualLatency int64, sent *sentWarnings, now time.Time) []siteWarning {
	var warnings []siteWarning
	add := func(key string, payload AlertPayload) {
		payload.MonitorID, payload.URL, payload.CheckedAt = monitor.ID, monitor.URL, now
		warnings = append(warnings, siteWarning{Payload: payload, Key: monitor.ID + ":" + key})
	}
	if days, reached := monitor.certificateTrouble(now); reached && !sent.Certificate.covers(monitor.CertificateExpiresAt, days) {
		sent.Certificate = sentDateWarning{ExpiresAt: monitor.CertificateExpiresAt, Days: days}
		add(fmt.Sprintf("certificate:%d:%d", monitor.CertificateExpiresAt.Unix(), days),
			AlertPayload{EventType: alertEventCertificateExpiring, ExpiresAt: monitor.CertificateExpiresAt.UTC()})
	}
	if days, reached := monitor.domainTrouble(now); reached && !sent.Domain.covers(monitor.DomainExpiresAt, days) {
		sent.Domain = sentDateWarning{ExpiresAt: monitor.DomainExpiresAt, Days: days}
		add(fmt.Sprintf("domain:%d:%d", monitor.DomainExpiresAt.Unix(), days),
			AlertPayload{EventType: alertEventDomainExpiring, Domain: monitor.Domain, ExpiresAt: monitor.DomainExpiresAt.UTC()})
	}
	pace := AlertPayload{LatencyMS: cmp.Or(usualLatency, monitor.LastLatencyMS), SlowAfterMS: monitor.SlowAfterMS}
	switch {
	case !monitor.SlowSince.IsZero() && sent.SlowSince.IsZero():
		sent.SlowSince = monitor.SlowSince
		pace.EventType, pace.StartedAt = alertEventResponseSlow, sent.SlowSince
		add(fmt.Sprintf("slow:%d", sent.SlowSince.Unix()), pace)
	case monitor.SlowSince.IsZero() && !sent.SlowSince.IsZero():
		pace.EventType, pace.StartedAt, pace.ResolvedAt = alertEventResponseRecovery, sent.SlowSince, now
		add(fmt.Sprintf("fast:%d", sent.SlowSince.Unix()), pace)
		sent.SlowSince = time.Time{}
	}
	access := AlertPayload{EventType: alertEventAccessLost, StartedAt: monitor.OnlyHereSince, Error: monitor.OnlyHereError, Elsewhere: record.Places}
	switch {
	case !monitor.OnlyHereSince.IsZero() && sent.OnlyHereSince.IsZero():
		// The network between two places often has a problem for a minute or two.
		if now.Sub(monitor.OnlyHereSince) >= onlyHereAge {
			sent.OnlyHereSince = monitor.OnlyHereSince
			add(fmt.Sprintf("access-lost:%d", sent.OnlyHereSince.Unix()), access)
		}
	case monitor.OnlyHereSince.IsZero() && !sent.OnlyHereSince.IsZero():
		if record.Success {
			access.EventType, access.StartedAt, access.ResolvedAt = alertEventAccessRestored, sent.OnlyHereSince, now
			add(fmt.Sprintf("access-restored:%d", sent.OnlyHereSince.Unix()), access)
		}
		// Otherwise the site is down everywhere now, which is a story of its own.
		sent.OnlyHereSince = time.Time{}
	}
	return warnings
}

// cleanExpectedText removes the spaces that come along when people copy a text.
func cleanExpectedText(text string) string {
	return strings.TrimSpace(text)
}

func validateExpectedText(text string) error {
	if utf8.RuneCountInString(text) > maxExpectedTextLength {
		return fmt.Errorf("%w: expected_text must not exceed %d characters", ErrInvalidMonitor, maxExpectedTextLength)
	}
	if !utf8.ValidString(text) || strings.ContainsFunc(text, unicode.IsControl) {
		return fmt.Errorf("%w: expected_text must be one line of text", ErrInvalidMonitor)
	}
	return nil
}
