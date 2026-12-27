package runtime

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/http/httptrace"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"
)

// Versioned sidecar, deliberately separate from the strict historical ledger
// schema. All strings are enums or local hashes, never provider-controlled text.
type LFPResponseEvidence struct {
	Version              int    `json:"version"`
	Status               int    `json:"status"`
	Media                string `json:"media"`
	MediaHeader          string `json:"media_header,omitempty"` // absent, empty, single, multiple
	MediaSource          string `json:"media_source,omitempty"` // header or body; not proof of a terminal
	Charset              string `json:"charset"`
	Encoding             string `json:"encoding"`
	Decode               string `json:"decode"`
	BodyBasis            string `json:"body_basis"`
	Outcome              string `json:"outcome"`
	Reason               string `json:"reason"`
	Phase                string `json:"phase"`
	Sent                 bool   `json:"sent_confirmed"`
	ResponseIDRecognized bool   `json:"response_id_recognized"`
	FirstByte            bool   `json:"first_byte"`
	ReadComplete         bool   `json:"read_complete"`
	EncodedBytes         int    `json:"encoded_bytes"` // -1 when net/http already decoded gzip
	DecodedBytes         int    `json:"decoded_bytes"`
	SHA256               string `json:"decoded_sha256"`
	ElapsedMS            int64  `json:"elapsed_ms"`
}
type lfpResponse struct {
	Evidence    LFPResponseEvidence
	Data        []byte
	ContentType string
	Usage       json.RawMessage
}

func lfpEmptyResponse() lfpResponse {
	return lfpResponse{Evidence: LFPResponseEvidence{Version: 1, Media: "missing", Charset: "unspecified", Encoding: "identity", Decode: "not_started", BodyBasis: "unknown", Outcome: "unknown", Reason: "transport_error", Phase: "request"}}
}

// One non-idempotent POST; no redirect and no retry. Transport is supplied by
// the existing credential/egress policy, which this reader does not replace.
func lfpDoResponse(client *http.Client, req *http.Request) lfpResponse {
	start := time.Now()
	var wrote, first atomic.Bool
	var phase atomic.Int32
	req = req.WithContext(httptrace.WithClientTrace(req.Context(), &httptrace.ClientTrace{
		DNSStart:          func(httptrace.DNSStartInfo) { phase.Store(1) },
		ConnectStart:      func(string, string) { phase.Store(2) },
		TLSHandshakeStart: func() { phase.Store(3) },
		GotConn:           func(httptrace.GotConnInfo) { phase.Store(4) },
		WroteRequest: func(v httptrace.WroteRequestInfo) {
			if v.Err == nil {
				wrote.Store(true)
				phase.Store(5)
			}
		},
		GotFirstResponseByte: func() { first.Store(true) },
	}))
	response, err := client.Do(req)
	r := lfpEmptyResponse()
	if err == nil {
		r = lfpReadResponse(response)
	} else if response != nil && response.Body != nil {
		response.Body.Close()
	}
	r.Evidence.Sent = wrote.Load()
	r.Evidence.FirstByte = first.Load()
	r.Evidence.ElapsedMS = time.Since(start).Milliseconds()
	if err != nil {
		r.Evidence.Phase = []string{"request", "dns", "connect", "tls", "request_write", "response_headers"}[phase.Load()]
		if errors.Is(req.Context().Err(), context.DeadlineExceeded) {
			r.Evidence.Reason = "deadline"
		} else if req.Context().Err() != nil {
			r.Evidence.Reason = "cancelled"
		}
	}
	return r
}

const lfpResponseLimit = 8 << 20

// net/http canonicalizes wire names. Scan case-insensitively as well so a
// supplied RoundTripper cannot hide a duplicate under a differently cased key.
// A present empty field is distinct from an absent field and is never inferred.
func lfpResponseHeader(h http.Header, name string) (string, string) {
	keys, count, value := 0, 0, ""
	for key, values := range h {
		if strings.EqualFold(key, name) {
			keys++
			count += len(values)
			if len(values) > 0 {
				value = values[0]
			}
		}
	}
	if keys == 0 {
		return "", "absent"
	}
	if keys > 1 || count > 1 {
		return "", "multiple"
	}
	if strings.TrimSpace(value) == "" {
		return "", "empty"
	}
	return value, "single"
}

