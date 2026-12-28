package sitechecker

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

type CheckJob struct {
	URL string
	// ExpectedText has to be on the page, unless it is empty.
	ExpectedText string
	Sequence     uint64
	EnqueuedAt   time.Time
}

type CheckResult struct {
	MonitorID  string
	URL        string
	Sequence   uint64
	Healthy    bool
	StatusCode int
	Duration   time.Duration
	BytesRead  int64
	Error      string
	CheckedAt  time.Time
	// Certificate is the one that ends first on the way to the page.
	Certificate SiteCertificate
	// Elsewhere tells that other places opened the site, while it failed from
	// here with ErrorHere.
	Elsewhere bool
	ErrorHere string
	// Places is what other places said, if this check asked them.
	Places []PlaceAnswer
	// FailingSince is set if the trouble began before this check.
	FailingSince time.Time
}

type Checker struct {
	client *http.Client
	cfg    Config
}

func NewChecker(client *http.Client, cfg Config, _ *Metrics) *Checker {
	return &Checker{client: client, cfg: cfg}
}

func (c *Checker) Check(ctx context.Context, job CheckJob) (result CheckResult) {
	startedAt := time.Now()
	var answeredAt time.Time
	result = CheckResult{
		URL:       job.URL,
		Sequence:  job.Sequence,
		CheckedAt: startedAt,
	}
	defer func() {
		if answeredAt.IsZero() {
			answeredAt = time.Now()
		}
		duration := answeredAt.Sub(startedAt)
		if duration <= 0 {
			duration = time.Nanosecond
		}
		result.Duration = duration
		result.CheckedAt = time.Now().UTC()
	}()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, job.URL, nil)
	if err != nil {
		result.Error = checkerErrorText(err)
		return result
	}
	req.Header.Set("User-Agent", c.cfg.UserAgent)
	req.Header.Set("Accept", "*/*")

	resp, err := c.client.Do(req)
	if err != nil {
		result.Error = checkerErrorText(err)
		return result
	}
	defer resp.Body.Close()

	result.StatusCode = resp.StatusCode
	result.Certificate = certificateOf(resp)
	var page bytes.Buffer
	var start io.Writer = io.Discard
	if job.ExpectedText != "" {
		start = &page
	}
	bytesRead, readErr := io.Copy(start, io.LimitReader(resp.Body, c.cfg.MaxBodyBytes))
	result.BytesRead = bytesRead
	if readErr != nil {
		result.Error = readErr.Error()
		return result
	}
	if !c.cfg.ExpectedStatus.Allows(resp.StatusCode) {
		result.Error = fmt.Sprintf("unexpected status %d", resp.StatusCode)
		if resp.Header.Get(robotCheckHeader) == robotCheckValue {
			result.Error = errRobotCheck
		}
		return result
	}
	if job.ExpectedText != "" {
		// The answer time means the same for every site, so the rest of the page
		// does not count.
		answeredAt = time.Now()
		rest, readErr := io.Copy(&page, io.LimitReader(resp.Body, largestPage-bytesRead))
		result.BytesRead += rest
		if !pageContains(page.Bytes(), resp.Header.Get("Content-Type"), job.ExpectedText) {
			result.Error = errExpectedTextMissing
			if readErr != nil {
				result.Error, answeredAt = readErr.Error(), time.Time{}
			}
			return result
		}
	}

	result.Healthy = true
	return result
}

// Cloudflare says with this header that it wants proof that a person opens the
// page. The site itself may be fine behind it.
const (
	robotCheckHeader = "Cf-Mitigated"
	robotCheckValue  = "challenge"
	errRobotCheck    = "a robot check of the site stopped the request"
)

// certificateOf looks at all the addresses that led to the page. If one of
// them loses its certificate, visitors do not get to the page either.
func certificateOf(resp *http.Response) SiteCertificate {
	var earliest SiteCertificate
	for ; resp != nil; resp = resp.Request.Response {
		if resp.TLS == nil || len(resp.TLS.PeerCertificates) == 0 {
			continue
		}
		certificate := resp.TLS.PeerCertificates[0]
		if earliest.ExpiresAt.IsZero() || certificate.NotAfter.Before(earliest.ExpiresAt) {
			earliest = SiteCertificate{IssuedAt: certificate.NotBefore.UTC(), ExpiresAt: certificate.NotAfter.UTC()}
		}
	}
	return earliest
}

func checkerErrorText(err error) string {
	for err != nil {
		var urlErr *url.Error
		if !errors.As(err, &urlErr) || urlErr.Err == nil {
			return err.Error()
		}
		err = urlErr.Err
	}
	return "request failed"
}

func (c *Checker) CheckMonitor(ctx context.Context, monitor Monitor) CheckResult {
	policy, err := ParseStatusPolicy(strconv.Itoa(monitor.ExpectedStatus))
	if err != nil {
		return CheckResult{
			URL:       monitor.URL,
			Error:     err.Error(),
			CheckedAt: time.Now().UTC(),
		}
	}

	cfg := c.cfg
	cfg.ExpectedStatus = policy
	cfg.UserAgent = c.cfg.UserAgent
	checker := Checker{client: c.client, cfg: cfg}
	result := checker.Check(ctx, CheckJob{URL: monitor.URL, ExpectedText: monitor.ExpectedText})
	result.MonitorID = monitor.ID
	result.Sequence = 0
	return result
}

// storableText makes text from remote servers acceptable for PostgreSQL,
// which rejects invalid UTF-8 and NUL bytes in TEXT and JSONB values.
func storableText(value string) string {
	return strings.ReplaceAll(strings.ToValidUTF8(value, "\uFFFD"), "\x00", "")
}

func CheckRecordFromResult(result CheckResult) CheckRecord {
	return CheckRecord{
		ID:         newID("check"),
		MonitorID:  result.MonitorID,
		StatusCode: result.StatusCode,
		LatencyMS:  result.Duration.Milliseconds(),
		Error:      storableText(result.Error),
		Success:    result.Healthy,
		CheckedAt:  result.CheckedAt.UTC(),

		Certificate: result.Certificate,
		Elsewhere:   result.Elsewhere,
		ErrorHere:   storableText(result.ErrorHere),
		Places:      result.Places,

		FailingSince: result.FailingSince,
	}
}

func RunWorker(ctx context.Context, workerID int, jobs <-chan CheckJob, results chan<- CheckResult, checker *Checker, logger *slog.Logger) {
	for {
		select {
		case <-ctx.Done():
			return
		case job, ok := <-jobs:
			if !ok {
				return
			}

			result := checker.Check(ctx, job)
			if result.Error != "" && ctx.Err() == nil {
				logger.Warn("Site check failed", "worker", workerID, "url", result.URL, "error", result.Error)
			}

			select {
			case results <- result:
			case <-ctx.Done():
				return
			}
		}
	}
}
