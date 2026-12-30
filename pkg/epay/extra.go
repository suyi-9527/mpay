package epay

import (
	"html"
	"sort"
	"strings"
)

// PagePay 生成自动提交的 HTML 表单（页面跳转支付），与 PHP EpayCore::pagePay 输出格式一致。
func (c *Client) PagePay(params map[string]string, button string) (string, error) {
	if button == "" {
		button = "正在跳转"
	}
	v, err := c.BuildRequestParam(params)
	if err != nil {
		return "", err
	}

	keys := make([]string, 0, len(v))
	for k := range v {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	reqURL := c.APIURL + "api/pay/submit"
	var b strings.Builder
	b.WriteString(`<form id="dopay" action="`)
	b.WriteString(html.EscapeString(reqURL))
	b.WriteString(`" method="post">`)
	for _, k := range keys {
		b.WriteString(`<input type="hidden" name="`)
		b.WriteString(html.EscapeString(k))
		b.WriteString(`" value="`)
		b.WriteString(html.EscapeString(v.Get(k)))
		b.WriteString(`"/>`)
	}
	b.WriteString(`<input type="submit" value="`)
	b.WriteString(html.EscapeString(button))
	b.WriteString(`"></form><script>document.getElementById("dopay").submit();</script>`)
	return b.String(), nil
}

// Refund 发起订单退款请求（对应 PHP EpayCore::refund）。
func (c *Client) Refund(outRefundNo, tradeNo, money string) (map[string]string, error) {
	return c.Execute("api/pay/refund", map[string]string{
		"out_refund_no": outRefundNo,
		"trade_no":      tradeNo,
		"money":         money,
	})
}
