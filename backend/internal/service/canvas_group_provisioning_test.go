//go:build unit

package service

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
)

type canvasGroupProvisioningRepositoryFake struct {
	calls  []canvasGroupProvisioningCall
	result *CanvasGroupProvisioningResult
	err    error
}

type canvasGroupProvisioningCall struct {
	userID  int64
	purpose string
}

func (f *canvasGroupProvisioningRepositoryFake) Ensure(_ context.Context, userID int64, purpose string) (*CanvasGroupProvisioningResult, error) {
	f.calls = append(f.calls, canvasGroupProvisioningCall{userID: userID, purpose: purpose})
	return f.result, f.err
}

func TestCanvasGroupProvisioningServiceEnsure(t *testing.T) {
	tests := []struct {
		name       string
		userID     int64
		purpose    string
		repoResult *CanvasGroupProvisioningResult
		repoErr    error
		wantErr    error
	}{
		{
			name:       "login",
			userID:     7,
			purpose:    CanvasGroupPurposeLogin,
			repoResult: &CanvasGroupProvisioningResult{UserID: 7, Purpose: CanvasGroupPurposeLogin, GroupID: 101, Status: "active"},
		},
		{
			name:       "fallback",
			userID:     7,
			purpose:    CanvasGroupPurposeFallback,
			repoResult: &CanvasGroupProvisioningResult{UserID: 7, Purpose: CanvasGroupPurposeFallback, GroupID: 102, Status: "active"},
		},
		{
			name:    "rejects unknown purpose",
			userID:  7,
			purpose: "admin",
			wantErr: ErrCanvasGroupProvisioningPurpose,
		},
		{
			name:    "rejects zero user",
			userID:  0,
			purpose: CanvasGroupPurposeLogin,
			wantErr: ErrCanvasGroupProvisioningUser,
		},
		{
			name:    "rejects negative user",
			userID:  -1,
			purpose: CanvasGroupPurposeLogin,
			wantErr: ErrCanvasGroupProvisioningUser,
		},
		{
			name:    "propagates repository error",
			userID:  7,
			purpose: CanvasGroupPurposeLogin,
			repoErr: ErrUserNotFound,
			wantErr: ErrUserNotFound,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo := &canvasGroupProvisioningRepositoryFake{result: tt.repoResult, err: tt.repoErr}
			svc := NewCanvasGroupProvisioningService(repo)

			got, err := svc.Ensure(context.Background(), tt.userID, tt.purpose)
			if tt.wantErr != nil {
				require.ErrorIs(t, err, tt.wantErr)
				require.Nil(t, got)
			} else {
				require.NoError(t, err)
				require.Equal(t, tt.repoResult, got)
			}

			if tt.wantErr == ErrCanvasGroupProvisioningPurpose || tt.wantErr == ErrCanvasGroupProvisioningUser {
				require.Empty(t, repo.calls)
			} else {
				require.Equal(t, []canvasGroupProvisioningCall{{userID: tt.userID, purpose: tt.purpose}}, repo.calls)
			}
		})
	}
}

func TestCanvasGroupProvisioningServiceEnsureRejectsInvalidRepositoryResult(t *testing.T) {
	tests := []struct {
		name   string
		result *CanvasGroupProvisioningResult
	}{
		{name: "nil result", result: nil},
		{name: "wrong user", result: &CanvasGroupProvisioningResult{UserID: 8, Purpose: CanvasGroupPurposeLogin, GroupID: 101, Status: "active"}},
		{name: "wrong purpose", result: &CanvasGroupProvisioningResult{UserID: 7, Purpose: CanvasGroupPurposeFallback, GroupID: 101, Status: "active"}},
		{name: "non-positive group", result: &CanvasGroupProvisioningResult{UserID: 7, Purpose: CanvasGroupPurposeLogin, GroupID: 0}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo := &canvasGroupProvisioningRepositoryFake{result: tt.result}
			svc := NewCanvasGroupProvisioningService(repo)

			got, err := svc.Ensure(context.Background(), 7, CanvasGroupPurposeLogin)
			require.ErrorIs(t, err, ErrCanvasGroupProvisioningResult)
			require.Nil(t, got)
			require.Equal(t, []canvasGroupProvisioningCall{{userID: 7, purpose: CanvasGroupPurposeLogin}}, repo.calls)
		})
	}
}

func TestCanvasGroupProvisioningServiceEnsurePreservesInputsAcrossCalls(t *testing.T) {
	repo := &canvasGroupProvisioningRepositoryFake{
		result: &CanvasGroupProvisioningResult{UserID: 7, Purpose: CanvasGroupPurposeLogin, GroupID: 101, Status: "active"},
	}
	svc := NewCanvasGroupProvisioningService(repo)

	first, err := svc.Ensure(context.Background(), 7, CanvasGroupPurposeLogin)
	require.NoError(t, err)
	require.Equal(t, int64(101), first.GroupID)

	repo.result = &CanvasGroupProvisioningResult{UserID: 8, Purpose: CanvasGroupPurposeFallback, GroupID: 102, Status: "active"}
	second, err := svc.Ensure(context.Background(), 8, CanvasGroupPurposeFallback)
	require.NoError(t, err)
	require.Equal(t, int64(102), second.GroupID)
	require.Equal(t, []canvasGroupProvisioningCall{
		{userID: 7, purpose: CanvasGroupPurposeLogin},
		{userID: 8, purpose: CanvasGroupPurposeFallback},
	}, repo.calls)
}

func TestCanvasGroupProvisioningServiceEnsurePropagatesRepositoryErrorUnchanged(t *testing.T) {
	repoErr := errors.New("repository unavailable")
	svc := NewCanvasGroupProvisioningService(&canvasGroupProvisioningRepositoryFake{err: repoErr})

	got, err := svc.Ensure(context.Background(), 7, CanvasGroupPurposeLogin)
	require.ErrorIs(t, err, repoErr)
	require.Nil(t, got)
}
