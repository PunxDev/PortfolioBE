// Package photostest runs an in-memory S3 server so tests need no real bucket.
package photostest

import (
	"context"
	"net/http/httptest"
	"testing"

	"github.com/johannesboyne/gofakes3"
	"github.com/johannesboyne/gofakes3/backend/s3mem"

	"portfolio/internal/photos"
)

const bucket = "photos-test"

// New returns a photo store backed by a fresh in-memory bucket, stopped when the test ends.
func New(t testing.TB) *photos.Store {
	t.Helper()
	backend := s3mem.New()
	if err := backend.CreateBucket(bucket); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(gofakes3.New(backend).Server())
	t.Cleanup(srv.Close)
	st := photos.New(photos.Config{
		Endpoint: srv.URL, Region: "us-east-2", AccessKeyID: "test", SecretAccessKey: "test", Bucket: bucket,
	})
	if err := st.Check(context.Background()); err != nil {
		t.Fatal(err)
	}
	return st
}