func lfpReadResponse(response *http.Response) lfpResponse {
	r := lfpEmptyResponse()
	e := &r.Evidence
	e.Status = response.StatusCode
	e.Phase = "response_body"
	defer response.Body.Close()
	mediaValue, mediaHeader := lfpResponseHeader(response.Header, "Content-Type")
	e.MediaHeader = mediaHeader
	mt, params, parseErr := mime.ParseMediaType(mediaValue)
	switch {
	case mediaHeader == "multiple" || mediaHeader == "empty":
		e.Media = "invalid"
	case mediaHeader == "absent":
		e.Media = "missing"
	case parseErr != nil:
		e.Media = "invalid"
	case mt == "text/event-stream":
		e.Media = "event_stream"
		r.ContentType = "text/event-stream"
	case mt == "application/json" || strings.HasPrefix(mt, "application/") && strings.HasSuffix(mt, "+json"):
		e.Media = "json"
		r.ContentType = "application/json"
	case mt == "text/html":
		e.Media = "html"
	default:
		e.Media = "other"
	}
	if charset := strings.ToLower(params["charset"]); charset != "" {
		e.Charset = "unsupported"
		if charset == "utf-8" {
			e.Charset = "utf8"
		}
	}
	encodingValue, encodingHeader := lfpResponseHeader(response.Header, "Content-Encoding")
	encoding := strings.ToLower(strings.TrimSpace(encodingValue))
	switch {
	case encodingHeader == "multiple":
		e.Encoding = "unsupported"
	case response.Uncompressed:
		e.Encoding = "gzip_auto"
	case encoding == "" || encoding == "identity":
		e.Encoding = "identity"
	case encoding == "gzip":
		e.Encoding = "gzip"
	default:
		e.Encoding = "unsupported"
	}
	raw, err := io.ReadAll(io.LimitReader(response.Body, lfpResponseLimit+1))
	e.EncodedBytes = len(raw)
	if response.Uncompressed {
		e.EncodedBytes = -1
	}
	r.Data = raw
	e.Decode = "identity"
	if response.Uncompressed {
		e.Decode = "gzip_auto"
	}
	reason := ""
	if len(raw) > lfpResponseLimit {
		reason = "body_limit"
	} else if err != nil {
		reason = "read_incomplete"
		if response.Uncompressed {
			reason = "decode_error"
		}
	}
	if e.Encoding == "unsupported" {
		reason = "encoding_unsupported"
		e.Decode = "unsupported"
	}
	if reason == "" && e.Encoding == "gzip" {
		e.Decode = "gzip"
		gz, decodeErr := gzip.NewReader(bytes.NewReader(raw))
		if decodeErr != nil {
			reason = "decode_error"
			r.Data = nil
		} else {
			r.Data, decodeErr = io.ReadAll(io.LimitReader(gz, lfpResponseLimit+1))
			gz.Close()
			if len(r.Data) > lfpResponseLimit {
				reason = "body_limit"
			} else if decodeErr != nil {
				reason = "decode_error"
			}
		}
	}
	e.DecodedBytes = len(r.Data)
	e.SHA256 = toolHash(r.Data)
	if reason != "" {
		e.Reason = reason
		return r
	}
	e.ReadComplete = true
	e.Phase = "classification"
	e.BodyBasis = lfpResponseBasis(r.Data)
	// A complete non-2xx response is a known HTTP rejection, regardless of its
	// body format. Never follow its Location or copy its body into evidence.
	if e.Status < 200 || e.Status >= 300 {
		e.Outcome = "http_failure"
		e.Reason = "http_rejected"
		if e.Status >= 300 && e.Status < 400 {
			e.Reason = "redirect_stopped"
		}
		return r
	}
	if e.Charset == "unsupported" {
		e.Reason = "charset_unsupported"
		return r
	}
	if e.BodyBasis == "gzip" {
		e.Reason = "encoding_missing"
		return r
	}
	if !utf8.Valid(r.Data) {
		e.Reason = "invalid_utf8"
		return r
	}
	media := e.Media
	if mediaHeader == "absent" && (e.BodyBasis == "json" || e.BodyBasis == "event_stream") {
		// Select a parser only. All framing, structural and terminal guards below
		// still apply. Preserve Media=missing as the actual upstream observation.
		media = e.BodyBasis
		e.MediaSource = "body"
	} else if media == "json" || media == "event_stream" {
		e.MediaSource = "header"
	}
	if media != e.BodyBasis || (media != "json" && media != "event_stream") {
		e.Reason = "media_body_mismatch"
		return r
	}
	if media == "event_stream" {
		r.ContentType = "text/event-stream"
	} else {
		r.ContentType = "application/json"
	}
	payloads, parseReason := lfpResponsePayloads(r.Data, media == "event_stream")
	if parseReason != "" {
		e.Reason = parseReason
		return r
	}
	e.ResponseIDRecognized = lfpProviderDiagnostic(r.ContentType, lfpNormalizeSSE(r.Data), true).ResponseID != ""
	e.Outcome, e.Reason, r.Usage = lfpResponseTerminal(payloads, media == "event_stream")
	// Normalize framing only after validation. Native and diagnostic consume the
	// same complete frames; raw receipt hash above always describes decoded input.
	if media == "event_stream" {
		r.Data = lfpNormalizeSSE(r.Data)
	}
	return r
}
func lfpNormalizeSSE(data []byte) []byte {
	data = bytes.TrimPrefix(data, []byte{0xef, 0xbb, 0xbf})
	data = bytes.ReplaceAll(data, []byte("\r\n"), []byte("\n"))
	return bytes.ReplaceAll(data, []byte("\r"), []byte("\n"))
}
func lfpResponseBasis(data []byte) string {
	if len(data) > 1 && data[0] == 0x1f && data[1] == 0x8b {
		return "gzip"
	}
	b := bytes.TrimSpace(bytes.TrimPrefix(data, []byte{0xef, 0xbb, 0xbf}))
	if len(b) == 0 {
		return "empty"
	}
	if json.Valid(b) && b[0] == '{' {
		return "json"
	}
	lower := strings.ToLower(string(b[:min(len(b), 128)]))
	if strings.HasPrefix(lower, "<!doctype html") || strings.HasPrefix(lower, "<html") {
		return "html"
	}
	for _, line := range bytes.Split(lfpNormalizeSSE(data), []byte("\n")) {
		if bytes.HasPrefix(line, []byte("data:")) || bytes.HasPrefix(line, []byte("event:")) {
			return "event_stream"
		}
	}
	return "unknown"
}

