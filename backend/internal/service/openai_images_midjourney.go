package service

import (
	"slices"
	"strings"

	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

// midjourneySpeedFlags 与苍元 billing_expr 一致：prompt 末尾的速度参数也决定计价档位。
var midjourneySpeedFlags = []string{"turbo", "fast", "relax"}

// midjourneyTierCandidatesFromJSON 按优先级返回 MJ 计费档位候选：动作 > 速度 > 高清。
func midjourneyTierCandidatesFromJSON(body []byte) []string {
	operation := gjson.GetBytes(body, "operation").String()
	if operation == "" {
		operation = gjson.GetBytes(body, "mj_operation").String()
	}
	hdValue := ""
	hd := gjson.GetBytes(body, "hd")
	if !hd.Exists() {
		hd = gjson.GetBytes(body, "mj.hd")
	}
	if hd.Type == gjson.True || hd.Type == gjson.False {
		hdValue = hd.String()
	}
	return midjourneyTierCandidatesFromFields(operation, gjson.GetBytes(body, "speed").String(), gjson.GetBytes(body, "prompt").String(), hdValue)
}

func midjourneyTierCandidatesFromFields(operation, speed, prompt, hd string) []string {
	var out []string
	if op := strings.ToLower(strings.TrimSpace(operation)); op != "" && op != "imagine" {
		out = append(out, op)
	}
	if sp := strings.ToLower(strings.TrimSpace(speed)); sp != "" {
		out = append(out, sp)
	} else {
		fields := strings.Fields(strings.ToLower(prompt))
		for _, flag := range midjourneySpeedFlags {
			if slices.Contains(fields, "--"+flag) {
				out = append(out, flag)
				break
			}
		}
	}
	switch strings.ToLower(strings.TrimSpace(hd)) {
	case "true":
		out = append(out, "hd")
	case "false":
		out = append(out, "sd")
	}
	return out
}

// stripMidjourneyClientAsync 删除客户端的 async：本站不代理上游任务查询，回执对客户端无用却会被计费。
// multipart 原样返回：表单里的 async 字段极少出现，日后出现由异步桥统一覆盖。
func stripMidjourneyClientAsync(body []byte, contentType string) ([]byte, error) {
	if !gjson.ValidBytes(body) || !gjson.GetBytes(body, "async").Exists() {
		return body, nil
	}
	return sjson.DeleteBytes(body, "async")
}

// resolveImageChannelTier 选第一个在渠道档位里有按次价的 MJ 候选；都没有时保持原尺寸档。
func resolveImageChannelTier(resolved *ResolvedPricing, sizeTier string, candidates []string) string {
	if resolved == nil {
		return sizeTier
	}
	for _, candidate := range candidates {
		wanted := NormalizeVideoBillingTierLabel(candidate)
		for _, tier := range resolved.RequestTiers {
			if tier.PerRequestPrice != nil && NormalizeVideoBillingTierLabel(tier.TierLabel) == wanted {
				return wanted
			}
		}
	}
	return sizeTier
}
