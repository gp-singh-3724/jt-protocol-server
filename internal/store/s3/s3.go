// Package s3 stores media artefacts in any S3-compatible object store.
//
// The same code serves AWS S3 and MinIO — the local stack runs the latter — so
// nothing here depends on AWS specifically. That matters beyond convenience:
// the media artefacts are the largest thing this platform stores, and keeping
// the storage layer portable is part of keeping the egress decision reversible.
package s3

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	awss3 "github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"

	"github.com/gurpreetsingh/jt-protocol-server/internal/store/blob"
)

// Options configures a Store.
type Options struct {
	// Bucket holds every artefact.
	Bucket string
	// Region is required by the SDK even for MinIO, which ignores it.
	Region string
	// Endpoint points at a non-AWS implementation. Empty uses AWS.
	Endpoint string
	// AccessKey and SecretKey authenticate. Empty falls back to the ambient
	// credential chain, which is what an instance role provides.
	AccessKey string
	SecretKey string
	// UsePathStyle is required by MinIO and by any endpoint without
	// bucket-name DNS.
	UsePathStyle bool
	// Timeout bounds a single operation.
	Timeout time.Duration
}

// DefaultOptions returns a local MinIO configuration.
func DefaultOptions(bucket string) Options {
	return Options{
		Bucket:       bucket,
		Region:       "ap-south-1",
		Endpoint:     "http://127.0.0.1:9000",
		AccessKey:    "minioadmin",
		SecretKey:    "minioadmin",
		UsePathStyle: true,
		Timeout:      30 * time.Second,
	}
}

// Store is an S3-backed blob store.
type Store struct {
	client  *awss3.Client
	bucket  string
	timeout time.Duration
}

// New connects a Store.
func New(ctx context.Context, opts Options) (*Store, error) {
	if opts.Bucket == "" {
		return nil, errors.New("s3: a bucket name is required")
	}
	if opts.Timeout <= 0 {
		opts.Timeout = 30 * time.Second
	}
	if opts.Region == "" {
		opts.Region = "ap-south-1"
	}

	loadOpts := []func(*awsconfig.LoadOptions) error{
		awsconfig.WithRegion(opts.Region),
	}
	if opts.AccessKey != "" {
		loadOpts = append(loadOpts, awsconfig.WithCredentialsProvider(
			credentials.NewStaticCredentialsProvider(opts.AccessKey, opts.SecretKey, "")))
	}

	cfg, err := awsconfig.LoadDefaultConfig(ctx, loadOpts...)
	if err != nil {
		return nil, fmt.Errorf("s3: load config: %w", err)
	}

	client := awss3.NewFromConfig(cfg, func(o *awss3.Options) {
		if opts.Endpoint != "" {
			o.BaseEndpoint = aws.String(opts.Endpoint)
		}
		o.UsePathStyle = opts.UsePathStyle
	})
	return &Store{client: client, bucket: opts.Bucket, timeout: opts.Timeout}, nil
}

// EnsureBucket creates the bucket when it does not exist. This is for the local
// stack; in production the bucket is created with its lifecycle rules by
// whatever provisions infrastructure.
func (s *Store) EnsureBucket(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, s.timeout)
	defer cancel()

	_, err := s.client.HeadBucket(ctx, &awss3.HeadBucketInput{Bucket: aws.String(s.bucket)})
	if err == nil {
		return nil
	}
	if _, err := s.client.CreateBucket(ctx, &awss3.CreateBucketInput{
		Bucket: aws.String(s.bucket),
	}); err != nil {
		var owned *types.BucketAlreadyOwnedByYou
		var exists *types.BucketAlreadyExists
		if errors.As(err, &owned) || errors.As(err, &exists) {
			return nil
		}
		return fmt.Errorf("s3: create bucket %s: %w", s.bucket, err)
	}
	return nil
}

// Put implements blob.Store.
func (s *Store) Put(ctx context.Context, key string, r io.Reader, meta map[string]string) (blob.Object, error) {
	ctx, cancel := context.WithTimeout(ctx, s.timeout)
	defer cancel()

	// The SDK needs a seekable body or a known length to avoid chunked
	// signing, which MinIO handles inconsistently. Media artefacts are already
	// bounded by admission control, so buffering is affordable and predictable.
	data, err := io.ReadAll(r)
	if err != nil {
		return blob.Object{}, fmt.Errorf("s3: read object %s: %w", key, err)
	}

	_, err = s.client.PutObject(ctx, &awss3.PutObjectInput{
		Bucket:        aws.String(s.bucket),
		Key:           aws.String(key),
		Body:          strings.NewReader(string(data)),
		ContentLength: aws.Int64(int64(len(data))),
		Metadata:      meta,
	})
	if err != nil {
		return blob.Object{}, fmt.Errorf("s3: put %s: %w", key, err)
	}
	return blob.Object{
		Key: key, Size: int64(len(data)), StoredAt: time.Now().UTC(), Meta: meta,
	}, nil
}

