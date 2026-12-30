package handler

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"mpay/internal/config"
	"mpay/internal/model"
	"mpay/internal/service"
	"mpay/pkg/epay"
)

type Handler struct {
	DB      *gorm.DB
	Cfg     *config.Config
	Orders  *service.OrderService
	Signer  *service.Signer
	Monitor *service.Monitor
	Notify  *service.Notifier
}

func (h *Handler) baseURL(c *gin.Context) string {
	if h.Cfg.Server.BaseURL != "" {
		return h.Cfg.Server.BaseURL
	}
	scheme := "http"
	if c.Request.TLS != nil || c.GetHeader("X-Forwarded-Proto") == "https" {
		scheme = "https"
	}
	return scheme + "://" + c.Request.Host
}

func (h *Handler) cashierURL(c *gin.Context, o *model.Order) string {
	return h.baseURL(c) + "/pay/" + o.TradeNo
}

func formParams(c *gin.Context) map[string]string {
	_ = c.Request.ParseMultipartForm(1 << 20) // 内部会先 ParseForm，兼容 GET 与 POST
	p := make(map[string]string, len(c.Request.Form))
	for k, v := range c.Request.Form {
		if len(v) > 0 {
			p[k] = v[0]
		}
	}
	return p
}

// verifyMerchant 校验商户请求签名（易支付 V2 RSA）。
func (h *Handler) verifyMerchant(p map[string]string) (*model.Merchant, error) {
	if p["pid"] == "" {
		return nil, errors.New("pid 不能为空")
	}
	var m model.Merchant
	if err := h.DB.Where("pid = ?", p["pid"]).First(&m).Error; err != nil {
		return nil, errors.New("商户不存在")
	}
	if m.Status != 1 {
		return nil, errors.New("商户已被禁用")
	}
	if p["sign_type"] != "RSA" {
		return nil, errors.New("sign_type 仅支持 RSA")
	}
	ts, err := strconv.ParseInt(p["timestamp"], 10, 64)
	if err != nil {
		return nil, errors.New("timestamp 错误")
	}
	if d := time.Now().Unix() - ts; d > 300 || d < -300 {
		return nil, errors.New("请求已过期，请检查服务器时间")
	}
	pub, err := epay.ParsePublicKey(m.PublicKey)
	if err != nil {
		return nil, errors.New("商户公钥配置错误")
	}
	if !epay.RSAVerify(epay.SignContent(p), p["sign"], pub) {
		return nil, errors.New("签名校验失败")
	}
	return &m, nil
}

func inputFrom(p map[string]string, c *gin.Context) service.CreateInput {
	ip := p["clientip"]
	if ip == "" {
		ip = c.ClientIP()
	}
	return service.CreateInput{
		Type: p["type"], OutTradeNo: p["out_trade_no"], NotifyURL: p["notify_url"],
		ReturnURL: p["return_url"], Name: p["name"], Money: p["money"],
		ClientIP: ip, Param: p["param"], Method: p["method"],
	}
}

func fail(c *gin.Context, msg string) {
	c.JSON(http.StatusOK, gin.H{"code": -1, "msg": msg})
}

// Create POST /api/pay/create —— SDK apiPay()
func (h *Handler) Create(c *gin.Context) {
	p := formParams(c)
	m, err := h.verifyMerchant(p)
	if err != nil {
		fail(c, err.Error())
		return
	}
	o, err := h.Orders.Create(m, inputFrom(p, c))
	if err != nil {
		fail(c, err.Error())
		return
	}
	// 个人码需要用户看到精确金额（可能带尾差），统一跳转到收银台。
	c.JSON(http.StatusOK, h.Signer.SignAny(map[string]any{
		"code":     0,
		"trade_no": o.TradeNo,
		"pay_type": "jump",
		"pay_info": h.cashierURL(c, o),
	}))
}

// Submit GET/POST /api/pay/submit —— SDK pagePay() / getPayLink()
func (h *Handler) Submit(c *gin.Context) {
	p := formParams(c)
	m, err := h.verifyMerchant(p)
	if err != nil {
		h.message(c, "下单失败", err.Error())
		return
	}
	o, err := h.Orders.Create(m, inputFrom(p, c))
	if err != nil {
		h.message(c, "下单失败", err.Error())
		return
	}
	c.Redirect(http.StatusFound, h.cashierURL(c, o))
}

// Query POST /api/pay/query —— SDK queryOrder()
func (h *Handler) Query(c *gin.Context) {
	p := formParams(c)
	m, err := h.verifyMerchant(p)
	if err != nil {
		fail(c, err.Error())
		return
	}
	var o *model.Order
	switch {
	case p["trade_no"] != "":
		o, err = h.Orders.Get(p["trade_no"])
	case p["out_trade_no"] != "":
		o, err = h.Orders.GetByOut(m.Pid, p["out_trade_no"])
	default:
		fail(c, "trade_no 与 out_trade_no 不能同时为空")
		return
	}
	if err != nil || o.Pid != m.Pid {
		fail(c, "订单不存在")
		return
	}
	status := 0
	endtime := ""
	if o.Status == model.OrderPaid {
		status = 1
		if o.PaidAt != nil {
			endtime = o.PaidAt.Format("2006-01-02 15:04:05")
		}
	}
	c.JSON(http.StatusOK, h.Signer.SignAny(map[string]any{
		"code":         0,
		"trade_no":     o.TradeNo,
		"out_trade_no": o.OutTradeNo,
		"api_trade_no": o.TradeNo,
		"type":         o.Type,
		"pid":          o.Pid,
		"addtime":      o.CreatedAt.Format("2006-01-02 15:04:05"),
		"endtime":      endtime,
		"name":         o.Name,
		"money":        service.FormatMoney(o.Money),
		"real_money":   service.FormatMoney(o.RealMoney),
		"refundmoney":  "0.00",
		"status":       status,
		"buyer":        "",
		"clientip":     o.ClientIP,
		"param":        o.Param,
	}))
}

// Refund POST /api/pay/refund —— 个人码无法原路退款。
func (h *Handler) Refund(c *gin.Context) {
	p := formParams(c)
	if _, err := h.verifyMerchant(p); err != nil {
		fail(c, err.Error())
		return
	}
	fail(c, "个人收款码不支持自动退款，请联系管理员线下处理")
}

func (h *Handler) message(c *gin.Context, title, msg string) {
	c.HTML(http.StatusOK, "message.html", gin.H{"Title": title, "Msg": strings.TrimSpace(msg)})
}
