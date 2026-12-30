package epay

import (
	"bytes"
	"crypto/rsa"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Client 是 Go 版商户 SDK，对应 PHP 的 EpayCore。
type Client struct {
	APIURL       string // 网关根地址，以 / 结尾
	Pid          string
	platformPub  *rsa.PublicKey
	merchantPriv *rsa.PrivateKey
	HTTP         *http.Client
}

// NewClient 创建客户端。密钥可为 PEM 或 Base64 正文。
func NewClient(apiURL, pid, platformPublicKey, merchantPrivateKey string) (*Client, error) {
	pub, err := ParsePublicKey(platformPublicKey)
	if err != nil {
		return nil, errors.New("平台公钥错误: " + err.Error())
	}
	priv, err := ParsePrivateKey(merchantPrivateKey)
	if err != nil {
		return nil, errors.New("商户私钥错误: " + err.Error())
	}
	return &Client{
		APIURL:       strings.TrimRight(apiURL, "/") + "/",
		Pid:          pid,
		platformPub:  pub,
		merchantPriv: priv,
		HTTP:         &http.Client{Timeout: 10 * time.Second},
	}, nil
}

// BuildRequestParam 补充 pid、timestamp、sign、sign_type。
func (c *Client) BuildRequestParam(params map[string]string) (url.Values, error) {
	p := make(map[string]string, len(params)+4)
	for k, v := range params {
		p[k] = v
	}
	p["pid"] = c.Pid
	p["timestamp"] = strconv.FormatInt(time.Now().Unix(), 10)
	sign, err := RSASign(SignContent(p), c.merchantPriv)
	if err != nil {
		return nil, err
	}
	p["sign"] = sign
	p["sign_type"] = "RSA"
	v := url.Values{}
	for k, val := range p {
		v.Set(k, val)
	}
	return v, nil
}

// GetPayLink 生成页面跳转支付链接。
func (c *Client) GetPayLink(params map[string]string) (string, error) {
	v, err := c.BuildRequestParam(params)
	if err != nil {
		return "", err
	}
	return c.APIURL + "api/pay/submit?" + v.Encode(), nil
}

// Execute 调用 API，并校验返回数据签名。
func (c *Client) Execute(path string, params map[string]string) (map[string]string, error) {
	v, err := c.BuildRequestParam(params)
	if err != nil {
		return nil, err
	}
	resp, err := c.HTTP.Post(c.APIURL+strings.TrimLeft(path, "/"), "application/x-www-form-urlencoded", strings.NewReader(v.Encode()))
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var raw map[string]any
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	if err := dec.Decode(&raw); err != nil {
		return nil, errors.New("请求失败")
	}
	arr := Stringify(raw)
	if arr["code"] != "0" {
		if arr["msg"] != "" {
			return nil, errors.New(arr["msg"])
		}
		return nil, errors.New("请求失败")
	}
	if !c.Verify(arr) {
		return nil, errors.New("返回数据验签失败")
	}
	return arr, nil
}

// APIPay 服务端下单。
func (c *Client) APIPay(params map[string]string) (map[string]string, error) {
	return c.Execute("api/pay/create", params)
}

// QueryOrder 查询订单。
func (c *Client) QueryOrder(tradeNo string) (map[string]string, error) {
	return c.Execute("api/pay/query", map[string]string{"trade_no": tradeNo})
}

// OrderStatus 订单是否已支付。
func (c *Client) OrderStatus(tradeNo string) bool {
	r, err := c.QueryOrder(tradeNo)
	return err == nil && r["status"] == "1"
}

// Verify 验证异步通知 / 同步跳转 / 接口返回数据。
func (c *Client) Verify(arr map[string]string) bool {
	if len(arr) == 0 || arr["sign"] == "" || arr["sign_type"] != "RSA" {
		return false
	}
	ts, err := strconv.ParseInt(arr["timestamp"], 10, 64)
	if err != nil {
		return false
	}
	if d := time.Now().Unix() - ts; d > 300 || d < -300 {
		return false
	}
	return RSAVerify(SignContent(arr), arr["sign"], c.platformPub)
}

// VerifyValues 便于直接校验 r.URL.Query() / r.Form。
func (c *Client) VerifyValues(v url.Values) bool {
	m := make(map[string]string, len(v))
	for k := range v {
		m[k] = v.Get(k)
	}
	return c.Verify(m)
}
