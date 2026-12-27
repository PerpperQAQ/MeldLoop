package runtime

import (
	"bytes"
	"encoding/json"
	"regexp"
	"strings"
)

// This is diagnostic metadata, never proof of completion. No response text,
// request/response headers, prompts, or credentials are retained in this view.
type LFPProviderDiagnostic struct {
	Format         string   `json:"format"`
	ReceivedBytes  int      `json:"received_bytes"`
	ReceivedSHA256 string   `json:"received_sha256"`
	ReadComplete   bool     `json:"read_complete"`
	EventTypes     []string `json:"event_types,omitempty"`
	ErrorClass     string   `json:"error_class,omitempty"`
	ResponseID     string   `json:"response_id,omitempty"`
}

// SSE allows an optional space after data:, CRLF, comments and multiline data.
// A final event without its blank-line delimiter is incomplete and ignored.
func lfpProviderPayloads(data []byte, stream bool) [][]byte {
	if !stream {
		return [][]byte{data}
	}
	data = bytes.ReplaceAll(data, []byte("\r\n"), []byte("\n"))
	var out [][]byte
	var fields [][]byte
	lines := bytes.Split(data, []byte("\n"))
	for _, line := range lines[:len(lines)-1] {
		if len(line) == 0 {
			if len(fields) > 0 {
				out = append(out, bytes.Join(fields, []byte("\n")))
				fields = nil
			}
		} else if bytes.HasPrefix(line, []byte("data:")) {
			value := bytes.TrimPrefix(line, []byte("data:"))
			value = bytes.TrimPrefix(value, []byte(" "))
			fields = append(fields, value)
		}
	}
	return out
}

func lfpSafeProviderUsage(raw json.RawMessage) json.RawMessage {
	type details struct {
		Cached    *int64 `json:"cached_tokens,omitempty"`
		Reasoning *int64 `json:"reasoning_tokens,omitempty"`
	}
	var usage struct {
		Input         *int64   `json:"input_tokens,omitempty"`
		Output        *int64   `json:"output_tokens,omitempty"`
		Total         *int64   `json:"total_tokens,omitempty"`
		InputDetails  *details `json:"input_tokens_details,omitempty"`
		OutputDetails *details `json:"output_tokens_details,omitempty"`
	}
	if !lfpUniqueJSONObject(raw) || !lfpProtocolKeys(raw, "usage") || json.Unmarshal(raw, &usage) != nil || usage.Input == nil && usage.Output == nil && usage.Total == nil {
		return nil
	}
	counters := []*int64{usage.Input, usage.Output, usage.Total}
	if usage.InputDetails != nil {
		counters = append(counters, usage.InputDetails.Cached, usage.InputDetails.Reasoning)
	}
	if usage.OutputDetails != nil {
		counters = append(counters, usage.OutputDetails.Cached, usage.OutputDetails.Reasoning)
	}
	for _, n := range counters {
		if n != nil && *n < 0 {
			return nil
		}
	}
	b, _ := json.Marshal(usage)
	return b
}

var lfpProviderResponseID = regexp.MustCompile(`^resp_[A-Za-z0-9_-]{1,120}$`)

func lfpProviderDiagnostic(contentType string, data []byte, readComplete bool) LFPProviderDiagnostic {
	d := LFPProviderDiagnostic{Format: "other", ReceivedBytes: len(data), ReceivedSHA256: toolHash(data), ReadComplete: readComplete}
	stream := strings.Contains(contentType, "text/event-stream")
	if stream {
		d.Format = "event_stream"
	} else if strings.Contains(contentType, "json") {
		d.Format = "json"
	}
	for _, body := range lfpProviderPayloads(data, stream) {
		var v struct {
			Type  string `json:"type"`
			ID    string `json:"id"`
			Code  string `json:"code"`
			Error struct {
				Code string `json:"code"`
			} `json:"error"`
			Response struct {
				ID    string `json:"id"`
				Error struct {
					Code string `json:"code"`
				} `json:"error"`
			} `json:"response"`
		}
		if !lfpUniqueJSONObject(body) || !lfpProtocolKeys(body, "response") || json.Unmarshal(body, &v) != nil {
			continue
		}
		if v.Type != "" {
			kind := v.Type
			if !containsToolString([]string{"response.created", "response.in_progress", "response.completed", "response.failed", "response.incomplete", "error", "response.output_item.added", "response.output_item.done", "response.output_text.delta", "response.output_text.done", "response.function_call_arguments.delta", "response.function_call_arguments.done", "response.reasoning_summary_text.delta", "response.reasoning_summary_text.done"}, kind) {
				kind = "other"
			}
			if len(d.EventTypes) < 16 && !containsToolString(d.EventTypes, kind) {
				d.EventTypes = append(d.EventTypes, kind)
			}
		}
		code := v.Code
		if code == "" {
			code = v.Error.Code
		}
		if code == "" {
			code = v.Response.Error.Code
		}
		if code != "" {
			d.ErrorClass = code
			if !containsToolString([]string{"invalid_request_error", "rate_limit_exceeded", "server_error", "invalid_api_key", "model_not_found", "unsupported_parameter", "context_length_exceeded", "insufficient_quota", "authentication_error", "permission_denied", "invalid_value"}, code) {
				d.ErrorClass = "other"
			}
		}
		id := v.Response.ID
		if id == "" {
			id = v.ID
		}
		if lfpProviderResponseID.MatchString(id) {
			d.ResponseID = id
		}
	}
	return d
}
