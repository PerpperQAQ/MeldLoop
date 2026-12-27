// Package authorization validates identity independently of proxy headers and
// provides the stable issuer/sub key used by the PM capability service.
package authorization

import (
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"strings"
	"time"
)

var ErrIdentity = errors.New("invalid identity")

type Claims struct {
	Issuer    string          `json:"iss"`
	Subject   string          `json:"sub"`
	Audience  json.RawMessage `json:"aud"`
	Expires   int64           `json:"exp"`
	NotBefore int64           `json:"nbf"`
	Name      string          `json:"name"`
}

type Verifier struct {
	Issuer   string
	Audience string
	Keys     map[string]*rsa.PublicKey
}

func ParsePublicKey(data []byte) (*rsa.PublicKey, error) {
	b, _ := pem.Decode(data)
	if b == nil {
		return nil, ErrIdentity
	}
	k, err := x509.ParsePKIXPublicKey(b.Bytes)
	if err != nil {
		return nil, ErrIdentity
	}
	r, ok := k.(*rsa.PublicKey)
	if !ok || r.N.BitLen() < 2048 {
		return nil, ErrIdentity
	}
	return r, nil
}

// Key uses length prefixes so issuer/sub pairs have unambiguous boundaries.
func Key(parts ...string) string {
	h := sha256.New()
	for _, part := range parts {
		var n [8]byte
		binary.BigEndian.PutUint64(n[:], uint64(len(part)))
		h.Write(n[:])
		h.Write([]byte(part))
	}
	return hex.EncodeToString(h.Sum(nil))
}

func (v Verifier) Verify(token string, now time.Time) (Claims, error) {
	var c Claims
	if len(token) > 16384 || v.Issuer == "" || v.Audience == "" {
		return c, ErrIdentity
	}
	p := strings.Split(token, ".")
	if len(p) != 3 {
		return c, ErrIdentity
	}
	h, err := base64.RawURLEncoding.DecodeString(p[0])
	if err != nil {
		return c, ErrIdentity
	}
	var header struct {
		Alg string `json:"alg"`
		Kid string `json:"kid"`
	}
	if json.Unmarshal(h, &header) != nil || header.Alg != "RS256" {
		return c, ErrIdentity
	}
	k := v.Keys[header.Kid]
	if k == nil || k.N.BitLen() < 2048 {
		return c, ErrIdentity
	}
	sig, err := base64.RawURLEncoding.DecodeString(p[2])
	if err != nil {
		return c, ErrIdentity
	}
	sum := sha256.Sum256([]byte(p[0] + "." + p[1]))
	if rsa.VerifyPKCS1v15(k, crypto.SHA256, sum[:], sig) != nil {
		return c, ErrIdentity
	}
	b, err := base64.RawURLEncoding.DecodeString(p[1])
	if err != nil {
		return c, ErrIdentity
	}
	if json.Unmarshal(b, &c) != nil || c.Issuer != v.Issuer || c.Subject == "" || len(c.Subject) > 255 || len(c.Issuer) > 512 || len(c.Name) > 255 || c.Expires <= now.Unix() || c.NotBefore > now.Unix() {
		return Claims{}, ErrIdentity
	}
	var aud string
	var audiences []string
	if json.Unmarshal(c.Audience, &aud) == nil {
		audiences = []string{aud}
	} else if json.Unmarshal(c.Audience, &audiences) != nil {
		return Claims{}, ErrIdentity
	}
	for _, a := range audiences {
		if a == v.Audience {
			return c, nil
		}
	}
	return Claims{}, ErrIdentity
}
