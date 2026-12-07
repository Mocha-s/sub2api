//go:build unit

package service

import (
	"context"
	"testing"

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

func TestPersonalUpdateRejectsTeamKey(t *testing.T) {
	teamID := int64(17)
	repo := &apiKeyRepoStub{apiKey: &APIKey{ID: 11, UserID: 9, TeamID: &teamID}}
	name := "new label"
	svc := &APIKeyService{apiKeyRepo: repo}
	_, err := svc.Update(context.Background(), 11, 9, UpdateAPIKeyRequest{Name: &name})
	require.ErrorIs(t, err, ErrAPIKeyNotFound)
	require.Empty(t, repo.updatedKeys)
}
