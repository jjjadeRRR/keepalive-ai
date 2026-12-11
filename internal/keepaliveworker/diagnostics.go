package keepaliveworker

import (
	"encoding/json"
	"regexp"
	"strings"
)

// clientDiagnostic never returns source text. Both official JSON errors and
// stderr can contain URLs, request data, account information or credentials;
// only fixed diagnoses and a three-digit HTTP status may leave this process.
func clientDiagnostic(stdout, stderr string) (message string, turnFailed bool) {
	var errors []string
	for _, line := range strings.Split(stdout, "\n") {
		var event struct {
			Type    string          `json:"type"`
			Message string          `json:"message"`
			Error   json.RawMessage `json:"error"`
			Item    struct {
				Type    string `json:"type"`
				Message string `json:"message"`
			} `json:"item"`
		}
		if json.Unmarshal([]byte(line), &event) != nil {
			continue
		}
		switch event.Type {
		case "turn.failed":
			turnFailed = true
			errors = append(errors, structuredErrorText(event.Error))
		case "error":
			errors = append(errors, event.Message, structuredErrorText(event.Error))
		case "item.completed":
			if event.Item.Type == "error" {
				errors = append(errors, event.Item.Message)
			}
		}
	}
	for i := len(errors) - 1; i >= 0; i-- {
		if message := classifyClientError(errors[i]); message != "" {
			return message, turnFailed
		}
	}
	if message := classifyClientError(stderr); message != "" {
		return message, turnFailed
	}
	return "unclassified client error; raw diagnostics were withheld to protect local credentials", turnFailed
}

func structuredErrorText(raw json.RawMessage) string {
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return text
	}
	var errorObject struct {
		Message string `json:"message"`
		Code    string `json:"code"`
	}
	if json.Unmarshal(raw, &errorObject) == nil {
		return errorObject.Code + " " + errorObject.Message
	}
	return ""
}

var diagnosticHTTPStatus = regexp.MustCompile(`(?i)(?:\bhttp(?:/\d(?:\.\d)?)?\s+|\bstatus(?:\s+code)?\s*[:=]?\s*)([1-5][0-9]{2})\b`)

func classifyClientError(raw string) string {
	text := strings.ToLower(raw)
	if strings.Contains(text, "workspace routing discovery") {
		return "workspace routing discovery failed; the official Codex client could not discover its ChatGPT account route before KEEPALIVE MCP. Check official service connectivity and local account login"
	}
	if strings.Contains(text, "mcp") && (strings.Contains(text, "failed") || strings.Contains(text, "unavailable") || strings.Contains(text, "timed out")) {
		detail := ""
		if status := diagnosticHTTPStatus.FindStringSubmatch(raw); len(status) > 1 {
			detail = " (HTTP " + status[1] + ")"
		}
		return "KEEPALIVE MCP initialization failed" + detail + "; check --container-server reachability and the active task capability"
	}
	if strings.Contains(text, "no prompt provided via stdin") {
		return "Codex received no stdin prompt; check Docker -i and prompt input forwarding"
	}
	if strings.Contains(text, "unexpected argument") || strings.Contains(text, "unrecognized option") || strings.Contains(text, "unknown option") {
		return "official Codex CLI rejected an option; rebuild the worker image with the pinned supported CLI version"
	}
	if strings.Contains(text, "auth.json") && (strings.Contains(text, "permission denied") || strings.Contains(text, "cannot open") || strings.Contains(text, "no such file")) {
		return "container cannot read the local authentication file; check --auth-file and nonroot Docker file permissions"
	}
	if strings.Contains(text, "refresh token") || strings.Contains(text, "access token could not be refreshed") || strings.Contains(text, "invalid_api_key") || strings.Contains(text, "authentication failed") || strings.Contains(text, "not logged in") || strings.Contains(text, "401 unauthorized") {
		return "official Codex authentication must be renewed locally; run codex login on this worker computer"
	}
	if strings.Contains(text, "model_not_found") || strings.Contains(text, "unsupported_model") || strings.Contains(text, "model") && (strings.Contains(text, "not supported") || strings.Contains(text, "does not exist") || strings.Contains(text, "do not have access") || strings.Contains(text, "not available")) {
		return "requested model is unavailable for this Codex account; select an officially available ChatGPT model"
	}
	if strings.Contains(text, "usage limit") || strings.Contains(text, "usage_limit_reached") || strings.Contains(text, "insufficient_quota") || strings.Contains(text, "quota exceeded") {
		return "official Codex usage limit reached; wait for the account's limit reset or connect another independently authorized participant"
	}
	if strings.Contains(text, "rate limit") || strings.Contains(text, "too many requests") || strings.Contains(text, "http 429") {
		return "official Codex service rate limited this account; back off and retry after the provider's limit resets"
	}
	if strings.Contains(text, "reasoning") && (strings.Contains(text, "not supported") || strings.Contains(text, "invalid")) {
		return "configured reasoning level is unsupported by this model; choose a supported --reasoning value"
	}
	if strings.Contains(text, "error loading configuration") || strings.Contains(text, "invalid value for") || strings.Contains(text, "failed to parse configuration") {
		return "official Codex configuration was rejected; check the pinned image and its managed security policy"
	}
	if strings.Contains(text, "stream disconnected") || strings.Contains(text, "error sending request") || strings.Contains(text, "request timed out") || strings.Contains(text, "connection refused") || strings.Contains(text, "dns error") || strings.Contains(text, "certificate verify") {
		return "cannot reach the official Codex service; check container DNS, TLS, VPN and supported proxy configuration"
	}
	return ""
}
