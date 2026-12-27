package runtime

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const lfpChatGPTResponsesURL = "https://chatgpt.com/backend-api/codex/responses"

// Only a trusted operator may bind the controller to an existing loopback
// HTTP CONNECT proxy. Environment proxies and member-selected URLs are ignored.
// Provider TLS verification and the fixed personal-account endpoint stay intact.
func lfpProviderTransport(p LFPProviderConfig) (*http.Transport, error) {
	// Decode in the shared bounded reader so both encoded and decoded sizes
	// are capped. Preserve the previous gzip wire negotiation in headers.
	t := &http.Transport{Proxy: nil, DisableCompression: true}
	if p.ProxyURL == "" {
		return t, nil
	}
	u, e := url.Parse(p.ProxyURL)
	if e != nil || !p.AllowExternal || u.Scheme != "http" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
		return nil, ErrLFPToolDenied
	}
	ip := net.ParseIP(u.Hostname())
	port, e := strconv.Atoi(u.Port())
	if ip == nil || !ip.IsLoopback() || e != nil || port < 1 || port > 65535 {
		return nil, ErrLFPToolDenied
	}
	t.Proxy = http.ProxyURL(u)
	return t, nil
}

// Only the trusted controller reads the configured credential source. Neither
// the native model process, tools, API views nor evidence receive its contents.
// Account identity is pinned separately from token material, so a local login
// switch fails closed; no implicit API-key fallback or refresh/retry is made.
func lfpProviderHeaders(p LFPProviderConfig) (http.Header, error) {
	path := p.KeyFile
	if p.ChatGPTAuthFile != "" {
		path = p.ChatGPTAuthFile
	}
	fi, e := os.Lstat(path)
	if e != nil || !fi.Mode().IsRegular() || fi.Mode().Perm()&0077 != 0 {
		return nil, ErrLFPToolDenied
	}
	f, e := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if e != nil {
		return nil, ErrLFPToolDenied
	}
	defer f.Close()
	raw, e := io.ReadAll(io.LimitReader(f, 65537))
	if e != nil || len(raw) == 0 || len(raw) > 65536 {
		return nil, ErrLFPToolDenied
	}
	headers := make(http.Header)
	headers.Set("Content-Type", "application/json")
	headers.Set("Accept-Encoding", "gzip")
	if p.ChatGPTAuthFile == "" {
		if len(raw) > 16384 || strings.TrimSpace(string(raw)) == "" || strings.ContainsAny(strings.TrimSpace(string(raw)), "\r\n") {
			return nil, ErrLFPToolDenied
		}
		headers.Set("Authorization", "Bearer "+strings.TrimSpace(string(raw)))
		return headers, nil
	}
	var a struct {
		AuthMode string `json:"auth_mode"`
		Tokens   struct {
			AccessToken string `json:"access_token"`
			AccountID   string `json:"account_id"`
		} `json:"tokens"`
	}
	if json.Unmarshal(raw, &a) != nil || a.AuthMode != "chatgpt" || a.Tokens.AccessToken == "" || a.Tokens.AccountID == "" || toolHash([]byte(a.Tokens.AccountID)) != p.AccountHash || strings.ContainsAny(a.Tokens.AccessToken+a.Tokens.AccountID, "\r\n") {
		return nil, errors.New("PERSONAL_CONNECTION_IDENTITY_MISMATCH")
	}
	// Expiry is only a local preflight. The provider still authenticates the token.
	parts := strings.Split(a.Tokens.AccessToken, ".")
	if len(parts) == 3 {
		payload, e := base64.RawURLEncoding.DecodeString(parts[1])
		var claims struct {
			Expires int64 `json:"exp"`
		}
		if e != nil || json.Unmarshal(payload, &claims) != nil || claims.Expires <= time.Now().Add(5*time.Second).Unix() {
			return nil, errors.New("PERSONAL_CONNECTION_EXPIRED")
		}
	}
	headers.Set("Authorization", "Bearer "+a.Tokens.AccessToken)
	headers.Set("ChatGPT-Account-ID", a.Tokens.AccountID)
	headers.Set("OpenAI-Beta", "responses=experimental")
	headers.Set("originator", "codex_cli_rs")
	headers.Set("Accept", "text/event-stream")
	return headers, nil
}

func lfpTerminalProviderResponse(status int, contentType string, data []byte) bool {
	response := &http.Response{StatusCode: status, Header: http.Header{"Content-Type": []string{contentType}}, Body: io.NopCloser(strings.NewReader(string(data)))}
	return lfpReadResponse(response).Evidence.Outcome != "unknown"
}

// InspectLFPProvider performs only a local credential/identity check. A success
// is not evidence that the provider accepts a model request.
func InspectLFPProvider(p LFPProviderConfig) (map[string]any, error) {
	if _, e := lfpProviderTransport(p); e != nil {
		return nil, e
	}
	headers, e := lfpProviderHeaders(p)
	if e != nil {
		return nil, e
	}
	mode := "api_key"
	if p.ChatGPTAuthFile != "" {
		mode = "chatgpt"
		if p.URL != lfpChatGPTResponsesURL || p.KeyFile != "" {
			return nil, ErrLFPToolDenied
		}
	}
	return map[string]any{"auth_mode": mode, "model": p.Model, "endpoint": p.URL, "explicit_loopback_proxy": p.ProxyURL, "account_hash": p.AccountHash, "identity_header_present": headers.Get("ChatGPT-Account-ID") != "", "credential_header_present": headers.Get("Authorization") != "", "inference_requests": 0, "network_requests": 0}, nil
}
