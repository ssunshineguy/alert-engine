//go:build integration

package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestMigrate(t *testing.T) {
	t.Chdir("../../..")
	dir := t.TempDir()
	t.Setenv("COMPOSE_PROJECT_NAME", "alert-engine-test-"+strings.ToLower(rand.Text()))
	t.Setenv("DB_SECRET_DIR", filepath.Join(dir, "secrets"))
	t.Setenv("PG_HOST_PORT", "0")
	t.Setenv("LOG_LEVEL", "info")
	t.Setenv("MAKEFLAGS", "")
	t.Setenv("MAKEOVERRIDES", "")
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()

	command := func(input, program string, args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(ctx, program, args...)
		cmd.Stdin = strings.NewReader(input)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%s failed: %v\n%s", program, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	const file = "compose.yaml"
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, "docker", "compose", "-f", file, "down", "--volumes", "--rmi", "local")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Errorf("compose cleanup: %v\n%s", err, out)
		}
	})

	command("", "make", "db-up")
	addr := command("", "docker", "compose", "-f", file, "port", "postgres", "5432")
	host, port, err := net.SplitHostPort(addr)
	if err != nil || host != "127.0.0.1" {
		t.Fatal("expected a private PostgreSQL port")
	}
	t.Setenv("PGSERVICE", "")
	t.Setenv("PGOPTIONS", "")
	t.Setenv("PGHOST", host)
	t.Setenv("PGPORT", port)
	t.Setenv("PGUSER", "migrator")
	t.Setenv("PGDATABASE", "alert_engine")
	t.Setenv("PGSSLMODE", "disable")
	t.Setenv("PGPASSWORD_FILE", filepath.Join(dir, "secrets", "migrator"))
	files, err := filepath.Glob("db/migrations/*.sql")
	if err != nil || len(files) == 0 {
		t.Fatal("expected numbered SQL migrations")
	}
	var out bytes.Buffer
	if run(ctx, &out) != 0 || !strings.Contains(out.String(), fmt.Sprintf(`"applied":%d}`, len(files))) {
		t.Fatalf("fresh database: %s", &out)
	}

	sql := func(role, stmt string) string {
		t.Helper()
		return command(stmt, "docker", "compose", "-f", file, "exec", "-T", "postgres",
			"psql", "-X", "-w", "-v", "ON_ERROR_STOP=1", "-U", role, "-d", "alert_engine")
	}
	t.Run("service cannot migrate", func(t *testing.T) {
		t.Setenv("PGUSER", "api")
		t.Setenv("PGPASSWORD_FILE", filepath.Join(dir, "secrets", "api"))
		var log bytes.Buffer
		if run(ctx, &log) == 0 || !strings.Contains(log.String(), `"sqlstate":"42501"`) {
			t.Fatalf("expected insufficient privileges: %s", &log)
		}
	})
	sql("migrator", "REVOKE SELECT ON alert_engine.t_metric FROM api;")
	for _, pass := range []string{"first", "second"} {
		if result := command("", "make", "db-migrate"); !strings.Contains(result, `"applied":0`) {
			t.Fatal("expected an idempotent migration")
		}
		dest := filepath.Join(dir, pass)
		command("", "bash", "backend/scripts/schema-dump.sh", dest)
		command("", "diff", "-ru", "db/schema", dest)
	}
	for _, test := range []struct{ role, file string }{
		{"migrator", "schema.sql"}, {"alert_engine", "access.sql"},
	} {
		script, err := os.ReadFile(filepath.Join("db", "tests", test.file))
		if err != nil {
			t.Fatal(err)
		}
		t.Log(sql(test.role, string(script)))
	}
}
