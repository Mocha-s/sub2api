//go:build unit

package repository

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

func TestImageStorageSigningRetentionCap(t *testing.T) {
	for _, hours := range []int{0, 24, 72, 168} {
		t.Run(fmt.Sprint(hours), func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.Copy(io.Discard, r.Body)
				w.WriteHeader(200)
			}))
			defer server.Close()
			storage, err := NewS3ImageStorage(context.Background(), &config.ImageStorageConfig{
				Endpoint: server.URL, Region: "us-east-1", Bucket: "images", Prefix: "images/",
				AccessKeyID: "test", SecretAccessKey: "test", ForcePathStyle: true, PresignExpiry: hours,
			})
			require.NoError(t, err)
			raw, err := storage.Save(context.Background(), "images/imgtask_test-0.png", "image/png", []byte("image"))
			require.NoError(t, err)
			u, err := url.Parse(raw)
			require.NoError(t, err)
			want := "259199" // floor to seconds, never extend past the upload's 72h deadline
			if hours == 24 {
				want = "86400"
			}
			require.Equal(t, want, u.Query().Get("X-Amz-Expires"))
		})
	}
}

func TestImageStorageSweepPrivateManagedPrefixAndPagination(t *testing.T) {
	now := time.Now().UTC()
	var deletes []string
	var tokens []string
	failDelete := true
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			tokens = append(tokens, r.URL.Query().Get("continuation-token"))
			require.Equal(t, "images/", r.URL.Query().Get("prefix"))
			require.Equal(t, "100", r.URL.Query().Get("max-keys"))
			if r.URL.Query().Get("continuation-token") == "" {
				fmt.Fprintf(w, `<ListBucketResult><IsTruncated>true</IsTruncated><NextContinuationToken>page2</NextContinuationToken><Contents><Key>images/imgtask_00000000000000000000000000000000-0.png</Key><LastModified>%s</LastModified></Contents><Contents><Key>images/imgtask_11111111111111111111111111111111-0.png</Key><LastModified>%s</LastModified></Contents></ListBucketResult>`, now.Add(-72*time.Hour).Format(time.RFC3339), now.Add(-72*time.Hour).Format(time.RFC3339))
			} else {
				fmt.Fprintf(w, `<ListBucketResult><IsTruncated>false</IsTruncated><Contents><Key>images/imgtask_22222222222222222222222222222222-0.png</Key><LastModified>%s</LastModified></Contents><Contents><Key>backups/backup.sql</Key><LastModified>%s</LastModified></Contents><Contents><Key>images/public.png</Key><LastModified>%s</LastModified></Contents><Contents><Key>images/video-reference/task_33333333333333333333333333333333-referenceImages-0.png</Key><LastModified>%s</LastModified></Contents><Contents><Key>images/video-reference/backup.sql</Key><LastModified>%s</LastModified></Contents></ListBucketResult>`, now.Format(time.RFC3339), now.Add(-100*time.Hour).Format(time.RFC3339), now.Add(-100*time.Hour).Format(time.RFC3339), now.Add(-72*time.Hour).Format(time.RFC3339), now.Add(-72*time.Hour).Format(time.RFC3339))
			}
		case http.MethodDelete:
			deletes = append(deletes, r.URL.Path)
			if failDelete && strings.Contains(r.URL.Path, "imgtask_00000000000000000000000000000000") {
				w.WriteHeader(403)
				fmt.Fprint(w, `<Error><Code>AccessDenied</Code></Error>`)
			} else {
				w.WriteHeader(204)
			}
		}
	}))
	defer server.Close()
	for _, prefix := range []string{"", "/", "../", "backups/", "images/../backups/"} {
		storage, err := NewS3ImageStorage(context.Background(), &config.ImageStorageConfig{Endpoint: server.URL, Region: "us-east-1", Bucket: "images", Prefix: prefix, AccessKeyID: "test", SecretAccessKey: "test", ForcePathStyle: true})
		require.NoError(t, err)
		cleaner, ok := any(storage).(interface {
			CleanupExpired(context.Context, time.Time) error
		})
		require.True(t, ok, "private image storage must provide bounded cleanup")
		require.Error(t, cleaner.CleanupExpired(context.Background(), now))
	}
	require.Empty(t, tokens)
	storage, err := NewS3ImageStorage(context.Background(), &config.ImageStorageConfig{Endpoint: server.URL, Region: "us-east-1", Bucket: "images", Prefix: "images/", AccessKeyID: "test", SecretAccessKey: "test", ForcePathStyle: true})
	require.NoError(t, err)
	cleaner := any(storage).(interface {
		CleanupExpired(context.Context, time.Time) error
	})
	require.Error(t, cleaner.CleanupExpired(context.Background(), now))
	require.Error(t, cleaner.CleanupExpired(context.Background(), now))
	require.Equal(t, []string{"", "page2"}, tokens, "a failed object must not starve later pages")
	require.Contains(t, deletes, "/images/images/imgtask_11111111111111111111111111111111-0.png")
	require.Contains(t, deletes, "/images/images/video-reference/task_33333333333333333333333333333333-referenceImages-0.png")
	failDelete = false
	require.NoError(t, cleaner.CleanupExpired(context.Background(), now))
	require.Equal(t, []string{"", "page2", ""}, tokens)
	require.GreaterOrEqual(t, len(deletes), 5, "failed objects are retried without rewinding the listing")
	for _, key := range deletes {
		require.NotContains(t, key, "backup")
		require.NotContains(t, key, "public")
		require.NotContains(t, key, "22222222222222222222222222222222", "fresh objects stay untouched")
	}
}

