package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoadReposReadsV1SourcesList(t *testing.T) {
	root := t.TempDir()
	etc := filepath.Join(root, "etc", "fmpm")
	if err := os.MkdirAll(etc, 0755); err != nil {
		t.Fatal(err)
	}
	sources := filepath.Join(etc, "sources.list")
	if err := os.WriteFile(sources, []byte("# v1 repos\nhttps://example.org/flmp/ main\nhttps://mirror.example.org repo2\n"), 0644); err != nil {
		t.Fatal(err)
	}

	cfg := Default(root)
	repos, err := cfg.LoadRepos()
	if err != nil {
		t.Fatal(err)
	}
	if len(repos) != 2 {
		t.Fatalf("expected 2 repos, got %+v", repos)
	}
	main := repos[0]
	if main.Name != "main" || len(main.Mirrors) != 1 || main.Mirrors[0] != "https://example.org/flmp/" {
		t.Fatalf("v1 source not parsed correctly: %+v", main)
	}
	if main.Priority != 50 {
		t.Fatalf("first source should have priority 50: %+v", main)
	}
	if len(main.Arches) != 1 || main.Arches[0] != "x86_64" {
		t.Fatalf("v1 source arches should default to x86_64: %+v", main.Arches)
	}
}
