//go:build unit

package service

import (
	"context"
	"encoding/hex"
	"errors"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

const testTeamBearer = "sk-team.0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func TestTeamCredentialNamespaceRequiresTeamFeature(t *testing.T) {
	// This repository has no personal auth implementation. The team namespace must stop before that path.
	svc := &APIKeyService{apiKeyRepo: &apiKeyRepoStub{}}
	key, err := svc.GetByKey(context.Background(), testTeamBearer)
	require.ErrorIs(t, err, ErrAPIKeyNotFound)
	require.Nil(t, key)
}

func TestIssuedTeamCredentialHasSeparateNamespace(t *testing.T) {
	svc := &APIKeyService{}
	k := &APIKey{}
	raw := issueTeamCredential(k)
	require.True(t, validTeamCredential(raw))
	require.True(t, strings.HasPrefix(raw, k.TeamKeyPrefix))
	require.ErrorIs(t, svc.ValidateCustomKey(raw), ErrAPIKeyInvalidChars)
	// 任意前缀签发的个人 Key 都以 64 个十六进制字符结尾。
	_, err := hex.DecodeString(raw[len(raw)-64:])
	require.Error(t, err)
}

type teamDigestLookupErrorRepo struct {
	*apiKeyRepoStub
	err error
}

func (r teamDigestLookupErrorRepo) GetByTeamHashForAuth(context.Context, string) (*APIKey, error) {
	return nil, r.err
}

func (r teamDigestLookupErrorRepo) GetLegacyPersonalKeyForAuth(context.Context, string, string) (*APIKey, error) {
	panic("unexpected personal lookup after digest error")
}

func TestTeamCredentialLookupErrorFailsClosed(t *testing.T) {
	dbErr := errors.New("digest lookup failed")
	repo := teamDigestLookupErrorRepo{apiKeyRepoStub: &apiKeyRepoStub{}, err: dbErr}
	cache := &authCacheStub{getAuthCache: func(context.Context, string) (*APIKeyAuthCacheEntry, error) {
		t.Fatal("team-shaped credentials must bypass the personal cache")
		return nil, nil
	}}
	svc := NewAPIKeyService(repo, nil, nil, nil, nil, cache, &config.Config{APIKeyAuth: config.APIKeyAuthCacheConfig{L2TTLSeconds: 60}})
	for _, raw := range []string{testTeamBearer, issueTeamCredential(&APIKey{})} {
		key, err := svc.GetByKey(context.Background(), raw)
		require.ErrorIs(t, err, dbErr)
		require.Nil(t, key)
	}
	require.Empty(t, cache.setAuthKeys)
}

func TestMalformedTeamCredentialRejectedBeforeLookup(t *testing.T) {
	svc := &APIKeyService{apiKeyRepo: &apiKeyRepoStub{}}
	for _, raw := range []string{"sk-team.short", testTeamBearer + "-bad", "sk-team." + strings.Repeat("A", 64)} {
		key, err := svc.GetByKey(context.Background(), raw)
		require.ErrorIs(t, err, ErrAPIKeyNotFound)
		require.Nil(t, key)
	}
}

func TestPersonalUpdateRejectsTeamKey(t *testing.T) {
	teamID := int64(17)
	repo := &apiKeyRepoStub{apiKey: &APIKey{ID: 11, UserID: 9, TeamID: &teamID}}
	name := "new label"
	svc := &APIKeyService{apiKeyRepo: repo}
	_, err := svc.Update(context.Background(), 11, 9, UpdateAPIKeyRequest{Name: &name})
	require.ErrorIs(t, err, ErrAPIKeyNotFound)
	require.Empty(t, repo.updatedKeys)
}