// Parse every frame, including the tail. A terminal event never excuses an
// incomplete trailing data/event field. Comments at EOF are harmless.
func lfpResponsePayloads(data []byte, stream bool) ([][]byte, string) {
	if !stream {
		return [][]byte{data}, ""
	}
	lines := bytes.Split(lfpNormalizeSSE(data), []byte("\n"))
	var out [][]byte
	var fields [][]byte
	event := ""
	pending := false
	for i, line := range lines {
		if len(line) == 0 && i < len(lines)-1 {
			if len(fields) > 0 {
				body := bytes.Join(fields, []byte("\n"))
				if event != "" && event != "message" {
					var v struct {
						Type string `json:"type"`
					}
					if !lfpUniqueJSONObject(body) || !lfpProtocolKeys(body, "response") || json.Unmarshal(body, &v) != nil || v.Type != event {
						return nil, "sse_event_mismatch"
					}
				}
				out = append(out, body)
			} else if pending {
				return nil, "sse_empty_event"
			}
			fields = nil
			event = ""
			pending = false
		} else if len(line) > 0 && line[0] != ':' {
			key, value, ok := bytes.Cut(line, []byte(":"))
			if !ok {
				value = nil
			}
			value = bytes.TrimPrefix(value, []byte(" "))
			switch string(key) {
			case "data":
				fields = append(fields, value)
				pending = true
			case "event":
				event = string(value)
				pending = true
			case "id", "retry": // no effect on semantic completion
			default:
				return nil, "sse_unknown_field"
			}
		}
	}
	if pending {
		return nil, "sse_unterminated"
	}
	return out, ""
}
func lfpResponseTerminal(payloads [][]byte, stream bool) (string, string, json.RawMessage) {
	terminals, failures := 0, 0
	terminalKind := ""
	codeSeen := false
	var usage json.RawMessage
	done := false
	for _, raw := range payloads {
		if string(bytes.TrimSpace(raw)) == "[DONE]" {
			if terminals != 1 || done {
				return "unknown", "terminal_conflict", nil
			}
			done = true
			continue
		}
		if done || terminals > 0 {
			return "unknown", "terminal_conflict", nil
		}
		var v struct {
			Code     string          `json:"code"`
			Type     string          `json:"type"`
			Status   string          `json:"status"`
			Error    json.RawMessage `json:"error"`
			Response json.RawMessage `json:"response"`
			Usage    json.RawMessage `json:"usage"`
		}
		if !lfpUniqueJSONObject(raw) || !lfpProtocolKeys(raw, "response") || json.Unmarshal(raw, &v) != nil {
			return "unknown", "invalid_json", nil
		}
		// JSON responses are status-bearing objects; SSE event envelopes cannot
		// substitute for that contract merely because they arrived as JSON.
		if !stream && v.Type != "" && v.Type != "response" && v.Type != "error" {
			return "unknown", "json_type_unsupported", nil
		}
		if stream && v.Type == "" {
			return "unknown", "sse_type_missing", nil
		}
		if v.Code != "" {
			codeSeen = true
		}
		kind := ""
		switch v.Type {
		case "response.completed":
			kind = "completed"
		case "response.failed":
			kind = "failed"
		case "response.incomplete":
			kind = "incomplete"
		}
		envelope := raw
		if kind != "" {
			envelope = v.Response
		}
		var nested struct {
			Status string          `json:"status"`
			Error  json.RawMessage `json:"error"`
			Usage  json.RawMessage `json:"usage"`
		}
		if len(v.Response) > 0 && string(v.Response) != "null" {
			if !lfpUniqueJSONObject(v.Response) || json.Unmarshal(v.Response, &nested) != nil {
				return "unknown", "invalid_json", nil
			}
		}
		if kind == "" && !stream {
			switch v.Status {
			case "completed", "failed", "incomplete", "cancelled":
				kind = v.Status
			}
		}
		hasError := func(b json.RawMessage) bool { return len(b) > 0 && string(bytes.TrimSpace(b)) != "null" }
		if v.Type == "error" || hasError(v.Error) || hasError(nested.Error) {
			failures++
		}
		if kind != "" {
			if v.Code != "" {
				return "unknown", "terminal_conflict", nil
			}
			if !lfpUniqueJSONObject(envelope) {
				return "unknown", "invalid_terminal", nil
			}
			status := v.Status
			if stream {
				if v.Status != "" && v.Status != kind {
					return "unknown", "terminal_conflict", nil
				}
				status = nested.Status
			}
			if status != "" && status != kind {
				return "unknown", "terminal_conflict", nil
			}
			terminals++
			terminalKind = kind
			if stream {
				usage = lfpSafeProviderUsage(nested.Usage)
			} else {
				usage = lfpSafeProviderUsage(v.Usage)
			}
		} else if nested.Status == "failed" || nested.Status == "incomplete" || nested.Status == "cancelled" {
			failures++
		}
	}
	if terminals > 1 || terminals == 1 && terminalKind == "completed" && (failures > 0 || codeSeen) {
		return "unknown", "terminal_conflict", nil
	}
	if terminals == 1 {
		if terminalKind == "completed" {
			return "completed", "terminal_completed", usage
		}
		return "provider_failure", "terminal_failed", usage
	}
	if failures > 0 {
		return "provider_failure", "provider_error", nil
	}
	return "unknown", "no_terminal", nil
}

