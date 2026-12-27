//go:build integration

package sitechecker

import (
	"context"
	"testing"
	"time"
)

func TestPostgresAlertStory(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	assertAlertStory(t, ctx, publicationTestRepository(t, ctx))
}

func TestPostgresSharedOutage(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	assertSharedOutage(t, ctx, publicationTestRepository(t, ctx))
}
