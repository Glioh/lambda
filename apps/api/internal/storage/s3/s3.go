// Package s3 implements private R2 object storage using the S3 protocol.
package s3

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	signer "github.com/aws/aws-sdk-go-v2/aws/signer/v4"
	"github.com/aws/aws-sdk-go-v2/credentials"
	sdk "github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"

	"github.com/Glioh/lambda/apps/api/internal/storage"
)

// Store owns an R2 bucket; credentials are explicit and never read from the environment.
type Store struct {
	client *sdk.Client
	bucket string
}

// New connects to endpoint using static credentials and region auto.
func New(client *http.Client, endpoint, bucket, accessKey, secret string) *Store {
	return &Store{
		client: sdk.New(
			sdk.Options{
				Region:                     "auto",
				BaseEndpoint:               aws.String(endpoint),
				Credentials:                credentials.NewStaticCredentialsProvider(accessKey, secret, ""),
				HTTPClient:                 client,
				RequestChecksumCalculation: aws.RequestChecksumCalculationWhenRequired,
				ResponseChecksumValidation: aws.ResponseChecksumValidationWhenRequired,
			},
		),
		bucket: bucket,
	}
}

// UploadURL signs the exact MIME, byte length and private cache policy for five minutes.
func (s *Store) UploadURL(ctx context.Context, key, mime string, size int64) (storage.Upload, error) {
	result, err := sdk.NewPresignClient(s.client).
		PresignPutObject(ctx, &sdk.PutObjectInput{Bucket: &s.bucket, Key: &key, ContentType: &mime, ContentLength: &size, CacheControl: aws.String("private, immutable")}, func(o *sdk.PresignOptions) { o.Expires = 5 * time.Minute })
	if err != nil {
		return storage.Upload{}, err
	}

	return storage.Upload{URL: result.URL, Headers: result.SignedHeader}, nil
}

type bucketSigner struct{ at time.Time }

func (s bucketSigner) PresignHTTP(
	ctx context.Context,
	creds aws.Credentials,
	r *http.Request,
	hash, service, region string,
	_ time.Time,
	opts ...func(*signer.SignerOptions),
) (string, http.Header, error) {
	return signer.NewSigner().PresignHTTP(ctx, creds, r, hash, service, region, s.at, opts...)
}

// ReadURL is stable within an hour and valid until the end of the following hour.
func (s *Store) ReadURL(ctx context.Context, key string, now time.Time) (string, error) {
	at := now.UTC().Truncate(time.Hour)

	result, err := sdk.NewPresignClient(s.client, func(o *sdk.PresignOptions) { o.Presigner = bucketSigner{at: at} }).
		PresignGetObject(ctx, &sdk.GetObjectInput{Bucket: &s.bucket, Key: &key}, func(o *sdk.PresignOptions) { o.Expires = 2 * time.Hour })
	if err != nil {
		return "", err
	}

	return result.URL, nil
}

// Head returns object size without downloading its body.
func (s *Store) Head(ctx context.Context, key string) (storage.Object, error) {
	r, err := s.client.HeadObject(ctx, &sdk.HeadObjectInput{Bucket: &s.bucket, Key: &key})
	if err != nil {
		return storage.Object{}, err
	}

	return storage.Object{Key: key, Size: aws.ToInt64(r.ContentLength), Modified: aws.ToTime(r.LastModified)}, nil
}

// Get refuses responses larger than limit, including dishonest Content-Length headers.
func (s *Store) Get(ctx context.Context, key string, limit int64) ([]byte, error) {
	r, err := s.client.GetObject(ctx, &sdk.GetObjectInput{Bucket: &s.bucket, Key: &key})
	if err != nil {
		return nil, err
	}
	defer func() { _ = r.Body.Close() }()

	data, err := io.ReadAll(io.LimitReader(r.Body, limit+1))
	if err != nil {
		return nil, err
	}

	if int64(len(data)) > limit {
		return nil, fmt.Errorf("object exceeds %d bytes", limit)
	}

	return data, nil
}

// Put stores a validated object which has never had a public upload capability.
func (s *Store) Put(ctx context.Context, key, mime string, data []byte) error {
	_, err := s.client.PutObject(
		ctx,
		&sdk.PutObjectInput{
			Bucket:       &s.bucket,
			Key:          &key,
			ContentType:  &mime,
			CacheControl: aws.String("private, immutable"),
			Body:         bytes.NewReader(data),
		},
	)

	return err
}

// Delete removes an object idempotently.
func (s *Store) Delete(ctx context.Context, key string) error {
	_, err := s.client.DeleteObject(ctx, &sdk.DeleteObjectInput{Bucket: &s.bucket, Key: &key})
	return err
}

// List visits objects under Lambda's user prefix, one page at a time.
func (s *Store) List(ctx context.Context, visit func(storage.Object) error) error {
	pages := sdk.NewListObjectsV2Paginator(
		s.client,
		&sdk.ListObjectsV2Input{Bucket: &s.bucket, Prefix: aws.String("u/")},
	)
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return err
		}

		for _, o := range page.Contents {
			if err := visit(
				storage.Object{
					Key:      aws.ToString(o.Key),
					Size:     aws.ToInt64(o.Size),
					Modified: aws.ToTime(o.LastModified),
				},
			); err != nil {
				return err
			}
		}
	}

	return nil
}

// ConfigureCORS restricts direct browser uploads and reads to explicit app origins.
func (s *Store) ConfigureCORS(ctx context.Context, origins []string) error {
	_, err := s.client.PutBucketCors(
		ctx,
		&sdk.PutBucketCorsInput{
			Bucket: &s.bucket,
			CORSConfiguration: &types.CORSConfiguration{
				CORSRules: []types.CORSRule{
					{
						AllowedOrigins: origins,
						AllowedMethods: []string{"PUT", "GET", "HEAD"},
						AllowedHeaders: []string{"Content-Type", "Content-Length", "Cache-Control"},
						ExposeHeaders:  []string{"ETag"},
						MaxAgeSeconds:  aws.Int32(3600),
					},
				},
			},
		},
	)

	return err
}
