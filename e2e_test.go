package mpay_test

import (
	"bytes"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"mpay/internal/config"
	"mpay/internal/handler"
	"mpay/internal/model"
	"mpay/internal/router"
	"mpay/internal/service"
	"mpay/internal/store"
	"mpay/pkg/epay"
)

// engineTransport routes http.Client requests directly to a Gin engine in-memory,
// bypassing OS loopback TCP restrictions in sandboxed environments.
type engineTransport struct {
	engine *gin.Engine
}

func (t *engineTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	rec := httptest.NewRecorder()
	t.engine.ServeHTTP(rec, req)
	return rec.Result(), nil
}

func setupE2E(t *testing.T) (*gin.Engine, *config.Config, *service.Signer, *service.OrderService) {
	t.Helper()
	gin.SetMode(gin.TestMode)

	tmpDir := t.TempDir()
	cfg := &config.Config{}
	cfg.Server.Addr = ":0"
	cfg.Server.BaseURL = "https://pay.example.com"
	cfg.Database.Driver = "sqlite"
	cfg.Database.DSN = filepath.Join(tmpDir, "e2e.db")
	cfg.AdminToken = "test-admin-token-123456"
	cfg.PlatformKeyFile = filepath.Join(tmpDir, "platform_private.pem")
	cfg.Monitor.Key = "monitor-secret-key"
	cfg.Monitor.OfflineSeconds = 180
	cfg.Monitor.RejectWhenOffline = true
	cfg.Order.ExpireMinutes = 5
	cfg.Order.AmountOffset = "up"
	cfg.Order.MaxOffsetSteps = 50

	db, err := store.Open(cfg)
	if err != nil {
		t.Fatalf("store.Open failed: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("db.DB failed: %v", err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })

	signer, err := service.LoadOrCreateSigner(cfg.PlatformKeyFile)
	if err != nil {
		t.Fatalf("LoadOrCreateSigner failed: %v", err)
	}
	monitor := service.NewMonitor(db, cfg.Monitor.Key, cfg.Monitor.OfflineSeconds)
	notifier := service.NewNotifier(db, signer)
	orders := service.NewOrderService(db, cfg, monitor)
	orders.OnPaid = func(_ *model.Order) {
		notifier.Kick()
	}

	h := &handler.Handler{
		DB:      db,
		Cfg:     cfg,
		Orders:  orders,
		Signer:  signer,
		Monitor: monitor,
		Notify:  notifier,
	}
	return router.New(h), cfg, signer, orders
}

func doReq(engine *gin.Engine, method, target, body, contentType, bearer string) *httptest.ResponseRecorder {
	var bodyReader *strings.Reader
	if body != "" {
		bodyReader = strings.NewReader(body)
	} else {
		bodyReader = strings.NewReader("")
	}
	req := httptest.NewRequest(method, target, bodyReader)
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	rec := httptest.NewRecorder()
	engine.ServeHTTP(rec, req)
	return rec
}

func md5Hex(s string) string {
	h := md5.Sum([]byte(s))
	return hex.EncodeToString(h[:])
}

func TestE2E_FullFlowAndGoSDK(t *testing.T) {
	engine, cfg, _, _ := setupE2E(t)

	// 1. Health check & Admin page
	rec := doReq(engine, http.MethodGet, "/healthz", "", "", "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"ok"`) {
		t.Fatalf("/healthz unexpected: %d %s", rec.Code, rec.Body.String())
	}

	rec = doReq(engine, http.MethodGet, "/admin", "", "", "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "mpay") {
		t.Fatalf("/admin unexpected: %d", rec.Code)
	}

	// 2. Unauthorized check
	rec = doReq(engine, http.MethodGet, "/admin/api/overview", "", "", "")
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without token, got %d", rec.Code)
	}

	// 3. Monitor QRCode PNG
	rec = doReq(engine, http.MethodGet, "/admin/api/monitor_qrcode.png", "", "", cfg.AdminToken)
	if rec.Code != http.StatusOK || !bytes.HasPrefix(rec.Body.Bytes(), []byte("\x89PNG\r\n\x1a\n")) {
		t.Fatalf("monitor_qrcode.png invalid: code=%d len=%d", rec.Code, rec.Body.Len())
	}

	// 4. Create merchant (auto-generate RSA keypair) & toggle status
	rec = doReq(engine, http.MethodPost, "/admin/api/merchants", `{"name":"E2E测试商户"}`, "application/json", cfg.AdminToken)
	if rec.Code != http.StatusOK {
		t.Fatalf("create merchant failed: %d %s", rec.Code, rec.Body.String())
	}
	var createMerchantResp struct {
		Code int `json:"code"`
		Data struct {
			Merchant struct {
				Pid string `json:"pid"`
			} `json:"merchant"`
			MerchantPrivateKey string `json:"merchant_private_key"`
			PlatformPublicKey  string `json:"platform_public_key"`
			APIURL             string `json:"api_url"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &createMerchantResp); err != nil || createMerchantResp.Code != 0 {
		t.Fatalf("decode create merchant failed: %v %s", err, rec.Body.String())
	}
	pid := createMerchantResp.Data.Merchant.Pid
	privKey := createMerchantResp.Data.MerchantPrivateKey
	pubKey := createMerchantResp.Data.PlatformPublicKey
	if pid == "" || privKey == "" || pubKey == "" {
		t.Fatalf("incomplete merchant credentials: %+v", createMerchantResp.Data)
	}

	// Disable then re-enable merchant
	rec = doReq(engine, http.MethodPatch, "/admin/api/merchants/"+pid, `{"status":0}`, "application/json", cfg.AdminToken)
	if rec.Code != http.StatusOK {
		t.Fatalf("disable merchant failed: %d", rec.Code)
	}
	rec = doReq(engine, http.MethodPatch, "/admin/api/merchants/"+pid, `{"status":1}`, "application/json", cfg.AdminToken)
	if rec.Code != http.StatusOK {
		t.Fatalf("enable merchant failed: %d", rec.Code)
	}

	// 5. Create wxpay & alipay QR codes, test PATCH and DELETE
	rec = doReq(engine, http.MethodPost, "/admin/api/qrcodes", `{"type":"wxpay","amount":"0","content":"wxp://f2f0wxtest","remark":"微信通用"}`, "application/json", cfg.AdminToken)
	if rec.Code != http.StatusOK {
		t.Fatalf("create wxpay qrcode failed: %d %s", rec.Code, rec.Body.String())
	}
	var qrResp struct {
		Code int `json:"code"`
		Data struct {
			ID uint `json:"id"`
		} `json:"data"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &qrResp)
	wxQRID := qrResp.Data.ID

	rec = doReq(engine, http.MethodPatch, fmt.Sprintf("/admin/api/qrcodes/%d", wxQRID), `{"status":0}`, "application/json", cfg.AdminToken)
	if rec.Code != http.StatusOK {
		t.Fatalf("disable qrcode failed: %d", rec.Code)
	}
	rec = doReq(engine, http.MethodPatch, fmt.Sprintf("/admin/api/qrcodes/%d", wxQRID), `{"status":1}`, "application/json", cfg.AdminToken)
	if rec.Code != http.StatusOK {
		t.Fatalf("enable qrcode failed: %d", rec.Code)
	}

	rec = doReq(engine, http.MethodPost, "/admin/api/qrcodes", `{"type":"alipay","amount":"0","content":"https://qr.alipay.com/test123","remark":"支付宝通用"}`, "application/json", cfg.AdminToken)
	if rec.Code != http.StatusOK {
		t.Fatalf("create alipay qrcode failed: %d %s", rec.Code, rec.Body.String())
	}

	// Create temporary QR code and delete it
	rec = doReq(engine, http.MethodPost, "/admin/api/qrcodes", `{"type":"wxpay","amount":"1.00","content":"wxp://tempdel"}`, "application/json", cfg.AdminToken)
	var tmpQR struct {
		Data struct {
			ID uint `json:"id"`
		} `json:"data"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &tmpQR)
	rec = doReq(engine, http.MethodDelete, fmt.Sprintf("/admin/api/qrcodes/%d", tmpQR.Data.ID), "", "", cfg.AdminToken)
	if rec.Code != http.StatusOK {
		t.Fatalf("delete qrcode failed: %d", rec.Code)
	}

	// 6. Initialize Go SDK Client wired directly to Gin engine
	cli, err := epay.NewClient("https://pay.example.com/", pid, pubKey, privKey)
	if err != nil {
		t.Fatalf("epay.NewClient failed: %v", err)
	}
	cli.HTTP = &http.Client{Transport: &engineTransport{engine: engine}}

	// Monitor offline -> order rejected
	_, err = cli.APIPay(map[string]string{
		"type":         "wxpay",
		"out_trade_no": "OFFLINE-001",
		"money":        "10.00",
		"name":         "离线拦截测试",
		"notify_url":   "https://merchant.example.com/notify",
	})
	if err == nil || !strings.Contains(err.Error(), "不在线") {
		t.Fatalf("expected offline rejection, got err=%v", err)
	}

	// 7. Send monitor heartbeat -> online
	nowMs := strconv.FormatInt(time.Now().UnixMilli(), 10)
	heartSign := md5Hex(nowMs + cfg.Monitor.Key)
	rec = doReq(engine, http.MethodGet, "/appHeart?t="+nowMs+"&sign="+heartSign, "", "", "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"code":1`) {
		t.Fatalf("appHeart failed: %d %s", rec.Code, rec.Body.String())
	}
	rec = doReq(engine, http.MethodGet, "/admin/api/overview", "", "", cfg.AdminToken)
	if !strings.Contains(rec.Body.String(), `"monitor_online":true`) {
		t.Fatalf("expected monitor_online=true, got %s", rec.Body.String())
	}

	// 8. Two concurrent/consecutive orders of 10.00 -> 10.00 and 10.01
	res1, err := cli.APIPay(map[string]string{
		"type":         "wxpay",
		"out_trade_no": "ORD-001",
		"money":        "10.00",
		"name":         "商品A",
		"notify_url":   "https://merchant.example.com/notify",
		"return_url":   "https://merchant.example.com/return",
	})
	if err != nil {
		t.Fatalf("APIPay #1 failed: %v", err)
	}
	if res1["pay_type"] != "jump" || res1["trade_no"] == "" {
		t.Fatalf("unexpected APIPay #1 response: %+v", res1)
	}

	res2, err := cli.APIPay(map[string]string{
		"type":         "wxpay",
		"out_trade_no": "ORD-002",
		"money":        "10.00",
		"name":         "商品B",
		"notify_url":   "https://merchant.example.com/notify",
		"return_url":   "https://merchant.example.com/return",
	})
	if err != nil {
		t.Fatalf("APIPay #2 failed: %v", err)
	}
	tradeNo2 := res2["trade_no"]

	q2, err := cli.QueryOrder(tradeNo2)
	if err != nil {
		t.Fatalf("QueryOrder #2 failed: %v", err)
	}
	if q2["money"] != "10.00" || q2["real_money"] != "10.01" || q2["status"] != "0" {
		t.Fatalf("expected money=10.00 real_money=10.01 status=0, got %+v", q2)
	}

	// 9. Test PagePay HTML, GetPayLink (/api/pay/submit 302), Alipay Cashier (#ZgotmplZ check), QRCode PNG, and Refund
	formHTML, err := cli.PagePay(map[string]string{
		"type":         "alipay",
		"out_trade_no": "ORD-ALI-001",
		"money":        "5.00",
		"name":         "支付宝测试",
		"notify_url":   "https://merchant.example.com/notify",
	}, "立即付款")
	if err != nil || !strings.Contains(formHTML, `action="https://pay.example.com/api/pay/submit"`) || !strings.Contains(formHTML, `value="立即付款"`) {
		t.Fatalf("PagePay output unexpected: err=%v html=%s", err, formHTML)
	}

	payLink, err := cli.GetPayLink(map[string]string{
		"type":         "alipay",
		"out_trade_no": "ORD-ALI-002",
		"money":        "6.00",
		"name":         "支付宝跳转",
		"notify_url":   "https://merchant.example.com/notify",
	})
	if err != nil {
		t.Fatalf("GetPayLink failed: %v", err)
	}
	uLink, _ := url.Parse(payLink)
	rec = doReq(engine, http.MethodGet, uLink.RequestURI(), "", "", "")
	if rec.Code != http.StatusFound {
		t.Fatalf("/api/pay/submit expected 302, got %d %s", rec.Code, rec.Body.String())
	}
	loc := rec.Header().Get("Location")
	uLoc, _ := url.Parse(loc)
	rec = doReq(engine, http.MethodGet, uLoc.RequestURI(), "", "", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("cashier page failed: %d", rec.Code)
	}
	cashierBody := rec.Body.String()
	if !strings.Contains(cashierBody, "alipays://platformapi/startapp") || strings.Contains(cashierBody, "ZgotmplZ") {
		t.Fatalf("alipay cashier scheme broken or escaped as ZgotmplZ")
	}

	rec = doReq(engine, http.MethodGet, uLoc.Path+"/qrcode.png", "", "", "")
	if rec.Code != http.StatusOK || !bytes.HasPrefix(rec.Body.Bytes(), []byte("\x89PNG\r\n\x1a\n")) {
		t.Fatalf("cashier qrcode.png invalid: %d", rec.Code)
	}

	if _, err := cli.Refund("REF-1", tradeNo2, "10.00"); err == nil || !strings.Contains(err.Error(), "不支持") {
		t.Fatalf("expected refund unsupported error, got %v", err)
	}

	// 10. Simulate Monitor POST /appPush for 10.01 (wxpay type=1)
	pushTs := strconv.FormatInt(time.Now().UnixMilli(), 10)
	pushSign := md5Hex("1" + "10.01" + pushTs + cfg.Monitor.Key)
	pushForm := url.Values{"t": {pushTs}, "type": {"1"}, "price": {"10.01"}, "sign": {pushSign}}.Encode()
	rec = doReq(engine, http.MethodPost, "/appPush", pushForm, "application/x-www-form-urlencoded", "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"code":1`) || !strings.Contains(rec.Body.String(), tradeNo2) {
		t.Fatalf("appPush match failed: %d %s", rec.Code, rec.Body.String())
	}

	// Replay same sign -> ignored
	rec = doReq(engine, http.MethodPost, "/appPush", pushForm, "application/x-www-form-urlencoded", "")
	if !strings.Contains(rec.Body.String(), "重复推送已忽略") {
		t.Fatalf("expected replay protection, got %s", rec.Body.String())
	}

	// Unmatched push 88.88 -> recorded in unmatched payments
	unmatchSign := md5Hex("1" + "88.88" + pushTs + cfg.Monitor.Key)
	unmatchForm := url.Values{"t": {pushTs}, "type": {"1"}, "price": {"88.88"}, "sign": {unmatchSign}}.Encode()
	rec = doReq(engine, http.MethodPost, "/appPush", unmatchForm, "application/x-www-form-urlencoded", "")
	if !strings.Contains(rec.Body.String(), `"code":-1`) {
		t.Fatalf("expected unmatched -1, got %s", rec.Body.String())
	}
	rec = doReq(engine, http.MethodGet, "/admin/api/payments?matched=0", "", "", cfg.AdminToken)
	if !strings.Contains(rec.Body.String(), "8888") {
		t.Fatalf("expected unmatched 8888 in payments log, got %s", rec.Body.String())
	}

	// 11. Verify OrderStatus, PayStatus redirect signature, manual paid & renotify
	if !cli.OrderStatus(tradeNo2) {
		t.Fatalf("expected OrderStatus(tradeNo2) == true")
	}
	rec = doReq(engine, http.MethodGet, "/pay/"+tradeNo2+"/status", "", "", "")
	var stResp struct {
		Status   int    `json:"status"`
		Redirect string `json:"redirect"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &stResp)
	if stResp.Status != model.OrderPaid || stResp.Redirect == "" {
		t.Fatalf("unexpected pay status: %+v", stResp)
	}
	uRedir, err := url.Parse(stResp.Redirect)
	if err != nil || !cli.VerifyValues(uRedir.Query()) {
		t.Fatalf("redirect URL signature verification failed: %s", stResp.Redirect)
	}
	if uRedir.Query().Get("money") != "10.00" || uRedir.Query().Get("trade_status") != "TRADE_SUCCESS" {
		t.Fatalf("unexpected redirect query params: %v", uRedir.Query())
	}

	// Manual paid for ORD-001
	tradeNo1 := res1["trade_no"]
	rec = doReq(engine, http.MethodPost, "/admin/api/orders/"+tradeNo1+"/paid", "", "", cfg.AdminToken)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"status":1`) {
		t.Fatalf("manual paid failed: %d %s", rec.Code, rec.Body.String())
	}
	rec = doReq(engine, http.MethodPost, "/admin/api/orders/"+tradeNo1+"/renotify", "", "", cfg.AdminToken)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"code":0`) {
		t.Fatalf("renotify failed: %d %s", rec.Code, rec.Body.String())
	}
}

func TestE2E_GoServerWithPHP8SDK(t *testing.T) {
	phpBin, err := exec.LookPath("php")
	if err != nil {
		t.Fatalf("php binary is required for cross-language test: %v", err)
	}

	engine, cfg, signer, orders := setupE2E(t)

	// Create merchant & qrcode & bring monitor online
	rec := doReq(engine, http.MethodPost, "/admin/api/merchants", `{"name":"PHP8联调商户"}`, "application/json", cfg.AdminToken)
	var mResp struct {
		Data struct {
			Merchant struct {
				Pid string `json:"pid"`
			} `json:"merchant"`
			MerchantPrivateKey string `json:"merchant_private_key"`
			PlatformPublicKey  string `json:"platform_public_key"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &mResp); err != nil || mResp.Data.Merchant.Pid == "" {
		t.Fatalf("create merchant failed: %v %s", err, rec.Body.String())
	}
	pid := mResp.Data.Merchant.Pid
	privKey := mResp.Data.MerchantPrivateKey
	pubKey := mResp.Data.PlatformPublicKey

	_ = doReq(engine, http.MethodPost, "/admin/api/qrcodes", `{"type":"wxpay","amount":"0","content":"wxp://php-interop"}`, "application/json", cfg.AdminToken)
	nowMs := strconv.FormatInt(time.Now().UnixMilli(), 10)
	_ = doReq(engine, http.MethodGet, "/appHeart?t="+nowMs+"&sign="+md5Hex(nowMs+cfg.Monitor.Key), "", "", "")

	phpSDKPath, err := filepath.Abs(filepath.Join("sdk", "php", "EpayCore.class.php"))
	if err != nil {
		t.Fatalf("abs path failed: %v", err)
	}

	// Step A: Use real PHP 8 EpayCore::getPayLink() to generate signed order parameters
	phpGenScript := filepath.Join(t.TempDir(), "gen.php")
	genCode := fmt.Sprintf(`<?php
require %q;
$client = new EpayCore([
    'apiurl' => 'https://pay.example.com/',
    'pid' => %q,
    'platform_public_key' => %q,
    'merchant_private_key' => %q,
]);
$url = $client->getPayLink([
    'type' => 'wxpay',
    'out_trade_no' => 'PHP-ORD-001',
    'money' => '12.34',
    'name' => 'PHP跨语言商品',
    'notify_url' => 'https://merchant.example.com/notify.php',
    'return_url' => 'https://merchant.example.com/return.php',
    'param' => 'uid=99&vip=1',
]);
echo parse_url($url, PHP_URL_QUERY);
`, phpSDKPath, pid, pubKey, privKey)
	if err := os.WriteFile(phpGenScript, []byte(genCode), 0o600); err != nil {
		t.Fatalf("write php gen script failed: %v", err)
	}
	phpExtDir := filepath.Join(filepath.Dir(phpBin), "ext")
	runPHP := func(script string) ([]byte, error) {
		args := []string{}
		if _, err := os.Stat(filepath.Join(phpExtDir, "php_openssl.dll")); err == nil {
			args = append(args, "-d", "extension_dir="+phpExtDir, "-d", "extension=openssl")
		}
		args = append(args, script)
		return exec.Command(phpBin, args...).CombinedOutput()
	}

	out, err := runPHP(phpGenScript)
	if err != nil {
		t.Fatalf("php gen failed: %v\n%s", err, string(out))
	}
	signedQuery := strings.TrimSpace(string(out))

	// Step B: Submit PHP-signed parameters to Go Gin /api/pay/create
	rec = doReq(engine, http.MethodPost, "/api/pay/create", signedQuery, "application/x-www-form-urlencoded", "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"code":0`) {
		t.Fatalf("Go /api/pay/create rejected PHP signature: %d %s", rec.Code, rec.Body.String())
	}
	createJSON := rec.Body.String()

	var createMap map[string]any
	_ = json.Unmarshal([]byte(createJSON), &createMap)
	tradeNo, _ := createMap["trade_no"].(string)
	if tradeNo == "" {
		t.Fatalf("missing trade_no in Go response: %s", createJSON)
	}

	// Step C: Mark order paid and generate Go async notify params
	paidOrder, err := orders.ManualPaid(tradeNo)
	if err != nil {
		t.Fatalf("ManualPaid failed: %v", err)
	}
	notifyParams := signer.OrderParams(paidOrder)
	notifyJSONBytes, _ := json.Marshal(notifyParams)

	// Step D: Use real PHP 8 EpayCore::verify() to verify Go's JSON response & async notify params (and tampered rejection)
	phpVerifyScript := filepath.Join(t.TempDir(), "verify.php")
	verifyCode := fmt.Sprintf(`<?php
require %q;
$client = new EpayCore([
    'apiurl' => 'https://pay.example.com/',
    'pid' => %q,
    'platform_public_key' => %q,
    'merchant_private_key' => %q,
]);
$createResp = json_decode(%q, true);
$notifyResp = json_decode(%q, true);

if (!$client->verify($createResp)) {
    fwrite(STDERR, "verify createResp failed\n");
    exit(1);
}
$tamperedCreate = $createResp;
$tamperedCreate['trade_no'] .= 'X';
if ($client->verify($tamperedCreate)) {
    fwrite(STDERR, "tampered createResp unexpectedly passed\n");
    exit(2);
}

if (!$client->verify($notifyResp) || ($notifyResp['money'] ?? '') !== '12.34' || ($notifyResp['trade_status'] ?? '') !== 'TRADE_SUCCESS') {
    fwrite(STDERR, "verify notifyResp failed\n");
    exit(3);
}
$tamperedNotify = $notifyResp;
$tamperedNotify['money'] = '0.01';
if ($client->verify($tamperedNotify)) {
    fwrite(STDERR, "tampered notifyResp unexpectedly passed\n");
    exit(4);
}
echo "PHP_INTEROP_OK";
`, phpSDKPath, pid, pubKey, privKey, createJSON, string(notifyJSONBytes))
	if err := os.WriteFile(phpVerifyScript, []byte(verifyCode), 0o600); err != nil {
		t.Fatalf("write php verify script failed: %v", err)
	}
	out, err = runPHP(phpVerifyScript)
	if err != nil || strings.TrimSpace(string(out)) != "PHP_INTEROP_OK" {
		t.Fatalf("php verify failed: %v\n%s", err, string(out))
	}
}
