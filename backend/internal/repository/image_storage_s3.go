package repository

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/servertiming"
	"github.com/Wei-Shaw/sub2api/internal/service"
)

// S3ImageStorage 用 S3 兼容对象存储实现 service.ImageStorage。
type S3ImageStorage struct {
	client        *s3.Client
	bucket        string
	publicBaseURL string
	presignExpiry time.Duration
	prefix        string
	cursor        *string
	retryKeys     map[string]struct{}
	topazMACKey   [32]byte
}

var _ service.ImageStorage = (*S3ImageStorage)(nil)

var retainedImageKey = regexp.MustCompile(`^(imgtask_[0-9a-f]{32}|video-reference/task_[0-9a-f]{32}-(images|referenceImages))-[0-9]+\.(png|jpg|webp|gif)$`)
var retainedTopazSourceKey = regexp.MustCompile(`^topaz-source/[0-9]{10}-[0-9a-f]{32}\.(mp4|mov|source)$`)

const topazSourceRetention = 24 * time.Hour

// NewS3ImageStorage 依据配置构造 S3 图片存储（调用方应先确认 cfg.Active()）。
func NewS3ImageStorage(ctx context.Context, cfg *config.ImageStorageConfig) (*S3ImageStorage, error) {
	client, err := newS3Client(ctx, s3ClientParams{
		Endpoint:        cfg.Endpoint,
		Region:          cfg.Region,
		AccessKeyID:     cfg.AccessKeyID,
		SecretAccessKey: cfg.SecretAccessKey,
		ForcePathStyle:  cfg.ForcePathStyle,
	})
	if err != nil {
		return nil, err
	}

	expiry := time.Duration(cfg.PresignExpiry) * time.Hour
	if cfg.PresignExpiry <= 0 || cfg.PresignExpiry > 72 {
		expiry = service.MediaRetention
	}

	keyHash := sha256.Sum256([]byte(cfg.Endpoint + "\x00" + cfg.Bucket + "\x00" + cfg.Prefix + "\x00" + cfg.AccessKeyID + "\x00" + cfg.SecretAccessKey))
	return &S3ImageStorage{
		topazMACKey:   keyHash,
		client:        client,
		bucket:        cfg.Bucket,
		publicBaseURL: strings.TrimRight(cfg.PublicBaseURL, "/"),
		presignExpiry: expiry,
		prefix:        cfg.Prefix,
	}, nil
}

// Save 上传图片字节，返回可访问 URL：配了 public_base_url 则返回公开直链，否则返回 presigned 临时链接。
func (s *S3ImageStorage) Save(ctx context.Context, key, contentType string, data []byte) (string, error) {
	// Anchor before upload: signing latency must not renew an object's retention window.
	deadline := time.Now().Add(service.MediaRetention)
	finish := servertiming.ObserveDependency(ctx, "s3")
	_, err := s.client.PutObject(ctx, &s3.PutObjectInput{
		Bucket:      &s.bucket,
		Key:         &key,
		Body:        bytes.NewReader(data),
		ContentType: &contentType,
	})
	finish()
	if err != nil {
		return "", fmt.Errorf("S3 PutObject: %w", err)
	}

	if s.publicBaseURL != "" {
		return s.publicBaseURL + "/" + strings.TrimLeft(key, "/"), nil
	}

	presignClient := s3.NewPresignClient(s.client)
	expiry := min(s.presignExpiry, time.Until(deadline).Truncate(time.Second))
	if expiry <= 0 {
		return "", fmt.Errorf("image retention deadline elapsed")
	}
	result, err := presignClient.PresignGetObject(ctx, &s3.GetObjectInput{
		Bucket: &s.bucket,
		Key:    &key,
	}, s3.WithPresignExpires(expiry))
	if err != nil {
		return "", fmt.Errorf("presign url: %w", err)
	}
	return result.URL, nil
}

// SaveTopazSource streams a private source video into a unique, immutable object.
func (s *S3ImageStorage) SaveTopazSource(ctx context.Context, body io.ReadSeeker) (string, error) {
	if s.publicBaseURL != "" || !service.SafeImageRetentionPrefix(s.prefix) {
		return "", fmt.Errorf("Topaz source storage requires a private store and a safe dedicated prefix")
	}
	var header [12]byte
	if _, err := body.Seek(0, io.SeekStart); err != nil {
		return "", fmt.Errorf("rewind Topaz source: %w", err)
	}
	if _, err := io.ReadFull(body, header[:]); err != nil {
		return "", fmt.Errorf("read Topaz source format: %w", err)
	}
	if string(header[4:8]) != "ftyp" {
		return "", fmt.Errorf("Topaz source must be an MP4 or MOV video")
	}
	contentType, extension := "video/mp4", ".mp4"
	if string(header[8:12]) == "qt  " {
		contentType, extension = "video/quicktime", ".mov"
	}
	if _, err := body.Seek(0, io.SeekStart); err != nil {
		return "", fmt.Errorf("rewind Topaz source: %w", err)
	}
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return "", fmt.Errorf("create Topaz source reference: %w", err)
	}
	deadline := time.Now().Add(topazSourceRetention).Unix()
	key := s.prefix + "topaz-source/" + strconv.FormatInt(deadline, 10) + "-" + hex.EncodeToString(nonce[:]) + extension
	star := "*"
	finish := servertiming.ObserveDependency(ctx, "s3")
	_, err := s.client.PutObject(ctx, &s3.PutObjectInput{Bucket: &s.bucket, Key: &key, Body: body, ContentType: aws.String(contentType), IfNoneMatch: &star})
	finish()
	if err != nil {
		return "", fmt.Errorf("S3 Topaz source upload: %w", err)
	}
	ref := s.topazSourceRef(deadline, nonce[:], extension)
	return ref, nil
}