func TestTopazSourceSaveSignAndCleanupScope(t *testing.T) {
	now := time.Now().UTC()
	var uploaded []byte
	var ifNoneMatch string
	var uploadedKey, contentType string
	var deleted []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodPut:
			ifNoneMatch = r.Header.Get("If-None-Match")
			uploadedKey = r.URL.Path
			contentType = r.Header.Get("Content-Type")
			uploaded, _ = io.ReadAll(r.Body)
			w.WriteHeader(http.StatusOK)
		case http.MethodGet:
			fmt.Fprintf(w, `<ListBucketResult><IsTruncated>false</IsTruncated><Contents><Key>private/topaz-source/1790000000-00000000000000000000000000000000.mp4</Key><LastModified>%s</LastModified></Contents><Contents><Key>private/topaz-source/not-owned.source</Key><LastModified>%s</LastModified></Contents><Contents><Key>private/imgtask_00000000000000000000000000000000-0.png</Key><LastModified>%s</LastModified></Contents></ListBucketResult>`, now.Add(-73*time.Hour).Format(time.RFC3339), now.Add(-73*time.Hour).Format(time.RFC3339), now.Add(-73*time.Hour).Format(time.RFC3339))
		case http.MethodDelete:
			deleted = append(deleted, r.URL.Path)
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	defer server.Close()
	storage, err := NewS3ImageStorage(context.Background(), &config.ImageStorageConfig{Endpoint: server.URL, Region: "us-east-1", Bucket: "images", Prefix: "private/", AccessKeyID: "test", SecretAccessKey: "test", ForcePathStyle: true, PresignExpiry: 72})
	require.NoError(t, err)
	body := strings.NewReader("\x00\x00\x00\x18ftypisomlarge video body")
	ref, err := storage.SaveTopazSource(context.Background(), body)
	require.NoError(t, err)
	require.Equal(t, "\x00\x00\x00\x18ftypisomlarge video body", string(uploaded))
	require.Contains(t, uploadedKey, ".mp4")
	require.Equal(t, "video/mp4", contentType)
	require.Equal(t, "*", ifNoneMatch)
	require.Regexp(t, `^topaz-source:[0-9]{10}:[0-9a-f]{32}:(\.mp4|\.mov):[0-9a-f]{64}$`, ref)

	cleaner := any(storage).(interface {
		CleanupExpired(context.Context, time.Time) error
	})
	require.NoError(t, cleaner.CleanupExpired(context.Background(), now))
	require.Len(t, deleted, 2)
	require.Contains(t, strings.Join(deleted, " "), "/private/topaz-source/1790000000-00000000000000000000000000000000.mp4")
	require.NotContains(t, strings.Join(deleted, " "), "not-owned")

	storage.client, err = newS3Client(context.Background(), s3ClientParams{Endpoint: "https://objects.example.test", Region: "us-east-1", AccessKeyID: "test", SecretAccessKey: "test", ForcePathStyle: true})
	require.NoError(t, err)
	rawURL, err := storage.TopazSourceURL(context.Background(), ref)
	require.NoError(t, err)
	parsed, err := url.Parse(rawURL)
	require.NoError(t, err)
	require.Equal(t, "https", parsed.Scheme)
	require.Contains(t, parsed.Path, "/images/private/topaz-source/")
	require.Contains(t, parsed.Path, ".mp4")
	expires, err := strconv.Atoi(parsed.Query().Get("X-Amz-Expires"))
	require.NoError(t, err)
	require.InDelta(t, 72*3600, expires, 10)
	storage.presignExpiry = 6 * time.Hour
	shortURL, err := storage.TopazSourceURL(t.Context(), ref)
	require.NoError(t, err)
	short, err := url.Parse(shortURL)
	require.NoError(t, err)
	require.Equal(t, "21600", short.Query().Get("X-Amz-Expires"))
	require.NotContains(t, ref, "X-Amz-")

	otherPrefix, err := NewS3ImageStorage(context.Background(), &config.ImageStorageConfig{Endpoint: "https://objects.example.test", Region: "us-east-1", Bucket: "images", Prefix: "other/", AccessKeyID: "test", SecretAccessKey: "test", ForcePathStyle: true})
	require.NoError(t, err)
	_, err = otherPrefix.TopazSourceURL(context.Background(), ref)
	require.Error(t, err)
	for _, badRef := range []string{"", "topaz-source:invalid", strings.Replace(ref, "topaz-source:", "topaz-source:../", 1)} {
		_, err = storage.TopazSourceURL(context.Background(), badRef)
		require.Error(t, err)
	}

}

