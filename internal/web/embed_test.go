package web

import (
	"bytes"
	"html/template"
	"strings"
	"testing"
)

func TestMustTemplates(t *testing.T) {
	tmpl := MustTemplates()

	for _, name := range []string{"cashier.html", "message.html", "admin.html"} {
		if tmpl.Lookup(name) == nil {
			t.Fatalf("missing template %q", name)
		}
	}

	// 验证 message.html 渲染
	var buf bytes.Buffer
	if err := tmpl.ExecuteTemplate(&buf, "message.html", map[string]any{
		"Title": "订单已过期",
		"Msg":   "请返回商户重新下单，已过期订单请勿再付款",
	}); err != nil {
		t.Fatalf("execute message.html: %v", err)
	}
	if !strings.Contains(buf.String(), "订单已过期") {
		t.Fatalf("message.html output missing title")
	}

	// 验证 cashier.html 渲染（含尾差与 AlipayScheme template.URL）
	buf.Reset()
	scheme := template.URL("alipays://platformapi/startapp?saId=10000007&qrcode=https%3A%2F%2Fqr.alipay.com%2Ffkx123")
	if err := tmpl.ExecuteTemplate(&buf, "cashier.html", map[string]any{
		"TradeNo":      "20261230134500123456",
		"OutTradeNo":   "M202612300001",
		"Name":         "VIP会员月卡",
		"Type":         "alipay",
		"TypeName":     "支付宝",
		"Money":        "10.00",
		"RealMoney":    "10.01",
		"Diff":         true,
		"ExpireUnix":   int64(1798608900),
		"AlipayScheme": scheme,
	}); err != nil {
		t.Fatalf("execute cashier.html: %v", err)
	}
	out := buf.String()
	if strings.Contains(out, "ZgotmplZ") {
		t.Fatalf("cashier.html contains unsafe URL filter ZgotmplZ")
	}
	if !strings.Contains(out, "alipays://platformapi/startapp") || !strings.Contains(out, "10.01") {
		t.Fatalf("cashier.html missing expected content")
	}

	// 验证 admin.html 渲染（无任何服务端复杂变量）
	buf.Reset()
	if err := tmpl.ExecuteTemplate(&buf, "admin.html", nil); err != nil {
		t.Fatalf("execute admin.html: %v", err)
	}
	if !strings.Contains(buf.String(), "mpay_admin_token") {
		t.Fatalf("admin.html missing expected script content")
	}
}
