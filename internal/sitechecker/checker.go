package sitechecker

import (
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
	URL        string
	Sequence   uint64
	EnqueuedAt time.Time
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
	result = CheckResult{
		URL:       job.URL,
		Sequence:  job.Sequence,
		CheckedAt: startedAt,
	}
	defer func() {
		duration := time.Since(startedAt)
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
	bytesRead, readErr := io.Copy(io.Discard, io.LimitReader(resp.Body, c.cfg.MaxBodyBytes))
	result.BytesRead = bytesRead

	if readErr != nil {
		result.Error = readErr.Error()
		return result
	}
	if !c.cfg.ExpectedStatus.Allows(resp.StatusCode) {
		result.Error = fmt.Sprintf("unexpected status %d", resp.StatusCode)
		return result
	}

	result.Healthy = true
	return result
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
	result := checker.Check(ctx, CheckJob{URL: monitor.URL})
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