func TestTopazSourceUsesSharedMediaRetention(t *testing.T) {
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	var deleted []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			fmt.Fprintf(w, `<ListBucketResult><IsTruncated>false</IsTruncated>`+
				`<Contents><Key>private/topaz-source/1790000000-00000000000000000000000000000071.mov</Key><LastModified>%s</LastModified></Contents>`+
				`<Contents><Key>private/topaz-source/1790000000-00000000000000000000000000000072.mp4</Key><LastModified>%s</LastModified></Contents>`+
				`<Contents><Key>private/topaz-source/1790000000-00000000000000000000000000000073.mov</Key><LastModified>%s</LastModified></Contents>`+
				`<Contents><Key>private/imgtask_00000000000000000000000000000071-0.png</Key><LastModified>%s</LastModified></Contents></ListBucketResult>`,
				now.Add(-71*time.Hour).Format(time.RFC3339), now.Add(-72*time.Hour).Format(time.RFC3339),
				now.Add(-73*time.Hour).Format(time.RFC3339), now.Add(-71*time.Hour).Format(time.RFC3339))
			return
		}
		if r.Method == http.MethodDelete {
			deleted = append(deleted, r.URL.Path)
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	defer server.Close()
	storage, err := NewS3ImageStorage(context.Background(), &config.ImageStorageConfig{Endpoint: server.URL, Region: "us-east-1", Bucket: "images", Prefix: "private/", AccessKeyID: "test", SecretAccessKey: "test", ForcePathStyle: true})
	require.NoError(t, err)
	require.NoError(t, storage.CleanupExpired(context.Background(), now))
	require.Len(t, deleted, 2)
	deletedKeys := strings.Join(deleted, " ")
	require.Contains(t, deletedKeys, "00000000000000000000000000000072.mp4")
	require.Contains(t, deletedKeys, "00000000000000000000000000000073.mov")
	require.NotContains(t, deletedKeys, "00000000000000000000000000000071.mov")
	require.NotContains(t, deletedKeys, "imgtask_", "images younger than 72 hours are retained")
}

func TestTopazSourceMOVUsesQuickTimeMediaTypeAndExtension(t *testing.T) {
	var contentType, uploadedKey string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		contentType = r.Header.Get("Content-Type")
		uploadedKey = r.URL.Path
		_, _ = io.Copy(io.Discard, r.Body)
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()
	storage, err := NewS3ImageStorage(context.Background(), &config.ImageStorageConfig{Endpoint: server.URL, Region: "us-east-1", Bucket: "images", Prefix: "private/", AccessKeyID: "test", SecretAccessKey: "test", ForcePathStyle: true})
	require.NoError(t, err)
	_, err = storage.SaveTopazSource(context.Background(), strings.NewReader("\x00\x00\x00\x18ftypqt  video"))
	require.NoError(t, err)
	require.Equal(t, "video/quicktime", contentType)
	require.Contains(t, uploadedKey, ".mov")
}

func TestTopazSourceRejectsExpiredAndNonHTTPSSigning(t *testing.T) {
	storage, err := NewS3ImageStorage(context.Background(), &config.ImageStorageConfig{Endpoint: "http://objects.example.test", Region: "us-east-1", Bucket: "images", Prefix: "private/", AccessKeyID: "test", SecretAccessKey: "test", ForcePathStyle: true})
	require.NoError(t, err)
	nonce := make([]byte, 16)
	ref := storage.topazSourceRef(time.Now().Add(-25*time.Hour).Unix(), nonce, ".mp4")
	_, err = storage.TopazSourceURL(context.Background(), ref)
	require.Error(t, err)
	ref = storage.topazSourceRef(time.Now().Add(time.Hour).Unix(), nonce, ".mp4")
	_, err = storage.TopazSourceURL(context.Background(), ref)
	require.Error(t, err, "a valid reference still cannot produce a public HTTP URL")
}
