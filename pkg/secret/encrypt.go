// Package secret 为数据层与服务凭据提供带版本前缀和领域 AAD 绑定的 AES-GCM 认证加密。
package secret

import (
	"crypto/aes"
	"crypto/cipher"
	"encoding/base64"
	"errors"
	"strings"
)

const prefix = "sec1:"

// ValidateKey 校验密钥满足 AES-128 / AES-192 / AES-256 的 16/24/32 字节长度要求。
func ValidateKey(key string) error {
	switch len(key) {
	case 16, 24, 32:
		return nil
	default:
		return errors.New("data.secret 长度必须为 16、24 或 32 字节")
	}
}

// aead 根据所用保护材料初始化带认证的加密组件。
func aead(key string) (cipher.AEAD, error) {
	if err := ValidateKey(key); err != nil {
		return nil, err
	}
	block, err := aes.NewCipher([]byte(key))
	if err != nil {
		return nil, err
	}
	return cipher.NewGCMWithRandomNonce(block)
}

// Encrypt 返回带版本标记、随机 nonce 并与非空 aad（如表与字段作用域）强绑定的认证密文。
func Encrypt(value, key, aad string) (string, error) {
	aad = strings.TrimSpace(aad)
	if aad == "" {
		return "", errors.New("凭据加密必须指定非空 AAD 作用域")
	}
	a, err := aead(key)
	if err != nil {
		return "", err
	}
	return prefix + base64.RawStdEncoding.EncodeToString(a.Seal(nil, nil, []byte(value), []byte(aad))), nil
}

// Decrypt 校验版本前缀与 AAD 完整性后返回凭据明文。
func Decrypt(value, key, aad string) (string, error) {
	aad = strings.TrimSpace(aad)
	if aad == "" {
		return "", errors.New("凭据解密必须指定非空 AAD 作用域")
	}
	body, ok := strings.CutPrefix(value, prefix)
	if !ok {
		return "", errors.New("未知凭据格式")
	}
	raw, err := base64.RawStdEncoding.DecodeString(body)
	if err != nil {
		return "", err
	}
	a, err := aead(key)
	if err != nil {
		return "", err
	}
	p, err := a.Open(nil, nil, raw, []byte(aad))
	return string(p), err
}
