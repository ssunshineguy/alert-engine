package marketdata

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

func TestQueryLogging(t *testing.T) {
	var buf bytes.Buffer
	ctx := WithLogger(t.Context(), slog.New(slog.NewJSONHandler(&buf, nil)).With("request_id", "job-test"))
	err := Query(ctx, "lookup", 2, func(context.Context) (int64, error) {
		return 0, &pgconn.PgError{Code: "57014", Message: "private"}
	})
	if err == nil || strings.Count(buf.String(), `"request_id":"job-test"`) != 2 || !strings.Contains(buf.String(), `"sqlstate":"57014"`) || strings.Contains(buf.String(), "private") {
		t.Fatal("missing correlation or unsafe error logging")
	}
}

func TestBlockWhileReserving(t *testing.T) {
	ctx, cancel := context.WithTimeout(WithMarketBatch(t.Context()), 5*time.Second)
	defer cancel()
	db := &pausedBudget{started: make(chan struct{}, 2), release: make(chan struct{})}
	reserved, blocked := make(chan error, 1), make(chan error, 1)
	go func() { reserved <- Reserve(ctx, db) }()
	select {
	case <-db.started:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	go func() { blocked <- Block(ctx, db) }()
	select {
	case <-db.started:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	close(db.release)
	if err := <-reserved; !errors.Is(err, ErrLimit) {
		t.Fatalf("queued request admitted after 429: %v", err)
	}
	if err := <-blocked; err != nil {
		t.Fatal(err)
	}
	if err := Reserve(ctx, db); !errors.Is(err, ErrLimit) {
		t.Fatalf("new request admitted after 429: %v", err)
	}
}

type pausedBudget struct {
	Database
	started, release chan struct{}
}

func (b *pausedBudget) Exec(ctx context.Context, _ string, _ ...any) (pgconn.CommandTag, error) {
	b.started <- struct{}{}
	select {
	case <-ctx.Done():
		return pgconn.CommandTag{}, ctx.Err()
	case <-b.release:
		return pgconn.NewCommandTag("INSERT 0 1"), nil
	}
}
