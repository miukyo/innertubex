package extraction

import (
	"strings"

	"github.com/miukyo/innertubex/models/response"
)

type playabilityFailure struct {
	status                     string
	reason                     string
	desktopLegacyAgeGateReason *int
	category                   ClientFailureKind
}

func toPlayabilityFailure(ps response.PlayabilityStatus) playabilityFailure {
	return playabilityFailure{
		status:                     ps.Status,
		reason:                     ps.Reason,
		desktopLegacyAgeGateReason: ps.DesktopLegacyAgeGateReason,
		category:                   classifyPlayabilityFailureKind(ps.Status, ps.DesktopLegacyAgeGateReason),
	}
}

func isConfirmedAgeGate(status string, desktopLegacyAgeGateReason *int) bool {
	if status == "AGE_CHECK_REQUIRED" || status == "AGE_VERIFICATION_REQUIRED" {
		return true
	}
	return status == "LOGIN_REQUIRED" && desktopLegacyAgeGateReason != nil && *desktopLegacyAgeGateReason > 0
}

func (f playabilityFailure) terminalReason() ResolveReason {
	switch {
	case f.status == "ERROR":
		return ReasonUnavailable
	case f.isAgeRestricted():
		return ReasonAgeRestricted
	default:
		return ""
	}
}

func (f playabilityFailure) isAgeRestricted() bool {
	st := strings.ToUpper(f.status)
	rs := strings.ToLower(f.reason)
	if isConfirmedAgeGate(st, f.desktopLegacyAgeGateReason) || st == "CONTENT_CHECK_REQUIRED" {
		return true
	}
	for _, sub := range []string{"confirm your age", "age-restricted", "age restricted", "age verification"} {
		if strings.Contains(rs, sub) {
			return true
		}
	}
	return false
}

func (f playabilityFailure) isUnavailable() bool {
	st := strings.ToUpper(f.status)
	rs := strings.ToLower(f.reason)
	switch st {
	case "ERROR", "UNPLAYABLE", "VIDEO_UNAVAILABLE", "LIVE_STREAM_OFFLINE":
		return true
	}
	for _, sub := range []string{"video unavailable", "not available", "private video", "has been removed"} {
		if strings.Contains(rs, sub) {
			return true
		}
	}
	return false
}

func isAccountGateStatus(status string) bool {
	switch status {
	case "LOGIN_REQUIRED", "AGE_CHECK_REQUIRED", "AGE_VERIFICATION_REQUIRED", "CONTENT_CHECK_REQUIRED":
		return true
	}
	return false
}

func classifyPlayabilityFailureKind(status string, desktopLegacyAgeGateReason *int) ClientFailureKind {
	st := strings.ToUpper(status)
	switch {
	case isConfirmedAgeGate(st, desktopLegacyAgeGateReason) || st == "CONTENT_CHECK_REQUIRED":
		return FailureKindPlayability
	case st == "UNPLAYABLE" || st == "VIDEO_UNAVAILABLE" || st == "LIVE_STREAM_OFFLINE":
		return FailureKindPlayability
	case st == "LOGIN_REQUIRED":
		return FailureKindToken
	default:
		return FailureKindPlayability
	}
}

func classifyPlayabilityFailures(failures []playabilityFailure) ResolveReason {
	for _, f := range failures {
		if f.isAgeRestricted() {
			return ReasonAgeRestricted
		}
	}
	for _, f := range failures {
		if f.isUnavailable() {
			return ReasonUnavailable
		}
	}
	return ""
}
