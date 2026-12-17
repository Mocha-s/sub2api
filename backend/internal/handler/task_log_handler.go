package handler

import (
	"bytes"
	"context"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/Wei-Shaw/sub2api/internal/pkg/pagination"
	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	middleware2 "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
)

type taskLogVideoContent interface {
	Content(ctx context.Context, params service.VideoTaskContentParams) (*service.VideoContentStream, error)
	AdminContent(ctx context.Context, params service.VideoTaskContentParams) (*service.VideoContentStream, error)
}

type taskLogCanvasContent interface {
	TaskLogContent(context.Context, int64, string, http.Header, string) (*service.VideoContentStream, error)
}

// TaskLogHandler 提供任务日志（视频 + 批量图片）的用户端与管理端接口。
type TaskLogHandler struct {
	repo     service.TaskLogRepository
	videos   taskLogVideoContent
	batches  service.BatchImageRepository
	download *service.BatchImageDownloadService
	images   *service.ImageTaskLogService
	canvas   taskLogCanvasContent
}

func NewTaskLogHandler(repo service.TaskLogRepository, videos *service.VideoTaskService, batches service.BatchImageRepository, download *service.BatchImageDownloadService, images *service.ImageTaskLogService, canvas *service.CanvasVideoWorker) *TaskLogHandler {
	return &TaskLogHandler{repo: repo, videos: videos, batches: batches, download: download, images: images, canvas: canvas}
}

// List 返回本人任务和作为 owner 可查看的团队任务。
// GET /api/v1/task-logs
func (h *TaskLogHandler) List(c *gin.Context) {
	subject, ok := middleware2.GetAuthSubjectFromContext(c)
	if !ok || subject.UserID <= 0 {
		response.Unauthorized(c, "User not authenticated")
		return
	}
	h.list(c, service.TaskLogFilter{ViewerID: subject.UserID, ExcludeUserDeleted: true}, false)
}

// AdminList 返回全部用户的任务，可按 user_id 筛选。
// GET /api/v1/admin/task-logs
func (h *TaskLogHandler) AdminList(c *gin.Context) {
	userID, _ := strconv.ParseInt(c.Query("user_id"), 10, 64)
	h.list(c, service.TaskLogFilter{UserID: userID}, true)
}

func (h *TaskLogHandler) list(c *gin.Context, filter service.TaskLogFilter, admin bool) {
	page, pageSize := response.ParsePagination(c)
	if pageSize > 100 {
		pageSize = 100
	}
	filter.Type = c.Query("type")
	filter.Status = c.Query("status")
	filter.Platform = strings.TrimSpace(c.Query("platform"))
	filter.TaskID = strings.TrimSpace(c.Query("task_id"))
	for name, dst := range map[string]**time.Time{"start": &filter.Start, "end": &filter.End} {
		value := c.Query(name)
		if value == "" {
			continue
		}
		ts, err := time.Parse(time.RFC3339, value)
		if err != nil {
			response.BadRequest(c, "invalid "+name)
			return
		}
		*dst = &ts
	}

	rows, result, err := h.repo.List(c.Request.Context(), pagination.PaginationParams{Page: page, PageSize: pageSize}, filter)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	for i := range rows {
		if admin {
			rows[i].RedactForList()
		} else {
			rows[i].RedactForUser()
		}
	}
	response.Paginated(c, rows, result.Total, page, pageSize)
}

