package handler

import (
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"

	"mpay/internal/model"
	"mpay/internal/service"
)

// 监控端协议兼容 V免签（vmqApk）：
//   心跳  GET /appHeart?t=毫秒时间戳&sign=md5(t+key)
//   推送  GET /appPush?t=毫秒时间戳&type=1微信|2支付宝&price=金额&sign=md5(type+price+t+key)
// 返回  {"code":1,"msg":"成功"}，失败 code=-1。

func vmqResp(c *gin.Context, ok bool, msg string) {
	code := 1
	if !ok {
		code = -1
	}
	c.JSON(http.StatusOK, gin.H{"code": code, "msg": msg, "data": nil})
}

// AppHeart 监控端心跳
func (h *Handler) AppHeart(c *gin.Context) {
	t, sign := c.Request.FormValue("t"), c.Request.FormValue("sign")
	if !h.Monitor.CheckTime(t) {
		vmqResp(c, false, "客户端时间错误")
		return
	}
	if !h.Monitor.CheckSign(t, sign) {
		vmqResp(c, false, "签名校验错误")
		return
	}
	h.Monitor.Heart()
	vmqResp(c, true, "成功")
}

// AppPush 监控端收款推送
func (h *Handler) AppPush(c *gin.Context) {
	r := c.Request
	_ = r.ParseForm()
	t, typ, price, sign := r.FormValue("t"), r.FormValue("type"), r.FormValue("price"), r.FormValue("sign")
	if !h.Monitor.CheckTime(t) {
		vmqResp(c, false, "客户端时间错误")
		return
	}
	if !h.Monitor.CheckSign(typ+price+t, sign) {
		vmqResp(c, false, "签名校验错误")
		return
	}
	if !h.Monitor.UseNonce(sign) {
		vmqResp(c, true, "重复推送已忽略")
		return
	}
	var payType string
	switch typ {
	case "1":
		payType = model.TypeWxpay
	case "2":
		payType = model.TypeAlipay
	default:
		vmqResp(c, false, "不支持的支付类型")
		return
	}
	cents, err := service.ParseMoney(price)
	if err != nil {
		vmqResp(c, false, "金额格式错误")
		return
	}
	h.Monitor.Heart() // 能推送说明在线
	raw := r.URL.RawQuery
	if raw == "" {
		raw = r.Form.Encode()
	}
	o, err := h.Orders.MatchPayment(payType, cents, raw)
	if err != nil {
		if errors.Is(err, service.ErrNoMatch) || errors.Is(err, service.ErrOrderStatus) {
			vmqResp(c, false, "无匹配订单，已记录待人工处理")
			return
		}
		vmqResp(c, false, "处理失败")
		return
	}
	vmqResp(c, true, "成功 "+o.TradeNo)
}
