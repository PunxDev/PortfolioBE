// Package photos keeps project photos in S3-compatible object storage, which
// is Neon Object Storage in production.
package photos

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"

	"github.com/aws/aws-sdk-go-v2/aws"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

// keyPrefix groups the photos in the bucket, leaving room for other kinds of file.
const keyPrefix = "photos/"

var ErrNotFound = errors.New("photo not found")

type Config struct {
	Endpoint        string // e.g. https://br-example-123.storage.c-2.us-east-2.aws.neon.tech
	Region          string // e.g. us-east-2
	AccessKeyID     string
	SecretAccessKey string
	Bucket          string
}

type Store struct {
	client *s3.Client
	bucket string
}

// Object is a stored photo. Body is nil for Head.
type Object struct {
	Body io.ReadCloser
	Size int64
	ETag string
}

// New builds a client from cfg alone. It never reads ~/.aws or other AWS
// settings, so a developer's own AWS account can't be used by mistake.
func New(cfg Config) *Store {
	client := s3.New(s3.Options{
		Region:       cfg.Region,
		BaseEndpoint: aws.String(cfg.Endpoint),
		Credentials:  credentials.NewStaticCredentialsProvider(cfg.AccessKeyID, cfg.SecretAccessKey, ""),
		// Neon only supports path-style URLs (endpoint/bucket/key).
		UsePathStyle: true,
		// Only send checksums when an operation needs them, as Neon recommends.
		RequestChecksumCalculation: aws.RequestChecksumCalculationWhenRequired,
		ResponseChecksumValidation: aws.ResponseChecksumValidationWhenRequired,
	})
	return &Store{client: client, bucket: cfg.Bucket}
}

// Check confirms the bucket exists and the credentials can reach it.
func (s *Store) Check(ctx context.Context) error {
	if _, err := s.client.HeadBucket(ctx, &s3.HeadBucketInput{Bucket: &s.bucket}); err != nil {
		return fmt.Errorf("photo bucket %q: %w", s.bucket, err)
	}
	return nil
}

func (s *Store) Put(ctx context.Context, name, contentType string, body io.ReadSeeker, size int64) error {
	_, err := s.client.PutObject(ctx, &s3.PutObjectInput{
		Bucket:        &s.bucket,
		Key:           aws.String(keyPrefix + name),
		Body:          body,
		ContentLength: aws.Int64(size),
		ContentType:   aws.String(contentType),
	})
	return err
}

// Get returns the photo's contents, which the caller must close.
func (s *Store) Get(ctx context.Context, name string) (Object, error) {
	out, err := s.client.GetObject(ctx, &s3.GetObjectInput{Bucket: &s.bucket, Key: aws.String(keyPrefix + name)})
	if err != nil {
		return Object{}, mapErr(err)
	}
	return Object{Body: out.Body, Size: aws.ToInt64(out.ContentLength), ETag: aws.ToString(out.ETag)}, nil
}

func (s *Store) Head(ctx context.Context, name string) (Object, error) {
	out, err := s.client.HeadObject(ctx, &s3.HeadObjectInput{Bucket: &s.bucket, Key: aws.String(keyPrefix + name)})
	if err != nil {
		return Object{}, mapErr(err)
	}
	return Object{Size: aws.ToInt64(out.ContentLength), ETag: aws.ToString(out.ETag)}, nil
}

// Delete removes a photo. Deleting one that doesn't exist is not an error.
func (s *Store) Delete(ctx context.Context, name string) error {
	_, err := s.client.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: &s.bucket, Key: aws.String(keyPrefix + name)})
	return err
}

// Count returns how many photos are stored. Tests use it to check for leftovers.
func (s *Store) Count(ctx context.Context) (int, error) {
	n := 0
	pages := s3.NewListObjectsV2Paginator(s.client, &s3.ListObjectsV2Input{Bucket: &s.bucket, Prefix: aws.String(keyPrefix)})
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return 0, err
		}
		n += len(page.Contents)
	}
	return n, nil
}

func mapErr(err error) error {
	var re *awshttp.ResponseError
	if errors.As(err, &re) && re.HTTPStatusCode() == http.StatusNotFound {
		return ErrNotFound
	}
	return err
}
