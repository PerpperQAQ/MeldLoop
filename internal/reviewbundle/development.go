package reviewbundle

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

// Only operators register loopback render endpoints. No caller-controlled
// path, credentials, redirects or environment proxy are forwarded.
type DevSource struct {
	URL       string `json:"url"`
	TokenFile string `json:"token_file"`
}
type DevSources map[string]DevSource
type Preview struct {
	Page     string          `json:"page"`
	Response json.RawMessage `json:"response"`
}

func (s DevSources) Render(ctx context.Context, decision string) (Preview, error) {
	var p Preview
	source := s[decision]
	dest, err := url.Parse(source.URL)
	if err != nil || dest.Scheme != "http" || dest.User != nil || dest.Port() == "" || !net.ParseIP(dest.Hostname()).IsLoopback() {
		return p, ErrEvidence
	}
	ctx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, dest.String(), nil)
	if err != nil {
		return p, ErrEvidence
	}
	file, err := os.Open(source.TokenFile)
	if err != nil {
		return p, ErrEvidence
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || info.Size() > 256 {
		return p, ErrEvidence
	}
	rawToken, err := io.ReadAll(io.LimitReader(file, 257))
	token := strings.TrimSpace(string(rawToken))
	if err != nil || len(token) < 32 || len(token) > 256 || strings.ContainsAny(token, "\r\n") {
		return p, ErrEvidence
	}
	req.Header.Set("X-Preview-Token", token)
	client := http.Client{Transport: &http.Transport{DisableKeepAlives: true}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := client.Do(req)
	if err != nil {
		return p, ErrEvidence
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, 1<<20+1))
	if err != nil || len(raw) > 1<<20 || res.StatusCode != 200 || json.Unmarshal(raw, &p) != nil || p.Page == "" || !json.Valid(p.Response) {
		return p, ErrEvidence
	}
	return p, nil
}