// VideoContent 经网关代理返回本人已完成视频的内容，不暴露上游地址。
// GET /api/v1/task-logs/video/:task_id/content
func (h *TaskLogHandler) VideoContent(c *gin.Context) {
	subject, ok := middleware2.GetAuthSubjectFromContext(c)
	if !ok || subject.UserID <= 0 {
		response.Unauthorized(c, "User not authenticated")
		return
	}
	taskID := strings.TrimSpace(c.Param("task_id"))
	submitter, err := h.repo.VisibleSubmitter(c.Request.Context(), subject.UserID, service.TaskLogTypeVideo, taskID)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	if submitter == 0 {
		videoTaskServiceError(c, service.ErrVideoTaskNotFound)
		return
	}
	var stream *service.VideoContentStream
	if strings.HasPrefix(taskID, "task_canvas_") && h.canvas != nil {
		stream, err = h.canvas.TaskLogContent(c.Request.Context(), submitter, taskID, http.Header{"Range": c.Request.Header.Values("Range")}, c.Request.Method)
	} else {
		stream, err = h.videos.Content(c.Request.Context(), service.VideoTaskContentParams{
			UserID:       submitter,
			PublicTaskID: taskID,
			// 只转发 Range：面板请求里的登录凭证不能带给上游。
			Header: http.Header{"Range": c.Request.Header.Values("Range")},
			Method: c.Request.Method,
		})
	}
	if err != nil {
		videoTaskServiceError(c, err)
		return
	}
	writeVideoTaskContentStream(c, stream)
}

// Diagnostics contain provider payloads. Ownership of a task or team does not
// grant access, even if a handler is mounted outside the admin route group.
func requireTaskLogAdmin(c *gin.Context) bool {
	c.Header("Cache-Control", "private, no-store")
	if subject, ok := middleware2.GetAuthSubjectFromContext(c); !ok || subject.UserID <= 0 {
		response.Unauthorized(c, "User not authenticated")
		return false
	}
	if role, _ := middleware2.GetUserRoleFromContext(c); role != service.RoleAdmin {
		response.Forbidden(c, "Admin access required")
		return false
	}
	return true
}

func (h *TaskLogHandler) VideoDetail(c *gin.Context) {
	h.detail(c, service.TaskLogTypeVideo, false)
}

func (h *TaskLogHandler) ImageDetail(c *gin.Context) {
	h.detail(c, service.TaskLogTypeImage, false)
}

func (h *TaskLogHandler) AdminVideoDetail(c *gin.Context) {
	h.detail(c, service.TaskLogTypeVideo, true)
}

func (h *TaskLogHandler) AdminImageDetail(c *gin.Context) {
	h.detail(c, service.TaskLogTypeImage, true)
}

func (h *TaskLogHandler) detail(c *gin.Context, taskType string, admin bool) {
	var viewerID int64
	if admin {
		if !requireTaskLogAdmin(c) {
			return
		}
	} else {
		c.Header("Cache-Control", "private, no-store")
		subject, ok := middleware2.GetAuthSubjectFromContext(c)
		if !ok || subject.UserID <= 0 {
			response.Unauthorized(c, "User not authenticated")
			return
		}
		viewerID = subject.UserID
	}
	detail, err := h.repo.Detail(c.Request.Context(), viewerID, taskType, strings.TrimSpace(c.Param("task_id")))
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, detail)
}

func (h *TaskLogHandler) AdminVideoDiagnostics(c *gin.Context) {
	if !requireTaskLogAdmin(c) {
		return
	}
	detail, err := h.repo.AdminVideoDiagnostics(c.Request.Context(), c.Param("task_id"))
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, detail)
}

func (h *TaskLogHandler) AdminImageDiagnostics(c *gin.Context) {
	if !requireTaskLogAdmin(c) {
		return
	}
	detail, err := h.images.Diagnostics(c.Request.Context(), strings.TrimSpace(c.Param("task_id")))
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, detail)
}

func (h *TaskLogHandler) AdminVideoContent(c *gin.Context) {
	taskID := strings.TrimSpace(c.Param("task_id"))
	var stream *service.VideoContentStream
	var err error
	if strings.HasPrefix(taskID, "task_canvas_") && h.canvas != nil {
		stream, err = h.canvas.TaskLogContent(c.Request.Context(), 0, taskID, http.Header{"Range": c.Request.Header.Values("Range")}, c.Request.Method)
	} else {
		stream, err = h.videos.AdminContent(c.Request.Context(), service.VideoTaskContentParams{
			PublicTaskID: taskID, Header: http.Header{"Range": c.Request.Header.Values("Range")}, Method: c.Request.Method,
		})
	}
	if err != nil {
		videoTaskServiceError(c, err)
		return
	}
	writeVideoTaskContentStream(c, stream)
}

