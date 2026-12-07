package httpgateway

import (
	"net/http"
	"strings"

	"github.com/mushroomyuan/vpp-backend/platform/authz"
)

// actionOf maps HTTP method (+ special path verbs) to catalog actions (§7.1).
func actionOf(method, path string) string {
	if strings.Contains(path, ":changeLifecycle") {
		return "change-lifecycle"
	}
	switch method {
	case http.MethodGet, http.MethodHead:
		return authz.ActionRead
	case http.MethodDelete:
		return "delete"
	case http.MethodPost, http.MethodPut, http.MethodPatch:
		return "write"
	default:
		return ""
	}
}

// resourceOf maps a request path to a catalog obj (§7.1 resource service
// table). Matching is segment-exact (split on "/") plus an exact custom-verb
// suffix, so a future route whose segment merely *contains* a known word
// (e.g. /endpoint-points) is never silently misclassified.
func resourceOf(path string) string {
	segs := strings.Split(strings.Trim(path, "/"), "/")

	// gRPC custom verbs ride the last segment as ":verb".
	if i := strings.LastIndex(segs[len(segs)-1], ":"); i >= 0 {
		last := segs[len(segs)-1]
		switch last[i:] {
		case ":submit":
			// /api/imports/{assets|cus|points}:submit — batch import maps to
			// the same permission object as the resource's plain CRUD.
			switch last[:i] {
			case "assets":
				return "resource:assets"
			case "cus":
				return "resource:cus"
			case "points":
				return "resource:points"
			}
		case ":move", ":batchMove", ":rename", ":changeLifecycle", ":exportTree":
			return "resource:tree"
		}
	}
	if hasSegment(segs, "points") {
		return "resource:points"
	}
	if hasSegment(segs, "capabilities") || hasSegment(segs, "cus") {
		return "resource:cus"
	}
	if idx := segmentIndex(segs, "resources"); idx >= 0 {
		// /resources/{id}/detail|children|breadcrumb are tree reads; plain
		// /resources CRUD belongs to assets.
		for _, s := range segs[idx+1:] {
			switch s {
			case "detail", "children", "breadcrumb":
				return "resource:tree"
			}
		}
		return "resource:assets"
	}
	if hasSegment(segs, "sites") {
		return "resource:sites"
	}
	return "resource:tree"
}

func hasSegment(segs []string, want string) bool {
	return segmentIndex(segs, want) >= 0
}

func segmentIndex(segs []string, want string) int {
	for i, s := range segs {
		if s == want {
			return i
		}
	}
	return -1
}
