//go:build integration

package sitechecker

import (
	"context"
	"testing"
	"time"
)

func TestPostgresSiteWatch(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	repo := publicationTestRepository(t, ctx)
	assertSiteWatch(t, ctx, repo, func(by time.Duration) {
		if _, err := repo.pool.Exec(ctx, "UPDATE check_results SET recorded_at = recorded_at - $1::interval, checked_at = checked_at - $1::interval", by); err != nil {
			t.Fatal(err)
		}
	})
}

func TestPostgresOnlyHere(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	repo := publicationTestRepository(t, ctx)
	assertOnlyHere(t, ctx, repo, func(by time.Duration) {
		if _, err := repo.pool.Exec(ctx, "UPDATE monitors SET only_here_since = only_here_since - $1::interval", by); err != nil {
			t.Fatal(err)
		}
	})
}
