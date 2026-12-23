package service

import "context"

// MegaAI receives reference images exactly as provided by the caller. In
// particular, valid HTTP(S) URLs must not be downloaded or copied into
// Sub2API-compatible object storage. Data URIs are forwarded unchanged too,
// preserving the default adapter behavior for clients that send inline media.
func (a *megaAiVideoAdapter) prepareInlineImages(_ context.Context, body []byte) ([]byte, error) {
	return append([]byte(nil), body...), nil
}
