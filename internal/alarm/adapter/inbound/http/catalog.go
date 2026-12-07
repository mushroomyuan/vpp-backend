package http

import (
	"net/http"
	"strings"

	"github.com/mushroomyuan/vpp-backend/platform/authz"
)

const catalogObject = "alarm:alerts"

func actionOf(method, path string) string {
	switch {
	case strings.HasSuffix(path, "/ack"):
		return "ack"
	case strings.HasSuffix(path, "/close"):
		return "close"
	case method == http.MethodGet || method == http.MethodHead:
		return authz.ActionRead
	default:
		return ""
	}
}

func resourceOf(path string) string {
	if strings.Contains(path, "/alarms") {
		return catalogObject
	}
	return ""
}