// encoding/json matches struct tags with Unicode case folding (not just ASCII
// lowercasing). Accept only the canonical spelling of fields we interpret, even
// when an alias appears alone. This keeps validation and all later struct reads
// consistent without folding arbitrary metadata or function arguments. Exact
// duplicate keys at any depth are checked separately by lfpUniqueJSONObject.
func lfpProtocolKeys(raw json.RawMessage, scope string) bool {
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil {
		return false
	}
	var names []string
	switch scope {
	case "response":
		names = []string{"type", "status", "code", "id", "error", "response", "usage", "output", "item"}
	case "error":
		names = []string{"code"}
	case "usage":
		names = []string{"input_tokens", "output_tokens", "total_tokens", "input_tokens_details", "output_tokens_details"}
	case "details":
		names = []string{"cached_tokens", "reasoning_tokens"}
	case "item":
		names = []string{"type", "content"}
	case "content":
		names = []string{"type", "text"}
	}
	for key, value := range fields {
		for _, name := range names {
			if key != name && strings.EqualFold(key, name) {
				return false
			}
		}
		child := ""
		array := false
		switch scope {
		case "response":
			switch key {
			case "response", "error", "usage", "item":
				child = key
			case "output":
				child, array = "item", true
			}
		case "usage":
			if key == "input_tokens_details" || key == "output_tokens_details" {
				child = "details"
			}
		case "item":
			if key == "content" {
				child, array = "content", true
			}
		}
		// Shape validation remains with the consuming decoder. A scalar error
		// still denotes a provider error; malformed optional usage stays unknown.
		b := bytes.TrimSpace(value)
		if child == "" || len(b) == 0 {
			continue
		}
		if array && b[0] == '[' {
			var elements []json.RawMessage
			if json.Unmarshal(b, &elements) != nil {
				return false
			}
			for _, element := range elements {
				if b := bytes.TrimSpace(element); len(b) > 0 && b[0] == '{' && !lfpProtocolKeys(b, child) {
					return false
				}
			}
		} else if !array && b[0] == '{' && !lfpProtocolKeys(b, child) {
			return false
		}
	}
	return true
}

