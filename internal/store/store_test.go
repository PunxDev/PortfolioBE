package store_test

import (
	"context"
	"testing"

	"portfolio/internal/store"
	"portfolio/internal/storetest"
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
		if got := store.Slugify(in); got != want {
			t.Errorf("store.Slugify(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestReopenKeepsDataAndSkipsMigrations(t *testing.T) {
	ctx := context.Background()
	url := storetest.URL(t)
	s, err := store.Open(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetSetting(ctx, "k", "v"); err != nil {
		t.Fatal(err)
	}
	s.Close()
	s, err = store.Open(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if v, err := s.GetSetting(ctx, "k"); err != nil || v != "v" {
		t.Fatalf("v=%q err=%v", v, err)
	}
	if _, err := s.GetSetting(ctx, "missing"); err != store.ErrNotFound {
		t.Fatalf("err = %v", err)
	}
}
