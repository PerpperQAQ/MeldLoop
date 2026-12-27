package repo

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"strings"

	"agentflow/internal/domain"
)

// Use an installation secret that survives restarts. The desktop provisions
// its own private file. Hosted installations can use their stable session secret.
func coordinationCipher() (cipher.AEAD, error) {
	var secret []byte
	if path := os.Getenv("MELDLOOP_CREDENTIAL_SECRET_FILE"); path != "" {
		var err error
		secret, err = os.ReadFile(path)
		if err != nil {
			return nil, errors.New("无法读取工作台凭据加密文件")
		}
	} else {
		secret = []byte(os.Getenv("AGENTFLOW_SESSION_SECRET"))
	}
	if len(secret) < 32 {
		return nil, errors.New("请管理员为工作台配置持久凭据加密密钥")
	}
	sum := sha256.Sum256(append([]byte("meldloop/coordination-credential/v1\x00"), secret...))
	block, err := aes.NewCipher(sum[:])
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}
func storedCoordinationRoute(provider, model string) domain.CoordinationRoute {
	if provider == "" && model == "" {
		return domain.LegacyCoordinationRoute()
	}
	return domain.CoordinationRoute{Provider: provider, Model: model}
}

func coordinationAAD(id int64, provider string) []byte {
	prefix := fmt.Sprintf("coordination/%d", id)
	// Preserve access to pre-selection credentials only at their original destination.
	if provider != "deepseek" {
		prefix += "/" + provider
	}
	return []byte(prefix)
}

// Provider, model and sealed key change together. Only the same service may retain its key.
func (r *UsersRepo) SaveCoordinationConnection(id int64, route domain.CoordinationRoute, key string, clear bool) error {
	if clear {
		if key != "" || route != (domain.CoordinationRoute{}) {
			return errors.New("更换和移除连接需要分别提交")
		}
		return r.DB.Table("user_configs").Where("user_id=?", id).Updates(map[string]any{"coordination_key_sealed": nil, "coordination_provider": nil, "coordination_model": nil}).Error
	}
	if !route.Valid() {
		return errors.New("请选择服务商并填写有效的模型 ID")
	}
	key = strings.TrimSpace(key)
	if key == "" {
		q := r.DB.Table("user_configs").Where("user_id=? AND coordination_key_sealed IS NOT NULL AND COALESCE(NULLIF(coordination_provider,''),'deepseek')=?", id, route.Provider).Updates(map[string]any{"coordination_model": route.Model, "coordination_provider": route.Provider})
		if q.Error != nil {
			return q.Error
		}
		if q.RowsAffected == 0 {
			return errors.New("首次配置或更换服务商时，请填写该服务商的 API Key")
		}
		return nil
	}
	if len(key) > 4096 || strings.IndexFunc(key, func(ch rune) bool { return ch < 33 || ch > 126 }) >= 0 {
		return errors.New("请输入有效的 API Key")
	}
	aead, err := coordinationCipher()
	if err != nil {
		return err
	}
	nonce := make([]byte, aead.NonceSize())
	if _, err = rand.Read(nonce); err != nil {
		return err
	}
	sealed := base64.RawStdEncoding.EncodeToString(aead.Seal(nonce, nonce, []byte(key), coordinationAAD(id, route.Provider)))
	return upsert(r.DB, "user_configs", map[string]any{"user_id": id, "coordination_key_sealed": sealed, "coordination_provider": route.Provider, "coordination_model": route.Model})
}

// Only a claimed background check uses the plaintext. User directory queries
// select a boolean and never hydrate this credential into a domain.User.
func (r *UsersRepo) CoordinationKey(id int64, route domain.CoordinationRoute) (string, error) {
	var row struct{ Sealed, Provider, Model string }
	err := r.DB.Table("user_configs").Select("COALESCE(coordination_key_sealed,'') AS sealed,coordination_provider AS provider,coordination_model AS model").Where("user_id=?", id).Take(&row).Error
	if err != nil || row.Sealed == "" {
		return "", errors.New("协调凭据不可用")
	}
	if storedCoordinationRoute(row.Provider, row.Model) != route || !route.Valid() {
		return "", ErrCoordRouteChanged
	}
	aead, err := coordinationCipher()
	if err != nil {
		return "", err
	}
	data, err := base64.RawStdEncoding.DecodeString(row.Sealed)
	if err != nil || len(data) < aead.NonceSize()+aead.Overhead() {
		return "", errors.New("协调凭据不可用")
	}
	nonce := data[:aead.NonceSize()]
	plain, err := aead.Open(nil, nonce, data[aead.NonceSize():], coordinationAAD(id, route.Provider))
	if err != nil {
		return "", errors.New("协调凭据不可用")
	}
	return string(plain), nil
}

var ErrCoordRouteChanged = errors.New("模型连接已更改，请核对后重试")
