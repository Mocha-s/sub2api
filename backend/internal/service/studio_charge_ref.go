package service

import (
	"context"
	"regexp"
)

type studioChargeRefKey struct{}

var studioChargeRefPattern = regexp.MustCompile(`^[A-Za-z0-9._-]{1,128}$`)

// ParseStudioChargeRef accepts an absent field but never treats invalid input as absent.
func ParseStudioChargeRef(values []string) (string, bool) {
	if len(values) == 0 {
		return "", true
	}
	if len(values) != 1 || !studioChargeRefPattern.MatchString(values[0]) {
		return "", false
	}
	return values[0], true
}

func WithStudioChargeRef(ctx context.Context, ref string) context.Context {
	if ref == "" {
		return ctx
	}
	return context.WithValue(ctx, studioChargeRefKey{}, ref)
}

func StudioChargeRefFromContext(ctx context.Context) string {
	ref, _ := ctx.Value(studioChargeRefKey{}).(string)
	return ref
}

// A missing reference must preserve the request fingerprint of pre-Studio jobs.
func studioRequestHash(ctx context.Context, teamID *int64, original string) string {
	if ref := StudioChargeRefFromContext(ctx); teamID != nil && ref != "" {
		return HashUsageRequestPayload([]byte(original + "|studio:" + ref))
	}
	return original
}
