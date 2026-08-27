package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"time"

	"github.com/gurpreetsingh/jt-protocol-server/internal/store/blob"
	"github.com/gurpreetsingh/jt-protocol-server/internal/store/s3"
)

// s3KeysEnv name the environment variables holding static object-store
// credentials.
//
// Environment rather than flags, because a flag is visible in `ps` to every
// user on the machine. On AWS neither is needed: the instance role supplies
// credentials through the ambient chain, which is the arrangement to prefer
// because there is no key to leak or rotate.
const (
	s3AccessKeyEnv = "JT_S3_ACCESS_KEY"
	//nolint:gosec // G101: an environment variable name, not a credential
	s3SecretKeyEnv = "JT_S3_SECRET_KEY"
)

// blobFlags declares the object-store flags every ingesting component shares.
type blobFlags struct {
	bucket   string
	endpoint string
	region   string
	pathes   bool
	root     string
}

// registerBlobFlags adds the object-store flags to a flag set.
//
// rootUsage differs per component because what it stores differs, and a flag
// description that says "files" tells an operator nothing about what they lose
// by leaving it on local disk.
func registerBlobFlags(fs *flag.FlagSet, rootFlag, rootUsage string) *blobFlags {
	b := &blobFlags{}
	fs.StringVar(&b.root, rootFlag, "", rootUsage)
	fs.StringVar(&b.bucket, "s3-bucket", "", "object storage bucket; takes precedence over the filesystem root")
	fs.StringVar(&b.endpoint, "s3-endpoint", "", "S3-compatible endpoint; empty uses AWS")
	fs.StringVar(&b.region, "s3-region", "ap-south-1", "bucket region")
	fs.BoolVar(&b.pathes, "s3-path-style", false, "path-style addressing, which MinIO requires")
	return b
}

// open returns the store these flags describe.
//
// Three tiers, in order of durability: a bucket, a directory, or memory. The
// choice is logged rather than left implicit, because the difference between
// them is whether evidence survives the instance it was written on — and on a
// terminated instance, a directory and memory are the same thing.
func (b *blobFlags) open(ctx context.Context, log *slog.Logger, what string) (blob.Store, error) {
	switch {
	case b.bucket != "":
		store, err := s3.New(ctx, s3.Options{
			Bucket:       b.bucket,
			Region:       b.region,
			Endpoint:     b.endpoint,
			AccessKey:    os.Getenv(s3AccessKeyEnv),
			SecretKey:    os.Getenv(s3SecretKeyEnv),
			UsePathStyle: b.pathes || b.endpoint != "",
			Timeout:      30 * time.Second,
		})
		if err != nil {
			return nil, fmt.Errorf("object storage: %w", err)
		}
		log.Info("object storage ready", "holds", what, "bucket", b.bucket, "endpoint", b.endpoint)
		return store, nil

	case b.root != "":
		store, err := blob.NewDir(b.root, nil)
		if err != nil {
			return nil, err
		}
		log.Warn("storing on local disk; a terminated instance takes this with it",
			"holds", what, "root", b.root, "action", "pass --s3-bucket in a deployment")
		return store, nil

	default:
		log.Warn("storing in memory; nothing survives a restart",
			"holds", what, "action", "pass --s3-bucket or the filesystem root")
		return blob.NewMemory(nil), nil
	}
}
