package authorization

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"testing"
	"time"
)

func TestLFP01Identity(t *testing.T) {
	key, e := rsa.GenerateKey(rand.Reader, 2048)
	if e != nil {
		t.Fatal(e)
	}
	now := time.Now()
	v := Verifier{Issuer: "https://fixture.test", Audience: "lfp01", Keys: map[string]*rsa.PublicKey{"fixture": &key.PublicKey}}
	sign := func(header map[string]any, c map[string]any) string {
		h, _ := json.Marshal(header)
		b, _ := json.Marshal(c)
		p := base64.RawURLEncoding.EncodeToString(h) + "." + base64.RawURLEncoding.EncodeToString(b)
		d := sha256.Sum256([]byte(p))
		s, e := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, d[:])
		if e != nil {
			t.Fatal(e)
		}
		return p + "." + base64.RawURLEncoding.EncodeToString(s)
	}
	for _, tc := range []struct {
		name   string
		change func(map[string]any, map[string]any)
		valid  bool
	}{
		{"valid", func(h, c map[string]any) {}, true},
		{"array_audience", func(h, c map[string]any) { c["aud"] = []string{"another", "lfp01"} }, true},
		{"expired", func(h, c map[string]any) { c["exp"] = now.Unix() }, false},
		{"future_nbf", func(h, c map[string]any) { c["nbf"] = now.Add(time.Hour).Unix() }, false},
		{"wrong_issuer", func(h, c map[string]any) { c["iss"] = "https://evil.test" }, false},
		{"wrong_audience", func(h, c map[string]any) { c["aud"] = "other" }, false},
		{"wrong_algorithm", func(h, c map[string]any) { h["alg"] = "none" }, false},
		{"unknown_kid", func(h, c map[string]any) { h["kid"] = "other" }, false},
		{"missing_exp", func(h, c map[string]any) { delete(c, "exp") }, false},
		{"missing_sub", func(h, c map[string]any) { delete(c, "sub") }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := map[string]any{"alg": "RS256", "kid": "fixture"}
			c := map[string]any{"iss": v.Issuer, "aud": v.Audience, "sub": "A", "exp": now.Add(time.Hour).Unix(), "nbf": now.Add(-time.Minute).Unix()}
			tc.change(h, c)
			token := sign(h, c)
			_, err := v.Verify(token, now)
			if (err == nil) != tc.valid {
				t.Fatalf("valid=%v error=%v", tc.valid, err)
			}
			if tc.valid {
				_, err = v.Verify(token[:len(token)-10]+"AAAAAAAAAA", now)
				if err == nil {
					t.Fatal("tampered signature accepted")
				}
			}
		})
	}
	if Key("ab", "c") == Key("a", "bc") {
		t.Fatal("ambiguous subject key")
	}
}
