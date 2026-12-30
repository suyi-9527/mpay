package service

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"time"

	"mpay/internal/model"
	"mpay/pkg/epay"
)

// ---------- 金额工具（统一用"分"存储，避免浮点误差） ----------

var moneyRe = regexp.MustCompile(`^\d{1,8}(\.\d{1,2})?$`)

// ParseMoney 将 "10" / "10.5" / "10.05" 解析为分。
func ParseMoney(s string) (int64, error) {
	if !moneyRe.MatchString(s) {
		return 0, errors.New("金额格式错误")
	}
	var yuan, fen int64
	intPart, frac := s, ""
	for i := 0; i < len(s); i++ {
		if s[i] == '.' {
			intPart, frac = s[:i], s[i+1:]
			break
		}
	}
	yuan, _ = strconv.ParseInt(intPart, 10, 64)
	if len(frac) == 1 {
		frac += "0"
	}
	if frac != "" {
		fen, _ = strconv.ParseInt(frac, 10, 64)
	}
	return yuan*100 + fen, nil
}

func FormatMoney(cents int64) string {
	return fmt.Sprintf("%d.%02d", cents/100, cents%100)
}

func TypeName(t string) string {
	switch t {
	case model.TypeAlipay:
		return "支付宝"
	case model.TypeWxpay:
		return "微信"
	}
	return t
}

func randDigits(n int) string {
	b := make([]byte, n)
	for i := range b {
		v, _ := rand.Int(rand.Reader, big.NewInt(10))
		b[i] = byte('0' + v.Int64())
	}
	return string(b)
}

// NewTradeNo 平台订单号：时间 + 6 位随机数。
func NewTradeNo() string {
	return time.Now().Format("20060102150405") + randDigits(6)
}

// ---------- 平台密钥与签名 ----------

type Signer struct {
	priv *rsa.PrivateKey
}

// LoadOrCreateSigner 读取平台私钥，不存在则自动生成。
func LoadOrCreateSigner(path string) (*Signer, error) {
	if b, err := os.ReadFile(path); err == nil {
		k, err := epay.ParsePrivateKey(string(b))
		if err != nil {
			return nil, fmt.Errorf("平台私钥解析失败: %w", err)
		}
		return &Signer{priv: k}, nil
	}
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return nil, err
	}
	der, _ := x509.MarshalPKCS8PrivateKey(k)
	_ = os.MkdirAll(filepath.Dir(path), 0o700)
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
	if err := os.WriteFile(path, pemBytes, 0o600); err != nil {
		return nil, err
	}
	return &Signer{priv: k}, nil
}

func (s *Signer) PublicKeyBase64() string { return epay.PublicKeyBase64(&s.priv.PublicKey) }

// Sign 为数据补充 timestamp / sign / sign_type（原地修改并返回）。
func (s *Signer) Sign(p map[string]string) map[string]string {
	p["timestamp"] = strconv.FormatInt(time.Now().Unix(), 10)
	delete(p, "sign")
	delete(p, "sign_type")
	sign, _ := epay.RSASign(epay.SignContent(p), s.priv)
	p["sign"] = sign
	p["sign_type"] = "RSA"
	return p
}

// SignAny 用于 JSON 接口返回，允许 code/status 等为整数。
func (s *Signer) SignAny(data map[string]any) map[string]any {
	data["timestamp"] = strconv.FormatInt(time.Now().Unix(), 10)
	delete(data, "sign")
	delete(data, "sign_type")
	sign, _ := epay.RSASign(epay.SignContent(epay.Stringify(data)), s.priv)
	data["sign"] = sign
	data["sign_type"] = "RSA"
	return data
}

// OrderParams 构造异步通知 / 同步跳转参数（已签名）。
func (s *Signer) OrderParams(o *model.Order) map[string]string {
	p := map[string]string{
		"pid":          o.Pid,
		"trade_no":     o.TradeNo,
		"out_trade_no": o.OutTradeNo,
		"api_trade_no": o.TradeNo,
		"type":         o.Type,
		"trade_status": "TRADE_SUCCESS",
		"name":         o.Name,
		"money":        FormatMoney(o.Money),
		"param":        o.Param,
		"addtime":      o.CreatedAt.Format("2006-01-02 15:04:05"),
		"buyer":        "",
	}
	if o.PaidAt != nil {
		p["endtime"] = o.PaidAt.Format("2006-01-02 15:04:05")
	}
	return s.Sign(p)
}