func (h *TaskLogHandler) ImageContent(c *gin.Context) {
	subject, ok := middleware2.GetAuthSubjectFromContext(c)
	if !ok || subject.UserID <= 0 {
		response.Unauthorized(c, "User not authenticated")
		return
	}
	ownerID := subject.UserID
	if h.repo != nil {
		submitter, err := h.repo.VisibleSubmitter(c.Request.Context(), subject.UserID, service.TaskLogTypeImage, strings.TrimSpace(c.Param("task_id")))
		if err != nil {
			response.ErrorFrom(c, err)
			return
		}
		if submitter == 0 {
			response.ErrorFrom(c, service.ErrImageTaskNotFound)
			return
		}
		ownerID = submitter
	}
	h.imageContent(c, ownerID)
}
func (h *TaskLogHandler) AdminImageContent(c *gin.Context) { h.imageContent(c, 0) }
func (h *TaskLogHandler) imageContent(c *gin.Context, userID int64) {
	index, err := strconv.Atoi(c.DefaultQuery("index", "0"))
	if err != nil || index < 0 {
		response.BadRequest(c, "invalid image index")
		return
	}
	data, contentType, err := h.images.Content(c.Request.Context(), userID, strings.TrimSpace(c.Param("task_id")), index)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	c.Header("Cache-Control", "private, no-store")
	c.Header("X-Content-Type-Options", "nosniff")
	c.Header("Content-Type", contentType)
	http.ServeContent(c.Writer, c.Request, "", time.Time{}, bytes.NewReader(data))
}

// BatchImageDownload 打包下载本人的批量图片结果。
// GET /api/v1/task-logs/batch-image/:batch_id/download
func (h *TaskLogHandler) BatchImageDownload(c *gin.Context) {
	subject, ok := middleware2.GetAuthSubjectFromContext(c)
	if !ok || subject.UserID <= 0 {
		response.Unauthorized(c, "User not authenticated")
		return
	}
	h.batchImageDownload(c, subject.UserID)
}

// AdminBatchImageDownload 打包下载任意用户的批量图片结果。
// GET /api/v1/admin/task-logs/batch-image/:batch_id/download
func (h *TaskLogHandler) AdminBatchImageDownload(c *gin.Context) {
	h.batchImageDownload(c, 0)
}

// userID 为 0 表示不限用户（管理端）。
func (h *TaskLogHandler) batchImageDownload(c *gin.Context, userID int64) {
	batchID := c.Param("batch_id")
	submitter := int64(0)
	if userID > 0 {
		var err error
		submitter, err = h.repo.VisibleSubmitter(c.Request.Context(), userID, service.TaskLogTypeBatchImage, batchID)
		if err != nil {
			response.ErrorFrom(c, err)
			return
		}
		if submitter == 0 {
			batchImageError(c, service.ErrBatchImageJobNotFound)
			return
		}
	}
	job, err := h.batches.GetBatchImageJobByBatchID(c.Request.Context(), batchID)
	if err != nil {
		batchImageError(c, err)
		return
	}
	if job.APIKeyID == nil || (userID > 0 && (job.UserID != submitter || job.UserDeletedAt != nil)) {
		batchImageError(c, service.ErrBatchImageJobNotFound)
		return
	}

	c.Header("Content-Type", "application/zip")
	c.Header("Content-Disposition", service.BatchImageContentDispositionAttachment(batchID+".zip"))
	c.Header("Cache-Control", "private, no-store")
	c.Header("X-Content-Type-Options", "nosniff")
	owner := service.BatchImageOwner{UserID: job.UserID, APIKeyID: *job.APIKeyID}
	result, err := h.download.StreamZip(c.Request.Context(), owner, batchID, service.BatchImageZipOptions{IncludeManifest: true}, c.Writer)
	if err != nil && (result == nil || !c.Writer.Written()) {
		batchImageError(c, err)
	}
}