// encoding/json otherwise silently accepts duplicate keys; reject ambiguity at
// every nesting level before making a terminal/accounting decision.
func lfpUniqueJSONObject(raw []byte) bool {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	var walk func() bool
	walk = func() bool {
		token, err := d.Token()
		if err != nil {
			return false
		}
		delim, ok := token.(json.Delim)
		if !ok {
			return true
		}
		switch delim {
		case '{':
			seen := map[string]bool{}
			for d.More() {
				key, err := d.Token()
				if err != nil {
					return false
				}
				s, ok := key.(string)
				if !ok || seen[s] {
					return false
				}
				seen[s] = true
				if !walk() {
					return false
				}
			}
			end, err := d.Token()
			return err == nil && end == json.Delim('}')
		case '[':
			for d.More() {
				if !walk() {
					return false
				}
			}
			end, err := d.Token()
			return err == nil && end == json.Delim(']')
		}
		return false
	}
	b := bytes.TrimSpace(raw)
	if len(b) == 0 || b[0] != '{' || !walk() {
		return false
	}
	_, err := d.Token()
	return err == io.EOF
}
func (r lfpResponse) diagnostic() LFPProviderDiagnostic {
	d := lfpProviderDiagnostic(r.ContentType, r.Data, r.Evidence.ReadComplete)
	d.ReceivedBytes = r.Evidence.DecodedBytes
	d.ReceivedSHA256 = r.Evidence.SHA256
	// Arbitrary provider IDs are not needed to correlate this local receipt.
	d.ResponseID = ""
	return d
}
func lfpSaveResponseEvidence(root, localID string, e LFPResponseEvidence) error {
	dir := filepath.Join(root, "provider-receipts")
	if err := os.Mkdir(dir, 0700); err != nil {
		if !os.IsExist(err) {
			return err
		}
	} else {
		parent, err := os.Open(root)
		if err != nil {
			return err
		}
		err = parent.Sync()
		parent.Close()
		if err != nil {
			return err
		}
	}
	fi, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !fi.IsDir() || fi.Mode().Perm()&0077 != 0 {
		return ErrLFPUnknown
	}
	return toolSave(filepath.Join(dir, toolHash([]byte(localID))+".json"), e)
}
