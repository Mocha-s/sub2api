package service

import (
	"strings"

	"github.com/tidwall/gjson"
)

// IsGeminiImagesFamily 识别图片入口可接受的 Gemini 家族模型；供应商可在家族名两侧
// 添加前缀、版本或路由标签（如 [yu]gemini-nano-banana-3）。
func IsGeminiImagesFamily(model string) bool {
	model = strings.ToLower(strings.TrimSpace(model))
	return strings.Contains(model, "banana") || strings.Contains(model, "gemini")
}

// IsBananaImageModel 识别 Nano Banana 系列图片模型（含中转站自定义 SKU）。
func IsBananaImageModel(model string) bool {
	return strings.Contains(strings.ToLower(model), "banana")
}

// ChatRequestsImageOutput 只识别图片输出，不把聊天中的参考图当成生图请求。
func ChatRequestsImageOutput(model string, body []byte) bool {
	if IsGeminiImageGenerationRequest(model, nil) || isOpenAIImageGenerationModel(model) {
		return true
	}
	for _, modality := range gjson.GetBytes(body, "modalities").Array() {
		if strings.EqualFold(strings.TrimSpace(modality.String()), "image") {
			return true
		}
	}
	return false
}

// IsGeminiImageGenerationRequest 判断 Gemini 原生请求是否在生图。看图问答也带图片输入，
// 所以只依据模型或明确的图片输出意图判断。
func IsGeminiImageGenerationRequest(model string, body []byte) bool {
	if IsBananaImageModel(model) || isGeminiCompatibleImageModel(NormalizeGeminiModelID(model)) {
		return true
	}
	if !IsGeminiImagesFamily(model) {
		return false
	}
	if gjson.GetBytes(body, "generationConfig.imageConfig").Exists() {
		return true
	}
	for _, modality := range gjson.GetBytes(body, "generationConfig.responseModalities").Array() {
		if strings.EqualFold(strings.TrimSpace(modality.String()), "image") {
			return true
		}
	}
	return false
}