// TopazSourceURL creates a fresh bounded GET signature for a verified source reference.
func (s *S3ImageStorage) TopazSourceURL(ctx context.Context, ref string) (string, error) {
	if s.publicBaseURL != "" || !service.SafeImageRetentionPrefix(s.prefix) {
		return "", fmt.Errorf("Topaz source storage is unavailable")
	}
	parts := strings.Split(ref, ":")
	if len(parts) != 5 || parts[0] != "topaz-source" || len(parts[2]) != 32 || (parts[3] != ".mp4" && parts[3] != ".mov") || len(parts[4]) != 64 {
		return "", fmt.Errorf("invalid Topaz source reference")
	}
	deadline, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil || time.Now().Unix() >= deadline {
		return "", fmt.Errorf("Topaz source has expired")
	}
	nonce, err := hex.DecodeString(parts[2])
	if err != nil || len(nonce) != 16 || !hmac.Equal([]byte(parts[4]), []byte(s.topazMAC(deadline, nonce, parts[3]))) {
		return "", fmt.Errorf("Topaz source reference is unavailable")
	}
	key := s.prefix + "topaz-source/" + parts[1] + "-" + parts[2] + parts[3]
	expiry := min(s.presignExpiry, time.Until(time.Unix(deadline, 0)).Truncate(time.Second))
	if expiry <= 0 {
		return "", fmt.Errorf("Topaz source has expired")
	}
	result, err := s3.NewPresignClient(s.client).PresignGetObject(ctx, &s3.GetObjectInput{Bucket: &s.bucket, Key: &key}, s3.WithPresignExpires(expiry))
	if err != nil {
		return "", fmt.Errorf("presign Topaz source URL: %w", err)
	}
	if !strings.HasPrefix(result.URL, "https://") {
		return "", fmt.Errorf("Topaz source URL requires a public HTTPS endpoint")
	}
	return result.URL, nil
}

func (s *S3ImageStorage) topazSourceRef(deadline int64, nonce []byte, extension string) string {
	return "topaz-source:" + strconv.FormatInt(deadline, 10) + ":" + hex.EncodeToString(nonce) + ":" + extension + ":" + s.topazMAC(deadline, nonce, extension)
}

func (s *S3ImageStorage) topazMAC(deadline int64, nonce []byte, extension string) string {
	mac := hmac.New(sha256.New, s.topazMACKey[:])
	fmt.Fprintf(mac, "%s\x00%s\x00%d\x00%x\x00%s", s.bucket, s.prefix, deadline, nonce, extension)
	return hex.EncodeToString(mac.Sum(nil))
}

// CleanupExpired advances one page per cycle despite individual failures.
// At most100 failed keys are retried per pass; others are revisited when traversal wraps.
func (s *S3ImageStorage) CleanupExpired(ctx context.Context, now time.Time) error {
	if s.publicBaseURL != "" || !service.SafeImageRetentionPrefix(s.prefix) {
		return fmt.Errorf("image retention requires a private store and a safe dedicated image prefix")
	}
	maxKeys := int32(100)
	page, err := s.client.ListObjectsV2(ctx, &s3.ListObjectsV2Input{
		Bucket: &s.bucket, Prefix: &s.prefix, MaxKeys: &maxKeys, ContinuationToken: s.cursor,
	})
	if err != nil {
		return fmt.Errorf("list expired images: %w", err)
	}
	var deleteErr error
	attempted := make(map[string]struct{}, len(s.retryKeys))
	remove := func(key string) {
		attempted[key] = struct{}{}
		if _, err := s.client.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: &s.bucket, Key: &key}); err != nil {
			deleteErr = errors.Join(deleteErr, fmt.Errorf("delete expired image: %w", err))
			if len(s.retryKeys) < 100 {
				if s.retryKeys == nil {
					s.retryKeys = make(map[string]struct{})
				}
				s.retryKeys[key] = struct{}{}
			}
		} else {
			delete(s.retryKeys, key)
		}
	}
	for key := range s.retryKeys {
		remove(key)
	}
	for _, object := range page.Contents {
		if object.Key == nil || object.LastModified == nil {
			continue
		}
		key := *object.Key
		topazSourceKey := strings.HasPrefix(key, s.prefix) && retainedTopazSourceKey.MatchString(strings.TrimPrefix(key, s.prefix))
		retention := service.MediaRetention
		if topazSourceKey {
			retention = topazSourceRetention
		}
		if object.LastModified.After(now.Add(-retention)) {
			continue
		}
		if _, ok := attempted[key]; ok {
			continue
		}
		relative := strings.TrimPrefix(key, s.prefix)
		// Only gateway-generated objects, not arbitrary public/backup objects under a misconfigured prefix.
		if !strings.HasPrefix(key, s.prefix) || !(retainedImageKey.MatchString(relative) || retainedTopazSourceKey.MatchString(relative)) {
			continue
		}
		remove(key)
	}
	s.cursor = nil
	if page.IsTruncated != nil && *page.IsTruncated {
		if page.NextContinuationToken == nil || *page.NextContinuationToken == "" {
			return fmt.Errorf("image listing truncated without continuation token")
		}
		s.cursor = page.NextContinuationToken
	}
	return deleteErr
}
