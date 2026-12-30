package handler

import (
	"html/template"
	"net/http"
	"net/url"
	"time"

	"github.com/gin-gonic/gin"
	qrcode "github.com/skip2/go-qrcode"

	"mpay/internal/model"
	"mpay/internal/service"
)

// returnURL 构造带签名参数的同步跳转地址。
func (h *Handler) returnURL(o *model.Order) string {
	if o.ReturnURL == "" || o.Status != model.OrderPaid {
		return ""
	}
	u, err := url.Parse(o.ReturnURL)
	if err != nil {
		return ""
	}
	q := u.Query()
	for k, v := range h.Signer.OrderParams(o) {
		q.Set(k, v)
	}
	u.RawQuery = q.Encode()
	return u.String()
}

// Cashier GET /pay/:trade_no 收银台
func (h *Handler) Cashier(c *gin.Context) {
	o, err := h.Orders.Get(c.Param("trade_no"))
	if err != nil {
		h.message(c, "订单不存在", "请返回商户重新下单")
		return
	}
	if o.Status == model.OrderPaid {
		if r := h.returnURL(o); r != "" {
			c.Redirect(http.StatusFound, r)
			return
		}
		h.message(c, "支付成功", "订单 "+o.OutTradeNo+" 已支付，可关闭本页面")
		return
	}
	if o.Status == model.OrderClosed || time.Now().After(o.ExpireAt) {
		h.message(c, "订单已过期", "请返回商户重新下单，已过期订单请勿再付款")
		return
	}
	alipayScheme := ""
	if o.Type == model.TypeAlipay {
		alipayScheme = "alipays://platformapi/startapp?saId=10000007&qrcode=" + url.QueryEscape(o.QRContent)
	}
	c.HTML(http.StatusOK, "cashier.html", gin.H{
		"TradeNo":      o.TradeNo,
		"OutTradeNo":   o.OutTradeNo,
		"Name":         o.Name,
		"Type":         o.Type,
		"TypeName":     service.TypeName(o.Type),
		"Money":        service.FormatMoney(o.Money),
		"RealMoney":    service.FormatMoney(o.RealMoney),
		"Diff":         o.RealMoney != o.Money,
		"ExpireUnix":   o.ExpireAt.Unix(),
		"AlipayScheme": template.URL(alipayScheme),
	})
}

// QRCodeImage GET /pay/:trade_no/qrcode.png
func (h *Handler) QRCodeImage(c *gin.Context) {
	o, err := h.Orders.Get(c.Param("trade_no"))
	if err != nil || o.Status != model.OrderPending {
		c.Status(http.StatusNotFound)
		return
	}
	png, err := qrcode.Encode(o.QRContent, qrcode.Medium, 280)
	if err != nil {
		c.Status(http.StatusInternalServerError)
		return
	}
	c.Header("Cache-Control", "no-store")
	c.Data(http.StatusOK, "image/png", png)
}

// PayStatus GET /pay/:trade_no/status 收银台轮询
func (h *Handler) PayStatus(c *gin.Context) {
	o, err := h.Orders.Get(c.Param("trade_no"))
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"status": -1})
		return
	}
	status := o.Status
	if status == model.OrderPending && time.Now().After(o.ExpireAt) {
		status = model.OrderClosed
	}
	c.JSON(http.StatusOK, gin.H{"status": status, "redirect": h.returnURL(o)})
}
