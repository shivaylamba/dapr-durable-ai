// Package blob is the object storage client. It speaks the S3 API, which Civo
// Object Store and the in-cluster development store both implement.
//
// Object bytes are streamed straight between the service and the bucket. They
// are not sent through the Dapr sidecar: the S3 output binding buffers whole
// objects in memory and is capped by the sidecar's body size limit, which is
// the wrong trade for documents of tens of megabytes.
package blob

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
)

// Config locates the bucket.
type Config struct {
	Endpoint       string // in-cluster endpoint, e.g. http://objectstore.data:9000
	PublicEndpoint string // endpoint browsers use for presigned URLs; defaults to Endpoint
	Region         string
	Bucket         string
	AccessKey      string
	SecretKey      string
	PathStyle      bool
}

// Info describes a stored object.
type Info struct {
	Size        int64
	ETag        string
	ContentType string
}

// ErrNotFound is returned when the object does not exist.
var ErrNotFound = errors.New("object not found")

// Client reads, deletes and presigns objects in one bucket.
type Client struct {
	bucket  string
	s3      *s3.Client
	presign *s3.PresignClient
}

// New builds a client.
func New(c Config) (*Client, error) {
	if c.Bucket == "" || c.Endpoint == "" {
		return nil, errors.New("blob: bucket and endpoint are required")
	}
	if c.Region == "" {
		c.Region = "us-east-1"
	}
	if c.PublicEndpoint == "" {
		c.PublicEndpoint = c.Endpoint
	}
	mk := func(endpoint string) *s3.Client {
		return s3.New(s3.Options{
			Region:       c.Region,
			BaseEndpoint: aws.String(endpoint),
			UsePathStyle: c.PathStyle,
			Credentials:  credentials.NewStaticCredentialsProvider(c.AccessKey, c.SecretKey, ""),
			// S3-compatible stores do not all accept the newer default checksums.
			RequestChecksumCalculation: aws.RequestChecksumCalculationWhenRequired,
			ResponseChecksumValidation: aws.ResponseChecksumValidationWhenRequired,
		})
	}
	return &Client{bucket: c.Bucket, s3: mk(c.Endpoint), presign: s3.NewPresignClient(mk(c.PublicEndpoint))}, nil
}

// PresignPut returns a URL the browser can PUT the object to directly.
func (c *Client) PresignPut(ctx context.Context, key, contentType string, ttl time.Duration) (string, error) {
	req, err := c.presign.PresignPutObject(ctx, &s3.PutObjectInput{
		Bucket: &c.bucket, Key: &key, ContentType: aws.String(contentType),
	}, s3.WithPresignExpires(ttl))
	if err != nil {
		return "", fmt.Errorf("presign put: %w", err)
	}
	return req.URL, nil
}

// Head returns object metadata.
func (c *Client) Head(ctx context.Context, key string) (Info, error) {
	out, err := c.s3.HeadObject(ctx, &s3.HeadObjectInput{Bucket: &c.bucket, Key: &key})
	if err != nil {
		if isNotFound(err) {
			return Info{}, ErrNotFound
		}
		return Info{}, fmt.Errorf("head %s: %w", key, err)
	}
	return Info{Size: aws.ToInt64(out.ContentLength), ETag: strings.Trim(aws.ToString(out.ETag), `"`),
		ContentType: aws.ToString(out.ContentType)}, nil
}

// Get opens the object for reading. The caller closes the body.
func (c *Client) Get(ctx context.Context, key string) (io.ReadCloser, Info, error) {
	out, err := c.s3.GetObject(ctx, &s3.GetObjectInput{Bucket: &c.bucket, Key: &key})
	if err != nil {
		if isNotFound(err) {
			return nil, Info{}, ErrNotFound
		}
		return nil, Info{}, fmt.Errorf("get %s: %w", key, err)
	}
	return out.Body, Info{Size: aws.ToInt64(out.ContentLength), ETag: strings.Trim(aws.ToString(out.ETag), `"`),
		ContentType: aws.ToString(out.ContentType)}, nil
}

// Put stores an object. Used by tests and seed tooling, not the upload path.
func (c *Client) Put(ctx context.Context, key, contentType string, body io.Reader) error {
	_, err := c.s3.PutObject(ctx, &s3.PutObjectInput{Bucket: &c.bucket, Key: &key, Body: body, ContentType: &contentType})
	return err
}

// Delete removes an object. Deleting a missing object is not an error.
func (c *Client) Delete(ctx context.Context, key string) error {
	_, err := c.s3.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: &c.bucket, Key: &key})
	if err != nil && !isNotFound(err) {
		return fmt.Errorf("delete %s: %w", key, err)
	}
	return nil
}

// Ready checks the bucket is reachable.
func (c *Client) Ready(ctx context.Context) error {
	_, err := c.s3.HeadBucket(ctx, &s3.HeadBucketInput{Bucket: &c.bucket})
	return err
}

func isNotFound(err error) bool {
	var nf *types.NotFound
	var nk *types.NoSuchKey
	return errors.As(err, &nf) || errors.As(err, &nk)
}
