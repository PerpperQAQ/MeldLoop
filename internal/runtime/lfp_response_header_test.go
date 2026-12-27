package runtime

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// Validate a real net/http wire read separately from a manually constructed
// Header. Wire casing should never become an absent Content-Type observation.
func TestLFP03ResponseHeaderWire(t *testing.T) {
	for _, protocol := range []string{"http1", "http2"} {
		for _, name := range []string{"Content-Type", "content-type", "CONTENT-TYPE", "absent", "empty", "duplicate"} {
			t.Run(protocol+"/"+name, func(t *testing.T) {
				s := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header()["Content-Type"] = nil // suppress Go's implicit text/plain
					switch name {
					case "absent":
					case "empty":
						w.Header()["Content-Type"] = []string{""}
					case "duplicate":
						w.Header()["Content-Type"] = []string{"text/event-stream", "application/json"}
					default:
						w.Header()[name] = []string{"Text/Event-Stream; charset=UTF-8"}
					}
					io.WriteString(w, intakeSSE)
				}))
				if protocol == "http2" {
					s.EnableHTTP2 = true
					s.StartTLS()
				} else {
					s.Start()
				}
				defer s.Close()
				req, _ := http.NewRequestWithContext(context.Background(), "POST", s.URL, strings.NewReader("synthetic"))
				response, err := s.Client().Do(req)
				if err != nil {
					t.Fatal(err)
				}
				if (response.ProtoMajor == 2) != (protocol == "http2") {
					t.Fatal("wrong wire protocol", response.Proto)
				}
				got := lfpReadResponse(response)
				want := "completed"
				if name == "duplicate" || name == "empty" {
					want = "unknown"
				}
				if got.Evidence.Outcome != want {
					t.Fatal(got.Evidence)
				}
				if name == "absent" {
					if got.Evidence.Media != "missing" || got.Evidence.MediaSource != "body" {
						t.Fatal(got.Evidence)
					}
				} else if want == "completed" && got.Evidence.MediaSource != "header" {
					t.Fatal(got.Evidence)
				}
			})
		}
	}
}

func TestLFP03ResponseHeaderCONNECT(t *testing.T) {
	for _, name := range []string{"Content-Type", "content-type", "CONTENT-TYPE", "absent"} {
		t.Run(name, func(t *testing.T) {
			origin := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "Bearer synthetic-header-only" {
					t.Error("origin credential missing")
				}
				w.Header()["Content-Type"] = nil
				if name != "absent" {
					w.Header()[name] = []string{"text/event-stream"}
				}
				io.WriteString(w, intakeSSE)
			}))
			defer origin.Close()
			connected := make(chan bool, 1)
			proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "CONNECT" || r.Host != origin.Listener.Addr().String() || r.Header.Get("Authorization") != "" {
					t.Error("unexpected CONNECT target or credential")
					w.WriteHeader(403)
					return
				}
				upstream, err := net.DialTimeout("tcp", origin.Listener.Addr().String(), time.Second)
				if err != nil {
					t.Error(err)
					w.WriteHeader(502)
					return
				}
				defer upstream.Close()
				client, rw, err := w.(http.Hijacker).Hijack()
				if err != nil {
					t.Error(err)
					return
				}
				defer client.Close()
				rw.WriteString("HTTP/1.1 200 Connection Established\r\n\r\n")
				rw.Flush()
				connected <- true
				done := make(chan struct{})
				go func() { io.Copy(upstream, rw); upstream.Close(); close(done) }()
				io.Copy(client, upstream)
				client.Close()
				<-done
			}))
			defer proxy.Close()
			tr, err := lfpProviderTransport(LFPProviderConfig{AllowExternal: true, ProxyURL: proxy.URL})
			if err != nil {
				t.Fatal(err)
			}
			// Trust only the local httptest certificate, preserving TLS on the tunnel.
			tr.TLSClientConfig = origin.Client().Transport.(*http.Transport).TLSClientConfig.Clone()
			defer tr.CloseIdleConnections()
			req, _ := http.NewRequest("POST", origin.URL, strings.NewReader("synthetic"))
			req.Header.Set("Authorization", "Bearer synthetic-header-only")
			got := lfpDoResponse(&http.Client{Transport: tr, Timeout: 3 * time.Second}, req)
			if got.Evidence.Outcome != "completed" || !got.Evidence.Sent {
				t.Fatal(got.Evidence)
			}
			select {
			case <-connected:
			default:
				t.Fatal("CONNECT not used")
			}
			if name == "absent" && got.Evidence.Media != "missing" {
				t.Fatal(got.Evidence)
			}
			if name != "absent" && got.Evidence.Media != "event_stream" {
				t.Fatal(got.Evidence)
			}
		})
	}
}

func TestLFP03ResponseHeaderAmbiguity(t *testing.T) {
	for _, tc := range []struct {
		name    string
		headers http.Header
		want    string
	}{
		{"lowercase", http.Header{"content-type": {"text/event-stream"}}, "completed"},
		{"case-duplicates", http.Header{"Content-Type": {"text/event-stream"}, "content-type": {"application/json"}}, "unknown"},
		{"case-duplicates-same", http.Header{"Content-Type": {"text/event-stream"}, "content-type": {"text/event-stream"}}, "unknown"},
		{"empty-slice", http.Header{"Content-Type": nil}, "unknown"},
		{"space", http.Header{"Content-Type": {" "}}, "unknown"},
		{"comma-joined", http.Header{"Content-Type": {"text/event-stream, application/json"}}, "unknown"},
		{"encoding-case-duplicates", http.Header{"Content-Type": {"text/event-stream"}, "Content-Encoding": {"identity"}, "content-encoding": {"gzip"}}, "unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := lfpReadResponse(&http.Response{StatusCode: 200, Header: tc.headers, Body: io.NopCloser(strings.NewReader(intakeSSE))})
			if r.Evidence.Outcome != tc.want {
				t.Fatal(r.Evidence)
			}
		})
	}
}
