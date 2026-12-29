package service

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"strings"
	"time"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/util/urlvalidator"
)

const (
	videoReferenceDownloadTimeout = 60 * time.Second
	// 上游单个参考视频上限 200 MiB；moov 在文件尾时需读完整个文件。
	videoReferenceMaxBytes     = 256 << 20
	videoReferenceMaxMoovBytes = 64 << 20
)

// videoReferenceOpener 打开一个参考视频 URL 的字节流，调用方负责关闭。
type videoReferenceOpener func(ctx context.Context, account *Account, rawURL string) (io.ReadCloser, error)

func referenceDurationUnreadable(format string, args ...any) error {
	return infraerrors.Newf(http.StatusBadRequest, "VIDEO_TASK_REFERENCE_DURATION_UNREADABLE",
		"reference video duration could not be determined: "+format, args...)
}

// probeReferenceVideoSeconds 返回全部参考视频实际时长之和（向上取整秒）；任一视频读不出时长即拒绝。
func probeReferenceVideoSeconds(ctx context.Context, account *Account, payload map[string]any, open videoReferenceOpener) (int, error) {
	sources, ok := collectReferenceVideoSources(payload)
	if !ok || len(sources) == 0 {
		return 0, referenceDurationUnreadable("every reference video must be an http(s) URL or a data URI")
	}
	total := 0.0
	for i, src := range sources {
		seconds, err := referenceVideoSourceSeconds(ctx, account, src, open)
		if err != nil {
			return 0, referenceDurationUnreadable("reference video #%d: %v", i+1, err)
		}
		total += seconds
	}
	// 容器时长常带毫秒级尾差（如 8.008s），留 1ms 容差后向上取整。
	seconds := int(math.Ceil(total - 0.001))
	if seconds < 1 || seconds > videoTaskMaxSeconds {
		return 0, referenceDurationUnreadable("total duration %.3fs is outside 1-%d seconds", total, videoTaskMaxSeconds)
	}
	return seconds, nil
}

func referenceVideoSourceSeconds(ctx context.Context, account *Account, src string, open videoReferenceOpener) (float64, error) {
	if strings.HasPrefix(strings.ToLower(src), "data:") {
		header, data, found := strings.Cut(src, ",")
		if !found || !strings.Contains(strings.ToLower(header), ";base64") {
			return 0, errors.New("data URI must be base64 encoded")
		}
		return mp4DurationSeconds(base64.NewDecoder(base64.StdEncoding, strings.NewReader(strings.TrimSpace(data))))
	}
	if open == nil {
		return 0, errors.New("reference video download is not configured")
	}
	body, err := open(ctx, account, src)
	if err != nil {
		return 0, err
	}
	defer func() { _ = body.Close() }()
	return mp4DurationSeconds(io.LimitReader(body, videoReferenceMaxBytes))
}

// collectReferenceVideoSources 与 hasReferenceVideos 覆盖同一组字段；ok=false 表示存在无法定位地址的参考视频。
func collectReferenceVideoSources(payload map[string]any) ([]string, bool) {
	var sources []string
	ok := true
	var add func(v any)
	add = func(v any) {
		switch x := v.(type) {
		case string:
			if s := strings.TrimSpace(x); s != "" {
				sources = append(sources, s)
			}
		case []any:
			for _, item := range x {
				add(item)
			}
		case map[string]any:
			if len(x) == 0 {
				return
			}
			if src := videoReferenceURL(x); src != "" {
				sources = append(sources, src)
			} else {
				ok = false
			}
		}
	}
	for _, key := range referenceVideoFields {
		v := payload[key]
		if _, isString := v.(string); isString && key == "referenceVideos" {
			continue
		}
		add(v)
	}
	parts, _ := payload["content"].([]any)
	for _, part := range parts {
		m, _ := part.(map[string]any)
		kind, _ := m["type"].(string)
		role, _ := m["role"].(string)
		if !strings.Contains(strings.ToLower(kind), "video") && !strings.Contains(strings.ToLower(role), "video") {
			continue
		}
		if src := videoReferenceURL(m); src != "" {
			sources = append(sources, src)
		} else {
			ok = false
		}
	}
	return sources, ok
}

func videoReferenceURL(m map[string]any) string {
	for _, key := range []string{"url", "video_url", "video", "uri"} {
		switch x := m[key].(type) {
		case string:
			if s := strings.TrimSpace(x); s != "" {
				return s
			}
		case map[string]any:
			if s, _ := x["url"].(string); strings.TrimSpace(s) != "" {
				return strings.TrimSpace(s)
			}
		}
	}
	return ""
}

// mp4DurationSeconds 顺序读取 MP4/MOV 顶层 box，跳过非 moov 内容，从 moov/mvhd 取时长。
func mp4DurationSeconds(r io.Reader) (float64, error) {
	moov, err := readMP4Moov(r)
	if err != nil {
		return 0, err
	}
	return mvhdDurationSeconds(moov)
}

