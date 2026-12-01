//go:build unit

package handler

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type canvasProvisioningRepoStub struct{ calls []int64 }

func (s *canvasProvisioningRepoStub) Ensure(_ context.Context, userID int64, purpose string) (*service.CanvasGroupProvisioningResult, error) {
	s.calls = append(s.calls, userID)
	return &service.CanvasGroupProvisioningResult{UserID: userID, Purpose: purpose, GroupID: 4, Name: "canvas-user-4-login", Status: "active"}, nil
}

func TestCanvasGroupProvisioningHandlerUsesJWTUser(t *testing.T) {
	gin.SetMode(gin.TestMode)
	repo := &canvasProvisioningRepoStub{}
	h := NewCanvasGroupProvisioningHandler(service.NewCanvasGroupProvisioningService(repo))
	r := gin.New()
	r.POST("/ensure", func(c *gin.Context) {
		c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 7})
		c.Next()
	}, h.Ensure)
	w := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/ensure", strings.NewReader(`{"purpose":"canvas-login","user_id":999}`))
	req.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(w, req)
	require.Equal(t, 200, w.Code)
	require.Equal(t, []int64{7}, repo.calls)
}
