// Package epay 实现易支付 V2（RSA）协议的签名工具与 Go 版商户 SDK，
// 与官方 PHP SDK（EpayCore.class.php）的签名规则逐字节一致。
package epay

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"sort"
	"strconv"
	"strings"
)

// phpTrimChars 与 PHP trim() 默认去除的字符集一致。
const phpTrimChars = " \t\n\r\x00\x0B"

// SignContent 生成待签名字符串：按 key 升序，跳过 sign、sign_type 和空值，以 & 连接 k=v。
func SignContent(params map[string]string) string {
	keys := make([]string, 0, len(params))
	for k, v := range params {
		if k == "sign" || k == "sign_type" || strings.Trim(v, phpTrimChars) == "" {
			continue
		}
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	for i, k := range keys {
		if i > 0 {
			b.WriteByte('&')
		}
		b.WriteString(k)
		b.WriteByte('=')
		b.WriteString(params[k])
	}
	return b.String()
}

// RSASign 使用 SHA256WithRSA 签名，返回 Base64。
func RSASign(content string, key *rsa.PrivateKey) (string, error) {
	h := sha256.Sum256([]byte(content))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, h[:])
	if err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(sig), nil
}

// RSAVerify 校验 SHA256WithRSA 签名。
func RSAVerify(content, sign string, key *rsa.PublicKey) bool {
	sig, err := base64.StdEncoding.DecodeString(sign)
	if err != nil {
		return false
	}
	h := sha256.Sum256([]byte(content))
	return rsa.VerifyPKCS1v15(key, crypto.SHA256, h[:], sig) == nil
}

// keyBytes 接受 PEM 或去掉首尾标记的 Base64 正文。
func keyBytes(s string) ([]byte, error) {
	s = strings.TrimSpace(s)
	if strings.HasPrefix(s, "-----") {
		blk, _ := pem.Decode([]byte(s))
		if blk == nil {
			return nil, errors.New("无效的 PEM 密钥")
		}
		return blk.Bytes, nil
	}
	s = strings.NewReplacer("\n", "", "\r", "", " ", "", "\t", "").Replace(s)
	return base64.StdEncoding.DecodeString(s)
}

// ParsePrivateKey 解析 PKCS#8 / PKCS#1 私钥。
func ParsePrivateKey(s string) (*rsa.PrivateKey, error) {
	der, err := keyBytes(s)
	if err != nil {
		return nil, err
	}
	if k, err := x509.ParsePKCS8PrivateKey(der); err == nil {
		if rk, ok := k.(*rsa.PrivateKey); ok {
			return rk, nil
		}
		return nil, errors.New("不是 RSA 私钥")
	}
	return x509.ParsePKCS1PrivateKey(der)
}

// ParsePublicKey 解析 X.509 SubjectPublicKeyInfo / PKCS#1 公钥。
func ParsePublicKey(s string) (*rsa.PublicKey, error) {
	der, err := keyBytes(s)
	if err != nil {
		return nil, err
	}
	if k, err := x509.ParsePKIXPublicKey(der); err == nil {
		if rk, ok := k.(*rsa.PublicKey); ok {
			return rk, nil
		}
		return nil, errors.New("不是 RSA 公钥")
	}
	return x509.ParsePKCS1PublicKey(der)
}

// PrivateKeyBase64 导出 PKCS#8 私钥 Base64 正文（无 PEM 首尾）。
func PrivateKeyBase64(k *rsa.PrivateKey) string {
	der, _ := x509.MarshalPKCS8PrivateKey(k)
	return base64.StdEncoding.EncodeToString(der)
}

// PublicKeyBase64 导出 SubjectPublicKeyInfo 公钥 Base64 正文（无 PEM 首尾）。
func PublicKeyBase64(k *rsa.PublicKey) string {
	der, _ := x509.MarshalPKIXPublicKey(k)
	return base64.StdEncoding.EncodeToString(der)
}

// GenerateKeyPair 生成 2048 位 RSA 密钥对，返回 (PKCS#8 私钥, SPKI 公钥) Base64 正文。
func GenerateKeyPair() (priv string, pub string, err error) {
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return "", "", err
	}
	return PrivateKeyBase64(k), PublicKeyBase64(&k.PublicKey), nil
}

// Stringify 将 JSON 解码结果转换为与 PHP 一致的字符串形式，数组/对象/null 被忽略（PHP 签名时也会跳过）。
func Stringify(m map[string]any) map[string]string {
	out := make(map[string]string, len(m))
	for k, v := range m {
		switch x := v.(type) {
		case string:
			out[k] = x
		case json.Number:
			out[k] = x.String()
		case int:
			out[k] = strconv.Itoa(x)
		case int64:
			out[k] = strconv.FormatInt(x, 10)
		case bool:
			if x {
				out[k] = "1"
			} else {
				out[k] = ""
			}
		}
	}
	return out
}
