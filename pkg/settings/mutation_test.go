package settings

import (
	"os"
	"path/filepath"
	"testing"
)

func TestUpdateDotEnv_EmptyFileStaysEmpty(t *testing.T) {
	env := filepath.Join(t.TempDir(), ".env")
	if err := UpdateDotEnv(env, map[string]string{}); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(env); len(data) != 0 {
		t.Fatalf("expected an empty file, got %q", data)
	}
}

func TestUpdateDotEnv_FailsWhenTheDirectoryCannotBeCreated(t *testing.T) {
	parent := filepath.Join(t.TempDir(), "file")
	_ = os.WriteFile(parent, nil, 0o644)
	if err := UpdateDotEnv(filepath.Join(parent, "sub", ".env"), map[string]string{"A": "1"}); err == nil {
		t.Fatal("expected an error when the parent is a file")
	}
}
