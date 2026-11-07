package store

import (
	"context"
	"path/filepath"
	"testing"
)

func TestSlugify(t *testing.T) {
	cases := map[string]string{
		"Hello, World!": "hello-world",
		"  Go  ":        "go",
		"C":             "c",
		"C++":           "c-plus-plus",
		"C#":            "c-sharp",
		"Café Notes":    "café-notes",
		"!!!":           "",
	}
	for in, want := range cases {
		if got := Slugify(in); got != want {
			t.Errorf("Slugify(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestReopenKeepsDataAndSkipsMigrations(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "nested", "db.sqlite")
	s, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetSetting(ctx, "k", "v"); err != nil {
		t.Fatal(err)
	}
	s.Close()
	s, err = Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if v, err := s.GetSetting(ctx, "k"); err != nil || v != "v" {
		t.Fatalf("v=%q err=%v", v, err)
	}
	if _, err := s.GetSetting(ctx, "missing"); err != ErrNotFound {
		t.Fatalf("err = %v", err)
	}
}
