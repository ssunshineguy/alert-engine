package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestInvalidConfig(t *testing.T) {
	t.Setenv("PGSERVICE", "")
	dir := t.TempDir()
	empty := filepath.Join(dir, "empty")
	if err := os.WriteFile(empty, []byte("\r\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, level, port, file, want string }{
		{"log level", "invalid-log-level", "5432", empty, "LOG_LEVEL"},
		{"port", "info", "invalid-port", empty, "PostgreSQL"},
		{"password file", "info", "5432", filepath.Join(dir, "absent"), "PGPASSWORD_FILE"},
		{"empty password", "debug", "5432", empty, "PGPASSWORD_FILE"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("LOG_LEVEL", tc.level)
			t.Setenv("PGPORT", tc.port)
			t.Setenv("PGPASSWORD_FILE", tc.file)
			var output bytes.Buffer
			if run(t.Context(), &output) == 0 || !json.Valid(output.Bytes()) ||
				!strings.Contains(output.String(), tc.want) || strings.Contains(output.String(), dir) ||
				strings.Contains(output.String(), "invalid-") {
				t.Fatal("expected a safe configuration error")
			}
		})
	}
}
