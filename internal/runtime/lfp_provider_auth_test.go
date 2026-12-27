package runtime

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestLFP03PersonalConnectionIdentityAndExpiry(t *testing.T) {
	file := filepath.Join(t.TempDir(), "auth.json")
	config := LFPProviderConfig{ChatGPTAuthFile: file, AccountHash: toolHash([]byte("account-A"))}
	token := "prefix." + base64.RawURLEncoding.EncodeToString([]byte(fmt.Sprintf(`{"exp":%d}`, time.Now().Add(time.Hour).Unix()))) + ".fixture"
	write := func(mode, account, tok string) {
		t.Helper()
		if e := os.WriteFile(file, []byte(fmt.Sprintf(`{"auth_mode":%q,"tokens":{"access_token":%q,"account_id":%q}}`, mode, tok, account)), 0600); e != nil {
			t.Fatal(e)
		}
	}
	write("chatgpt", "account-A", token)
	h, e := lfpProviderHeaders(config)
	if e != nil || h.Get("ChatGPT-Account-ID") != "account-A" || h.Get("Authorization") != "Bearer "+token {
		t.Fatal("login adapter failed", e)
	}
	write("chatgpt", "account-B", token)
	if _, e = lfpProviderHeaders(config); e == nil {
		t.Fatal("account silently switched")
	}
	write("apikey", "account-A", token)
	if _, e = lfpProviderHeaders(config); e == nil {
		t.Fatal("billing mode silently switched")
	}
	expired := "prefix." + base64.RawURLEncoding.EncodeToString([]byte(`{"exp":1}`)) + ".fixture"
	write("chatgpt", "account-A", expired)
	if _, e = lfpProviderHeaders(config); e == nil {
		t.Fatal("expired token accepted")
	}
	write("chatgpt", "account-A", token)
	os.Chmod(file, 0644)
	if _, e = lfpProviderHeaders(config); e == nil {
		t.Fatal("public credential accepted")
	}
}

func TestLFP03ProviderUsageRetainsTerminalStreamAccounting(t *testing.T) {
	stream := []byte(`event: response.created
 data: {"type":"response.created","response":{"usage":null}}

 data: {"type":"response.completed","response":{"usage":{"input_tokens":10,"output_tokens":3,"total_tokens":13}}}

 data: [DONE]
`)
	// SSE permits the ordinary data prefix without an extra indentation.
	stream = bytes.ReplaceAll(stream, []byte("\n data:"), []byte("\ndata:"))
	var usage struct {
		Total int `json:"total_tokens"`
	}
	if json.Unmarshal(lfpProviderUsage(stream), &usage) != nil || usage.Total != 13 {
		t.Fatal("terminal usage lost behind the created event")
	}
	if string(lfpProviderUsage([]byte(`{"status":"completed","usage":{"total_tokens":7}}`))) != `{"total_tokens":7}` {
		t.Fatal("non-streaming usage lost")
	}
	if lfpProviderUsage([]byte(`{"usage":null}`)) != nil {
		t.Fatal("null usage treated as measured consumption")
	}
}