// Get implements blob.Store.
func (s *Store) Get(ctx context.Context, key string) (io.ReadCloser, blob.Object, error) {
	out, err := s.client.GetObject(ctx, &awss3.GetObjectInput{
		Bucket: aws.String(s.bucket),
		Key:    aws.String(key),
	})
	if err != nil {
		var missing *types.NoSuchKey
		if errors.As(err, &missing) {
			return nil, blob.Object{}, fmt.Errorf("%w: %s", blob.ErrNotFound, key)
		}
		return nil, blob.Object{}, fmt.Errorf("s3: get %s: %w", key, err)
	}
	obj := blob.Object{Key: key, Meta: out.Metadata}
	if out.ContentLength != nil {
		obj.Size = *out.ContentLength
	}
	if out.LastModified != nil {
		obj.StoredAt = *out.LastModified
	}
	return out.Body, obj, nil
}

// Stat implements blob.Store.
func (s *Store) Stat(ctx context.Context, key string) (blob.Object, error) {
	ctx, cancel := context.WithTimeout(ctx, s.timeout)
	defer cancel()

	out, err := s.client.HeadObject(ctx, &awss3.HeadObjectInput{
		Bucket: aws.String(s.bucket),
		Key:    aws.String(key),
	})
	if err != nil {
		var missing *types.NotFound
		if errors.As(err, &missing) {
			return blob.Object{}, fmt.Errorf("%w: %s", blob.ErrNotFound, key)
		}
		return blob.Object{}, fmt.Errorf("s3: stat %s: %w", key, err)
	}
	obj := blob.Object{Key: key, Meta: out.Metadata}
	if out.ContentLength != nil {
		obj.Size = *out.ContentLength
	}
	if out.LastModified != nil {
		obj.StoredAt = *out.LastModified
	}
	return obj, nil
}

// List implements blob.Store.
func (s *Store) List(ctx context.Context, prefix string, limit int) ([]blob.Object, error) {
	ctx, cancel := context.WithTimeout(ctx, s.timeout)
	defer cancel()

	in := &awss3.ListObjectsV2Input{
		Bucket: aws.String(s.bucket),
		Prefix: aws.String(prefix),
	}
	if limit > 0 {
		//nolint:gosec // G115: a caller-supplied page size, bounded well below int32
		in.MaxKeys = aws.Int32(int32(limit))
	}

	var out []blob.Object
	paginator := awss3.NewListObjectsV2Paginator(s.client, in)
	for paginator.HasMorePages() {
		page, err := paginator.NextPage(ctx)
		if err != nil {
			return nil, fmt.Errorf("s3: list %s: %w", prefix, err)
		}
		for _, o := range page.Contents {
			obj := blob.Object{Key: aws.ToString(o.Key)}
			if o.Size != nil {
				obj.Size = *o.Size
			}
			if o.LastModified != nil {
				obj.StoredAt = *o.LastModified
			}
			out = append(out, obj)
			if limit > 0 && len(out) >= limit {
				return out, nil
			}
		}
	}
	return out, nil
}

// Delete implements blob.Store.
func (s *Store) Delete(ctx context.Context, key string) error {
	ctx, cancel := context.WithTimeout(ctx, s.timeout)
	defer cancel()

	if _, err := s.client.DeleteObject(ctx, &awss3.DeleteObjectInput{
		Bucket: aws.String(s.bucket),
		Key:    aws.String(key),
	}); err != nil {
		return fmt.Errorf("s3: delete %s: %w", key, err)
	}
	return nil
}

// PresignGet returns a time-limited URL for one object.
//
// Evidence is served to a browser through one of these rather than proxied
// through the API: proxying a video clip would put it on the API's egress bill
// and its memory, for no benefit.
func (s *Store) PresignGet(ctx context.Context, key string, ttl time.Duration) (string, error) {
	presigner := awss3.NewPresignClient(s.client)
	req, err := presigner.PresignGetObject(ctx, &awss3.GetObjectInput{
		Bucket: aws.String(s.bucket),
		Key:    aws.String(key),
	}, awss3.WithPresignExpires(ttl))
	if err != nil {
		return "", fmt.Errorf("s3: presign %s: %w", key, err)
	}
	return req.URL, nil
}
