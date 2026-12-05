package storage

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/smithy-go"

	"github.com/truvity/pdf/errs"
)

// S3 is a Store on one S3 bucket. The bucket's own policy (see deploy/)
// decides who may touch it; this code assumes only the Lambda role's rights:
// Get, Put, Delete and List on the prefixes it uses.
type S3 struct {
	client  *s3.Client
	presign *s3.PresignClient
	bucket  string
}

// NewS3 stores objects in bucket through client.
func NewS3(client *s3.Client, bucket string) *S3 {
	return &S3{client: client, presign: s3.NewPresignClient(client), bucket: bucket}
}

func notFound(err error) bool {
	var nf *types.NotFound
	var nk *types.NoSuchKey
	if errors.As(err, &nf) || errors.As(err, &nk) {
		return true
	}
	var api smithy.APIError
	if errors.As(err, &api) {
		switch api.ErrorCode() {
		case "NotFound", "NoSuchKey":
			return true
		}
	}
	return false
}

// Head implements Store.
func (s *S3) Head(ctx context.Context, key string) (Info, bool, error) {
	out, err := s.client.HeadObject(ctx, &s3.HeadObjectInput{Bucket: &s.bucket, Key: &key})
	if notFound(err) {
		return Info{}, false, nil
	}
	if err != nil {
		return Info{}, false, err
	}
	pages, _ := strconv.Atoi(out.Metadata["pages"])
	return Info{Size: aws.ToInt64(out.ContentLength), Pages: pages}, true, nil
}

// Get implements Store.
func (s *S3) Get(ctx context.Context, key string, limit int64) ([]byte, error) {
	out, err := s.client.GetObject(ctx, &s3.GetObjectInput{Bucket: &s.bucket, Key: &key})
	if notFound(err) {
		return nil, errs.New(errs.NotFound, "the object does not exist")
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = out.Body.Close() }()
	if n := aws.ToInt64(out.ContentLength); n > limit {
		return nil, errs.TooBig("the object exceeds the %d byte limit", limit)
	}
	b, err := io.ReadAll(io.LimitReader(out.Body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > limit {
		return nil, errs.TooBig("the object exceeds the %d byte limit", limit)
	}
	return b, nil
}

// Put implements Store. It sends If-None-Match: *, so S3 itself refuses to
// replace an existing object (412): two renders of one key both succeed and
// the first write wins, and the bytes are identical anyway.
func (s *S3) Put(ctx context.Context, key string, data []byte, pages int) (bool, error) {
	in := &s3.PutObjectInput{
		Bucket:         &s.bucket,
		Key:            &key,
		Body:           bytes.NewReader(data),
		ContentLength:  aws.Int64(int64(len(data))),
		ChecksumSHA256: aws.String(ChecksumHeader(SHA256Hex(data))),
		ContentType:    aws.String(contentTypeFor(key, data)),
		IfNoneMatch:    aws.String("*"),
	}
	if pages > 0 {
		in.Metadata = map[string]string{"pages": strconv.Itoa(pages)}
	}
	_, err := s.client.PutObject(ctx, in)
	if err == nil {
		return true, nil
	}
	var api smithy.APIError
	if errors.As(err, &api) {
		switch api.ErrorCode() {
		case "PreconditionFailed":
			return false, nil
		case "ConditionalRequestConflict":
			// A concurrent write of the same key is in flight: it is the
			// same content, so the object is (or is about to be) there.
			if _, ok, herr := s.Head(ctx, key); herr == nil && ok {
				return false, nil
			}
		}
	}
	return false, err
}

// Delete implements Store.
func (s *S3) Delete(ctx context.Context, key string) error {
	_, err := s.client.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: &s.bucket, Key: &key})
	if notFound(err) {
		return nil
	}
	return err
}

// PresignPut implements Store. The signature covers the key, the exact
// Content-Length and the SHA-256 checksum, so the URL can upload only these
// bytes; S3 verifies the checksum on receipt.
func (s *S3) PresignPut(ctx context.Context, key string, size int64, sha256hex string, ttl time.Duration) (Upload, error) {
	ttl = clampTTL(ttl)
	req, err := s.presign.PresignPutObject(ctx, &s3.PutObjectInput{
		Bucket:         &s.bucket,
		Key:            &key,
		ContentLength:  aws.Int64(size),
		ChecksumSHA256: aws.String(ChecksumHeader(sha256hex)),
	}, s3.WithPresignExpires(ttl))
	if err != nil {
		return Upload{}, err
	}
	headers := map[string]string{}
	for k, v := range req.SignedHeader {
		if strings.EqualFold(k, "host") || len(v) == 0 {
			continue
		}
		headers[http.CanonicalHeaderKey(k)] = v[0]
	}
	return Upload{URL: req.URL, Headers: headers, ExpiresAt: time.Now().Add(ttl)}, nil
}

// PresignGet implements Store.
func (s *S3) PresignGet(ctx context.Context, key string, ttl time.Duration) (string, error) {
	ttl = clampTTL(ttl)
	in := &s3.GetObjectInput{Bucket: &s.bucket, Key: &key}
	if strings.HasPrefix(key, "out/") {
		// The stored Content-Type (set from the bytes at Put) is served as it is.
		in.ResponseContentDisposition = aws.String("attachment")
	}
	req, err := s.presign.PresignGetObject(ctx, in, s3.WithPresignExpires(ttl))
	if err != nil {
		return "", err
	}
	return req.URL, nil
}

// MaxTTL is the longest a pre-signed URL lives: X-Amz-Expires is at most 300
// seconds, which the bucket policy's signature-age rule also enforces.
const MaxTTL = 5 * time.Minute

// clampTTL bounds a lifetime to (0, MaxTTL] and whole seconds, the unit of
// X-Amz-Expires.
func clampTTL(ttl time.Duration) time.Duration {
	if ttl <= 0 || ttl > MaxTTL {
		return MaxTTL
	}
	return ttl.Truncate(time.Second)
}

func contentTypeFor(key string, data []byte) string {
	if strings.HasPrefix(key, "out/") {
		return ContentTypeOf(data)
	}
	return "application/octet-stream"
}
