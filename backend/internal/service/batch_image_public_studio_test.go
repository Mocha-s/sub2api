//go:build unit

package service

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestStudioChargeRefBatchReplay(t *testing.T) {
	svc, _, _, _, _ := newTestBatchImagePublicService(true)
	owner := testBatchImageOwner()
	owner.TeamID = i64p(5)
	submit := func(ref string) (*BatchImagePublicBatch, error) {
		return svc.Submit(WithStudioChargeRef(t.Context(), ref), owner, validBatchImageSubmitRequest(), "order")
	}
	first, err := submit("batch.A")
	require.NoError(t, err)
	replay, err := submit("batch.A")
	require.NoError(t, err)
	require.Equal(t, first.ID, replay.ID)
	for _, ref := range []string{"batch.B", ""} {
		_, err = submit(ref)
		require.ErrorIs(t, err, ErrBatchImageIdempotencyConflict)
	}
}

func TestStudioChargeRefLegacyTeamBatchReplay(t *testing.T) {
	svc, repo, _, _, _ := newTestBatchImagePublicService(true)
	owner := testBatchImageOwner()
	owner.TeamID = i64p(5)
	req := validBatchImageSubmitRequest()
	normalized, err := svc.validateSubmitRequest(req)
	require.NoError(t, err)
	repo.jobs["legacy"] = &BatchImageJob{
		BatchID: "legacy", UserID: owner.UserID, APIKeyID: &owner.APIKeyID, TeamID: owner.TeamID,
		IdempotencyKey: batchImageStringPtr("order"), RequestHash: batchImageStringPtr(HashBatchImageSubmitRequest(normalized)),
	}
	old, err := svc.Submit(t.Context(), owner, req, "order")
	require.NoError(t, err)
	require.Equal(t, "legacy", old.ID)
	_, err = svc.Submit(WithStudioChargeRef(t.Context(), "new"), owner, req, "order")
	require.ErrorIs(t, err, ErrBatchImageIdempotencyConflict)
}
