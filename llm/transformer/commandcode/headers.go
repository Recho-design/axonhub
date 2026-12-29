// 职责: 解析并校验 Command Code Provider API 所需的会话标识请求头。
// 关联文件:
//   llm/transformer/commandcode/outbound.go
//   internal/server/biz/channel_llm.go
// 遵循的 Rules:
//   .agents/rules/go-general.md
// 注意事项:
//   Command Code 要求会话 ID 为 1-256 位可见 ASCII 字符，且不能为 "null" 或 "undefined"。

package commandcode

import (
	"net/http"
	"strings"
)

const (
	// SessionHeader is Command Code's primary conversation identifier header.
	SessionHeader = "CommandCode-Session-Id"

	maxSessionIDLength = 256
)

// acceptedSessionHeaders lists inbound session headers in priority order,
// matching Command Code's documented header fallback list.
var acceptedSessionHeaders = []string{
	SessionHeader,
	"X-Claude-Code-Session-Id",
	"Session-Id",
	"Session_id",
	"X-Session-Affinity",
	"X-Deepseek-Harness-Session-Id",
	"Agent-Session-Id",
	"X-Session-Id",
}

// GetSessionIDFromHeaders returns the first valid Command Code session identifier
// from the inbound request headers.
func GetSessionIDFromHeaders(headers http.Header) string {
	if headers == nil {
		return ""
	}

	for _, header := range acceptedSessionHeaders {
		if sessionID := normalizeSessionID(headers.Get(header)); sessionID != "" {
			return sessionID
		}
	}

	return ""
}

// normalizeSessionID validates a candidate session ID against Command Code's rules:
// 1..256 printable ASCII characters (0x20..0x7E) and neither "null" nor "undefined".
func normalizeSessionID(raw string) string {
	sessionID := strings.TrimSpace(raw)
	if sessionID == "" || len(sessionID) > maxSessionIDLength {
		return ""
	}

	if strings.EqualFold(sessionID, "null") || strings.EqualFold(sessionID, "undefined") {
		return ""
	}

	for i := range len(sessionID) {
		if sessionID[i] < 0x20 || sessionID[i] > 0x7E {
			return ""
		}
	}

	return sessionID
}