func readMP4Moov(r io.Reader) ([]byte, error) {
	var header [16]byte
	for {
		if _, err := io.ReadFull(r, header[:8]); err != nil {
			if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
				return nil, errors.New("not an MP4/MOV file or moov box not found")
			}
			return nil, err
		}
		size := uint64(binary.BigEndian.Uint32(header[:4]))
		kind := string(header[4:8])
		headerLen := uint64(8)
		toEOF := size == 0
		switch size {
		case 1:
			if _, err := io.ReadFull(r, header[8:16]); err != nil {
				return nil, errors.New("truncated MP4 box header")
			}
			size, headerLen = binary.BigEndian.Uint64(header[8:16]), 16
		case 0:
			if kind != "moov" {
				return nil, errors.New("moov box not found")
			}
			size = headerLen + videoReferenceMaxMoovBytes + 1
		}
		if size < headerLen || size > math.MaxInt64 {
			return nil, errors.New("invalid MP4 box size")
		}
		bodyLen := size - headerLen
		if kind == "moov" {
			if !toEOF && bodyLen > videoReferenceMaxMoovBytes {
				return nil, errors.New("moov box is too large")
			}
			moov, err := io.ReadAll(io.LimitReader(r, int64(bodyLen)))
			if err != nil {
				return nil, err
			}
			if len(moov) > videoReferenceMaxMoovBytes || (!toEOF && uint64(len(moov)) != bodyLen) {
				return nil, errors.New("invalid moov box length")
			}
			return moov, nil
		}
		if _, err := io.CopyN(io.Discard, r, int64(bodyLen)); err != nil {
			return nil, errors.New("moov box not found")
		}
	}
}

func mvhdDurationSeconds(moov []byte) (float64, error) {
	mvhd, _, err := mp4Child(moov, "mvhd")
	if err != nil {
		return 0, err
	}
	return parseMvhd(mvhd)
}

// Return the remaining siblings so callers can visit every track in one pass.
func mp4Child(data []byte, kind string) (box, rest []byte, err error) {
	for len(data) > 0 {
		if len(data) < 8 {
			return nil, nil, io.ErrUnexpectedEOF
		}
		size := uint64(binary.BigEndian.Uint32(data))
		headerLen := uint64(8)
		if size == 1 && len(data) >= 16 {
			size, headerLen = binary.BigEndian.Uint64(data[8:]), 16
		} else if size == 0 {
			size = uint64(len(data))
		}
		if size < headerLen || size > uint64(len(data)) {
			return nil, nil, errors.New("invalid MP4 child box")
		}
		if string(data[4:8]) == kind {
			return data[headerLen:size], data[size:], nil
		}
		data = data[size:]
	}
	return nil, nil, io.EOF
}

func parseMvhd(b []byte) (float64, error) {
	timescale, duration, err := mp4Timing(b)
	if err != nil {
		return 0, err
	}
	return float64(duration) / float64(timescale), nil
}

// mvhd and mdhd use the same versioned timescale and duration offsets.
func mp4Timing(b []byte) (uint32, uint64, error) {
	var timescale uint32
	var duration uint64
	switch {
	case len(b) >= 32 && b[0] == 1:
		timescale, duration = binary.BigEndian.Uint32(b[20:24]), binary.BigEndian.Uint64(b[24:32])
		if duration == math.MaxUint64 {
			duration = 0
		}
	case len(b) >= 20 && b[0] == 0:
		timescale, duration = binary.BigEndian.Uint32(b[12:16]), uint64(binary.BigEndian.Uint32(b[16:20]))
		if duration == math.MaxUint32 {
			duration = 0
		}
	default:
		return 0, 0, errors.New("unsupported MP4 time header")
	}
	if timescale == 0 || duration == 0 {
		return 0, 0, errors.New("MP4 time header has no duration")
	}
	return timescale, duration, nil
}

// openVideoReferenceURL 经账户代理下载用户提供的参考视频；拒绝回环/私网等目的地（含每次重定向）。
func (s *OpenAIGatewayService) openVideoReferenceURL(ctx context.Context, account *Account, rawURL string) (io.ReadCloser, error) {
	if s == nil || s.httpUpstream == nil {
		return nil, errors.New("http upstream is not configured")
	}
	if account == nil {
		return nil, errors.New("account is required")
	}
	// Preserve path and signed query suffixes exactly as supplied to the provider.
	downloadURL := strings.TrimSpace(rawURL)
	if _, err := urlvalidator.ValidateURLFormat(downloadURL, true); err != nil {
		return nil, fmt.Errorf("invalid url: %w", err)
	}
	if err := rejectPrivateImageHost(downloadURL); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(WithHTTPUpstreamPublicHostsOnly(ctx), videoReferenceDownloadTimeout)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, downloadURL, nil)
	if err != nil {
		cancel()
		return nil, err
	}
	proxyURL := ""
	if account.ProxyID != nil && account.Proxy != nil {
		proxyURL = account.Proxy.URL()
	}
	resp, err := s.httpUpstream.Do(req, proxyURL, account.ID, account.Concurrency)
	if err != nil {
		cancel()
		return nil, fmt.Errorf("download failed: %w", err)
	}
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		_ = resp.Body.Close()
		cancel()
		return nil, fmt.Errorf("download returned status %d", resp.StatusCode)
	}
	return cancelOnCloseBody{ReadCloser: resp.Body, cancel: cancel}, nil
}

type cancelOnCloseBody struct {
	io.ReadCloser
	cancel context.CancelFunc
}

func (b cancelOnCloseBody) Close() error {
	err := b.ReadCloser.Close()
	b.cancel()
	return err
}
