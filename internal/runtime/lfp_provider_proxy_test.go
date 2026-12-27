package runtime

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestLFP03ExplicitProxyIsLocalAndDoesNotReceiveProviderCredential(t *testing.T) {
	requests := make(chan *http.Request, 1)
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests <- r.Clone(r.Context())
		w.WriteHeader(http.StatusForbidden)
	}))
	defer proxy.Close()
	transport, e := lfpProviderTransport(LFPProviderConfig{AllowExternal: true, ProxyURL: proxy.URL})
	if e != nil {
		t.Fatal(e)
	}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: time.Second}
	request, _ := http.NewRequest("POST", "https://provider.invalid/v1/responses", nil)
	request.Header.Set("Authorization", "Bearer synthetic-provider-secret")
	request.Header.Set("ChatGPT-Account-ID", "synthetic-account")
	if _, e = client.Do(request); e == nil {
		t.Fatal("proxy rejection ignored")
	}
	select {
	case got := <-requests:
		if got.Method != "CONNECT" || got.Host != "provider.invalid:443" || got.Header.Get("Authorization") != "" || got.Header.Get("ChatGPT-Account-ID") != "" {
			t.Fatal("CONNECT tunnel boundary violated")
		}
	default:
		t.Fatal("explicit proxy not used")
	}
	for _, u := range []string{"http://public.example:7897", "http://10.0.0.1:7897", "http://127.0.0.1", "http://127.0.0.1:0", "http://127.0.0.1:99999", "http://user:pass@127.0.0.1:7897", "http://127.0.0.1:7897/path", "http://127.0.0.1:7897?x=y", "http://127.0.0.1:7897#fragment", "socks5://127.0.0.1:7897"} {
		if _, e := lfpProviderTransport(LFPProviderConfig{AllowExternal: true, ProxyURL: u}); e == nil {
			t.Fatal("unsafe proxy accepted", u)
		}
	}
	if _, e := lfpProviderTransport(LFPProviderConfig{ProxyURL: proxy.URL}); e == nil {
		t.Fatal("local substitute escaped through proxy")
	}
	t.Setenv("HTTPS_PROXY", proxy.URL)
	direct, e := lfpProviderTransport(LFPProviderConfig{AllowExternal: true})
	if e != nil || direct.Proxy != nil {
		t.Fatal("implicit environment proxy used", e)
	}
}
