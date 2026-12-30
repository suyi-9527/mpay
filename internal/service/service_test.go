package service

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"

	"mpay/internal/config"
	"mpay/internal/model"
	"mpay/internal/store"
	"mpay/pkg/epay"
)

type testEnv struct {
	cfg      *config.Config
	db       *gorm.DB
	monitor  *Monitor
	signer   *Signer
	orderSvc *OrderService
	merchant *model.Merchant
	mchPriv  string
}

func setupTestEnv(t *testing.T, modifyCfg func(*config.Config)) *testEnv {
	t.Helper()
	tmpDir := t.TempDir()

	cfg := &config.Config{}
	cfg.Database.Driver = "sqlite"
	cfg.Database.DSN = filepath.Join(tmpDir, "test.db")
	cfg.AdminToken = "test_admin_token_123456"
	cfg.PlatformKeyFile = filepath.Join(tmpDir, "platform_private.pem")
	cfg.Monitor.Key = "monitor_secret_key"
	cfg.Monitor.OfflineSeconds = 180
	cfg.Monitor.RejectWhenOffline = false
	cfg.Order.ExpireMinutes = 5
	cfg.Order.AmountOffset = "up"
	cfg.Order.MaxOffsetSteps = 50

	if modifyCfg != nil {
		modifyCfg(cfg)
	}

	db, err := store.Open(cfg)
	if err != nil {
		t.Fatalf("store.Open failed: %v", err)
	}
	t.Cleanup(func() {
		if sqlDB, err := db.DB(); err == nil {
			_ = sqlDB.Close()
		}
	})

	signer, err := LoadOrCreateSigner(cfg.PlatformKeyFile)
	if err != nil {
		t.Fatalf("LoadOrCreateSigner failed: %v", err)
	}

	mchPriv, mchPub, err := epay.GenerateKeyPair()
	if err != nil {
		t.Fatalf("epay.GenerateKeyPair failed: %v", err)
	}
	merchant := &model.Merchant{
		Pid:       "1001",
		Name:      "测试商户",
		PublicKey: mchPub,
		Status:    1,
	}
	if err := db.Create(merchant).Error; err != nil {
		t.Fatalf("create merchant failed: %v", err)
	}

	mon := NewMonitor(db, cfg.Monitor.Key, cfg.Monitor.OfflineSeconds)
	orderSvc := NewOrderService(db, cfg, mon)

	return &testEnv{
		cfg:      cfg,
		db:       db,
		monitor:  mon,
		signer:   signer,
		orderSvc: orderSvc,
		merchant: merchant,
		mchPriv:  mchPriv,
	}
}

func addQRCode(t *testing.T, db *gorm.DB, typ string, amount int64, content string) *model.QRCode {
	t.Helper()
	qr := &model.QRCode{
		Type:    typ,
		Amount:  amount,
		Content: content,
		Status:  1,
	}
	if err := db.Create(qr).Error; err != nil {
		t.Fatalf("create qrcode failed: %v", err)
	}
	return qr
}

func TestParseAndFormatMoney(t *testing.T) {
	validCases := []struct {
		in        string
		wantCents int64
		wantFmt   string
	}{
		{"0.01", 1, "0.01"},
		{"10", 1000, "10.00"},
		{"10.5", 1050, "10.50"},
		{"10.05", 1005, "10.05"},
		{"0", 0, "0.00"},
		{"0.00", 0, "0.00"},
		{"99999999.99", 9999999999, "99999999.99"},
	}

	for _, tc := range validCases {
		cents, err := ParseMoney(tc.in)
		if err != nil {
			t.Fatalf("ParseMoney(%q) unexpected error: %v", tc.in, err)
		}
		if cents != tc.wantCents {
			t.Fatalf("ParseMoney(%q) = %d, want %d", tc.in, cents, tc.wantCents)
		}
		if gotFmt := FormatMoney(cents); gotFmt != tc.wantFmt {
			t.Fatalf("FormatMoney(%d) = %q, want %q", cents, gotFmt, tc.wantFmt)
		}
	}

	invalidCases := []string{
		"",              // 空串
		"-1",            // 负数
		"-0.01",         // 负小数
		"10.001",        // 三位小数
		"0.123",         // 三位小数
		"100000000",     // 整数部分超 8 位（超长）
		"123456789.01",  // 超长
		"10.",           // 缺少小数位
		".50",           // 缺少整数位
		"10.5.0",        // 多小数点
		" 10.00",        // 前导空格
		"10.00 ",        // 尾随空格
		"abc",           // 非数字
	}

	for _, raw := range invalidCases {
		if cents, err := ParseMoney(raw); err == nil {
			t.Fatalf("ParseMoney(%q) expected error, but got %d", raw, cents)
		}
	}
}

func TestSignerLoadOrCreateReload(t *testing.T) {
	keyPath := filepath.Join(t.TempDir(), "nested", "platform_private.pem")
	s1, err := LoadOrCreateSigner(keyPath)
	if err != nil {
		t.Fatalf("first LoadOrCreateSigner failed: %v", err)
	}
	s2, err := LoadOrCreateSigner(keyPath)
	if err != nil {
		t.Fatalf("second LoadOrCreateSigner failed: %v", err)
	}
	if s1.PublicKeyBase64() != s2.PublicKeyBase64() {
		t.Fatalf("expected persisted keypair to match across reloads")
	}
}

func TestOrderCreateAmountOffsetUp(t *testing.T) {
	env := setupTestEnv(t, func(c *config.Config) {
		c.Order.AmountOffset = "up"
		c.Order.MaxOffsetSteps = 3
	})
	addQRCode(t, env.db, model.TypeWxpay, 0, "wxp://generic")

	wantCents := []int64{1000, 1001, 1002}
	for i, want := range wantCents {
		o, err := env.orderSvc.Create(env.merchant, CreateInput{
			Type:       model.TypeWxpay,
			OutTradeNo: fmt.Sprintf("UP_ORDER_%d", i+1),
			Name:       "测试递增订单",
			Money:      "10.00",
			NotifyURL:  "https://merchant.example.com/notify",
		})
		if err != nil {
			t.Fatalf("Create order #%d failed: %v", i+1, err)
		}
		if o.Money != 1000 || o.RealMoney != want {
			t.Fatalf("order #%d got Money=%d RealMoney=%d, want Money=1000 RealMoney=%d", i+1, o.Money, o.RealMoney, want)
		}
	}

	// 第 4 单超出 MaxOffsetSteps=3，应返回 ErrAmountBusy
	_, err := env.orderSvc.Create(env.merchant, CreateInput{
		Type:       model.TypeWxpay,
		OutTradeNo: "UP_ORDER_OVERFLOW",
		Name:       "超出步数订单",
		Money:      "10.00",
		NotifyURL:  "https://merchant.example.com/notify",
	})
	if !errors.Is(err, ErrAmountBusy) {
		t.Fatalf("expected ErrAmountBusy, got %v", err)
	}
}

func TestOrderCreateAmountOffsetDownBoundary(t *testing.T) {
	env := setupTestEnv(t, func(c *config.Config) {
		c.Order.AmountOffset = "down"
		c.Order.MaxOffsetSteps = 10
	})
	addQRCode(t, env.db, model.TypeAlipay, 0, "https://qr.alipay.com/generic")

	// 1. 常规金额连续递减：10.00 -> 1000, 999, 998
	for i, want := range []int64{1000, 999, 998} {
		o, err := env.orderSvc.Create(env.merchant, CreateInput{
			Type:       model.TypeAlipay,
			OutTradeNo: fmt.Sprintf("DOWN_10_%d", i+1),
			Name:       "测试递减订单",
			Money:      "10.00",
			NotifyURL:  "https://merchant.example.com/notify",
		})
		if err != nil {
			t.Fatalf("Create down order #%d failed: %v", i+1, err)
		}
		if o.RealMoney != want {
			t.Fatalf("down order #%d RealMoney=%d, want %d", i+1, o.RealMoney, want)
		}
	}

	// 2. 低金额边界：0.02 元（2 分）在 MaxOffsetSteps=10 下最多只能分配 2 分和 1 分（0.01 元），
	// 第 3 单触达 <= 0 边界必须中止并返回 ErrAmountBusy，绝不能产生 <= 0 的非法实付金额！
	o1, err := env.orderSvc.Create(env.merchant, CreateInput{
		Type:       model.TypeAlipay,
		OutTradeNo: "DOWN_LOW_1",
		Name:       "低金额测试1",
		Money:      "0.02",
		NotifyURL:  "https://merchant.example.com/notify",
	})
	if err != nil || o1.RealMoney != 2 {
		t.Fatalf("expected 2 cents for 1st 0.02 order, got order=%+v err=%v", o1, err)
	}

	o2, err := env.orderSvc.Create(env.merchant, CreateInput{
		Type:       model.TypeAlipay,
		OutTradeNo: "DOWN_LOW_2",
		Name:       "低金额测试2",
		Money:      "0.02",
		NotifyURL:  "https://merchant.example.com/notify",
	})
	if err != nil || o2.RealMoney != 1 {
		t.Fatalf("expected 1 cent for 2nd 0.02 order, got order=%+v err=%v", o2, err)
	}

	o3, err := env.orderSvc.Create(env.merchant, CreateInput{
		Type:       model.TypeAlipay,
		OutTradeNo: "DOWN_LOW_3",
		Name:       "低金额测试3",
		Money:      "0.02",
		NotifyURL:  "https://merchant.example.com/notify",
	})
	if !errors.Is(err, ErrAmountBusy) {
		t.Fatalf("expected ErrAmountBusy when 0.01 cent cannot decrement further, got order=%+v err=%v", o3, err)
	}

	// 校验数据库中没有任何 <= 0 的锁或订单
	var illegalLocks int64
	env.db.Model(&model.AmountLock{}).Where("real_money <= 0").Count(&illegalLocks)
	if illegalLocks != 0 {
		t.Fatalf("found %d illegal AmountLock rows with real_money <= 0", illegalLocks)
	}
}

func TestOrderCreateConcurrentUniqueRealMoney(t *testing.T) {
	env := setupTestEnv(t, func(c *config.Config) {
		c.Order.AmountOffset = "up"
		c.Order.MaxOffsetSteps = 50
	})
	addQRCode(t, env.db, model.TypeWxpay, 0, "wxp://concurrent-generic")

	const workers = 15
	startCh := make(chan struct{})
	var wg sync.WaitGroup
	orders := make([]*model.Order, workers)
	errs := make([]error, workers)

	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-startCh
			orders[idx], errs[idx] = env.orderSvc.Create(env.merchant, CreateInput{
				Type:       model.TypeWxpay,
				OutTradeNo: fmt.Sprintf("CONC_ORDER_%02d", idx),
				Name:       "并发安全测试商品",
				Money:      "20.00",
				NotifyURL:  "https://merchant.example.com/notify",
			})
		}(i)
	}

	close(startCh)
	wg.Wait()

	seen := make(map[int64]string, workers)
	for i := 0; i < workers; i++ {
		if errs[i] != nil {
			t.Fatalf("goroutine #%d Create failed: %v", i, errs[i])
		}
		o := orders[i]
		if prevTradeNo, dup := seen[o.RealMoney]; dup {
			t.Fatalf("duplicate RealMoney=%d assigned to both %s and %s", o.RealMoney, prevTradeNo, o.TradeNo)
		}
		seen[o.RealMoney] = o.TradeNo
	}
	if len(seen) != workers {
		t.Fatalf("expected %d distinct RealMoney values, got %d", workers, len(seen))
	}
	for cents := int64(2000); cents < 2000+workers; cents++ {
		if _, ok := seen[cents]; !ok {
			t.Fatalf("expected RealMoney=%d to be allocated in [2000..2014]", cents)
		}
	}
}

func TestOrderCreateQRCodeSelectionStrategy(t *testing.T) {
	env := setupTestEnv(t, nil)

	// 1. 无可用收款码（包含仅存在禁用码、其他渠道码）时返回 ErrNoQRCode
	env.db.Create(&model.QRCode{Type: model.TypeWxpay, Amount: 0, Content: "wxp://disabled", Status: 0})
	addQRCode(t, env.db, model.TypeAlipay, 0, "https://qr.alipay.com/other-type")

	_, err := env.orderSvc.Create(env.merchant, CreateInput{
		Type:       model.TypeWxpay,
		OutTradeNo: "QR_NONE",
		Name:       "无收款码测试",
		Money:      "10.00",
		NotifyURL:  "https://merchant.example.com/notify",
	})
	if !errors.Is(err, ErrNoQRCode) {
		t.Fatalf("expected ErrNoQRCode, got %v", err)
	}

	// 验证事务已回滚，未残留孤儿 AmountLock
	var lockCount int64
	env.db.Model(&model.AmountLock{}).Count(&lockCount)
	if lockCount != 0 {
		t.Fatalf("expected AmountLock rollback on ErrNoQRCode, got %d locks", lockCount)
	}

	// 2. 同时存在 Amount=0 通用码与 Amount=1000 固定金额码：
	// 第 1 单实付 1000 分应优先命中固定金额码；第 2 单实付 1001 分无对应固定码应回退命中通用码。
	genericQR := addQRCode(t, env.db, model.TypeWxpay, 0, "wxp://generic-0")
	fixed1000QR := addQRCode(t, env.db, model.TypeWxpay, 1000, "wxp://fixed-1000")

	o1, err := env.orderSvc.Create(env.merchant, CreateInput{
		Type:       model.TypeWxpay,
		OutTradeNo: "QR_FIXED_HIT",
		Name:       "固定码优先测试",
		Money:      "10.00",
		NotifyURL:  "https://merchant.example.com/notify",
	})
	if err != nil {
		t.Fatalf("Create o1 failed: %v", err)
	}
	if o1.RealMoney != 1000 || o1.QRCodeID != fixed1000QR.ID || o1.QRContent != fixed1000QR.Content {
		t.Fatalf("expected fixed QRCode (id=%d), got RealMoney=%d QRCodeID=%d QRContent=%q",
			fixed1000QR.ID, o1.RealMoney, o1.QRCodeID, o1.QRContent)
	}

	o2, err := env.orderSvc.Create(env.merchant, CreateInput{
		Type:       model.TypeWxpay,
		OutTradeNo: "QR_GENERIC_FALLBACK",
		Name:       "通用码回退测试",
		Money:      "10.00",
		NotifyURL:  "https://merchant.example.com/notify",
	})
	if err != nil {
		t.Fatalf("Create o2 failed: %v", err)
	}
	if o2.RealMoney != 1001 || o2.QRCodeID != genericQR.ID || o2.QRContent != genericQR.Content {
		t.Fatalf("expected generic QRCode fallback (id=%d), got RealMoney=%d QRCodeID=%d QRContent=%q",
			genericQR.ID, o2.RealMoney, o2.QRCodeID, o2.QRContent)
	}
}

func TestOrderCreateIdempotency(t *testing.T) {
	env := setupTestEnv(t, nil)
	addQRCode(t, env.db, model.TypeWxpay, 0, "wxp://generic")
	addQRCode(t, env.db, model.TypeAlipay, 0, "https://qr.alipay.com/generic")

	baseIn := CreateInput{
		Type:       model.TypeWxpay,
		OutTradeNo: "IDEM_001",
		Name:       "幂等订单",
		Money:      "15.00",
		NotifyURL:  "https://merchant.example.com/notify",
	}

	first, err := env.orderSvc.Create(env.merchant, baseIn)
	if err != nil {
		t.Fatalf("initial Create failed: %v", err)
	}

	// 1. 有效期内同 (pid, out_trade_no) 且金额、支付方式一致 -> 返回原订单
	idem, err := env.orderSvc.Create(env.merchant, baseIn)
	if err != nil {
		t.Fatalf("idempotent Create failed: %v", err)
	}
	if idem.TradeNo != first.TradeNo || idem.RealMoney != first.RealMoney {
		t.Fatalf("idempotent Create returned different order: got %+v, want %+v", idem, first)
	}

	// 2. 金额不同 -> ErrDuplicate
	diffMoney := baseIn
	diffMoney.Money = "16.00"
	if _, err := env.orderSvc.Create(env.merchant, diffMoney); !errors.Is(err, ErrDuplicate) {
		t.Fatalf("expected ErrDuplicate for different money, got %v", err)
	}

	// 3. 支付方式不同 -> ErrDuplicate
	diffType := baseIn
	diffType.Type = model.TypeAlipay
	if _, err := env.orderSvc.Create(env.merchant, diffType); !errors.Is(err, ErrDuplicate) {
		t.Fatalf("expected ErrDuplicate for different type, got %v", err)
	}

	// 4. 订单已支付后重复提交 -> ErrDuplicate
	if _, err := env.orderSvc.MatchPayment(model.TypeWxpay, first.RealMoney, "paid"); err != nil {
		t.Fatalf("MatchPayment failed: %v", err)
	}
	if _, err := env.orderSvc.Create(env.merchant, baseIn); !errors.Is(err, ErrDuplicate) {
		t.Fatalf("expected ErrDuplicate after order paid, got %v", err)
	}

	// 5. 订单已过期后重复提交 -> ErrDuplicate
	expIn := CreateInput{
		Type:       model.TypeWxpay,
		OutTradeNo: "IDEM_EXPIRED",
		Name:       "过期幂等测试",
		Money:      "15.00",
		NotifyURL:  "https://merchant.example.com/notify",
	}
	expOrder, err := env.orderSvc.Create(env.merchant, expIn)
	if err != nil {
		t.Fatalf("Create expOrder failed: %v", err)
	}
	env.db.Model(&model.Order{}).Where("id = ?", expOrder.ID).Update("expire_at", time.Now().Add(-time.Minute))
	if _, err := env.orderSvc.Create(env.merchant, expIn); !errors.Is(err, ErrDuplicate) {
		t.Fatalf("expected ErrDuplicate after order expired, got %v", err)
	}
}

func TestOrderCreateMonitorOfflineInterception(t *testing.T) {
	env := setupTestEnv(t, func(c *config.Config) {
		c.Monitor.RejectWhenOffline = true
		c.Monitor.OfflineSeconds = 180
	})
	addQRCode(t, env.db, model.TypeWxpay, 0, "wxp://generic")

	if env.monitor.Online() {
		t.Fatalf("expected monitor to be offline before first heartbeat")
	}

	in := CreateInput{
		Type:       model.TypeWxpay,
		OutTradeNo: "OFFLINE_TEST_001",
		Name:       "监控离线拦截测试",
		Money:      "10.00",
		NotifyURL:  "https://merchant.example.com/notify",
	}
	if _, err := env.orderSvc.Create(env.merchant, in); !errors.Is(err, ErrOffline) {
		t.Fatalf("expected ErrOffline when monitor has no heartbeat, got %v", err)
	}

	// 发送心跳后恢复在线并允许下单
	env.monitor.Heart()
	if !env.monitor.Online() {
		t.Fatalf("expected monitor to be online after Heart()")
	}
	o, err := env.orderSvc.Create(env.merchant, in)
	if err != nil || o == nil {
		t.Fatalf("expected Create to succeed after Heart(), got order=%+v err=%v", o, err)
	}
}

func TestMonitorSignTimeAndNonce(t *testing.T) {
	env := setupTestEnv(t, nil)
	mon := env.monitor

	// 1. CheckSign MD5 常量时间验签
	content := "1" + "10.01" + "1798608900000"
	sum := md5.Sum([]byte(content + env.cfg.Monitor.Key))
	validSign := hex.EncodeToString(sum[:])

	if !mon.CheckSign(content, validSign) {
		t.Fatalf("CheckSign failed for valid md5 signature")
	}
	if mon.CheckSign(content+"tamper", validSign) {
		t.Fatalf("CheckSign unexpectedly passed on tampered content")
	}
	if mon.CheckSign(content, strings.ToUpper(validSign)) {
		t.Fatalf("CheckSign unexpectedly passed on uppercase hex")
	}
	if mon.CheckSign(content, "bad_sign") {
		t.Fatalf("CheckSign unexpectedly passed on wrong signature")
	}

	// 2. CheckTime 秒与毫秒时间戳兼容及 ±300s 边界
	nowSec := time.Now().Unix()
	nowMs := time.Now().UnixMilli()

	validTimes := []string{
		strconv.FormatInt(nowSec, 10),
		strconv.FormatInt(nowMs, 10),
		strconv.FormatInt(nowSec-298, 10),
		strconv.FormatInt(nowSec+298, 10),
		strconv.FormatInt(nowMs-298*1000, 10),
		strconv.FormatInt(nowMs+298*1000, 10),
	}
	for _, ts := range validTimes {
		if !mon.CheckTime(ts) {
			t.Fatalf("CheckTime(%q) expected true, got false", ts)
		}
	}

	invalidTimes := []string{
		strconv.FormatInt(nowSec-305, 10),
		strconv.FormatInt(nowSec+305, 10),
		strconv.FormatInt(nowMs-305*1000, 10),
		strconv.FormatInt(nowMs+305*1000, 10),
		"not-a-timestamp",
		"",
	}
	for _, ts := range invalidTimes {
		if mon.CheckTime(ts) {
			t.Fatalf("CheckTime(%q) expected false, got true", ts)
		}
	}

	// 3. UseNonce 防重放：首次 true，第二次 false
	if !mon.UseNonce(validSign) {
		t.Fatalf("first UseNonce(%q) expected true", validSign)
	}
	if mon.UseNonce(validSign) {
		t.Fatalf("second UseNonce(%q) expected false (replay rejected)", validSign)
	}
	if !mon.UseNonce("another_unique_sign") {
		t.Fatalf("UseNonce for distinct sign expected true")
	}

	// 4. 心跳持久化加载校验
	mon.Heart()
	reloadedMon := NewMonitor(env.db, env.cfg.Monitor.Key, env.cfg.Monitor.OfflineSeconds)
	if !reloadedMon.Online() {
		t.Fatalf("expected reloaded Monitor to restore last heartbeat from setting table")
	}
}

func TestMatchPaymentManualPaidAndExpirer(t *testing.T) {
	env := setupTestEnv(t, nil)
	addQRCode(t, env.db, model.TypeWxpay, 0, "wxp://generic")

	// 1. 未匹配收款推送 -> 返回 ErrNoMatch 且写入 PaymentLog{Matched: false}
	_, err := env.orderSvc.MatchPayment(model.TypeWxpay, 8888, "raw_unmatched_query")
	if !errors.Is(err, ErrNoMatch) {
		t.Fatalf("expected ErrNoMatch, got %v", err)
	}
	var missLog model.PaymentLog
	if err := env.db.Where("money = ?", 8888).First(&missLog).Error; err != nil {
		t.Fatalf("expected PaymentLog for unmatched push: %v", err)
	}
	if missLog.Matched || missLog.TradeNo != "" || missLog.Raw != "raw_unmatched_query" {
		t.Fatalf("unexpected unmatched PaymentLog: %+v", missLog)
	}

	// 2. 下单后 MatchPayment 命中 -> 变更为 OrderPaid、释放 AmountLock（同金额可立即再次分配）、记录 PaymentLog{Matched: true}
	var paidCallbackTradeNo string
	env.orderSvc.OnPaid = func(o *model.Order) {
		paidCallbackTradeNo = o.TradeNo
	}

	o1, err := env.orderSvc.Create(env.merchant, CreateInput{
		Type:       model.TypeWxpay,
		OutTradeNo: "MATCH_001",
		Name:       "正常匹配订单",
		Money:      "10.00",
		NotifyURL:  "https://merchant.example.com/notify",
	})
	if err != nil || o1.RealMoney != 1000 {
		t.Fatalf("Create o1 failed: %+v, err=%v", o1, err)
	}

	matchedOrder, err := env.orderSvc.MatchPayment(model.TypeWxpay, 1000, "raw_matched_1000")
	if err != nil {
		t.Fatalf("MatchPayment failed: %v", err)
	}
	if matchedOrder.Status != model.OrderPaid || matchedOrder.PaidAt == nil {
		t.Fatalf("expected OrderPaid with non-nil PaidAt, got %+v", matchedOrder)
	}
	if paidCallbackTradeNo != o1.TradeNo {
		t.Fatalf("expected OnPaid callback for %s, got %s", o1.TradeNo, paidCallbackTradeNo)
	}

	var hitLog model.PaymentLog
	if err := env.db.Where("trade_no = ?", o1.TradeNo).First(&hitLog).Error; err != nil {
		t.Fatalf("expected PaymentLog for matched order: %v", err)
	}
	if !hitLog.Matched || hitLog.Money != 1000 {
		t.Fatalf("unexpected matched PaymentLog: %+v", hitLog)
	}

	// 验证 AmountLock 已释放：新下一笔 10.00 元订单应立即再次分配到 1000 分！
	oReuse, err := env.orderSvc.Create(env.merchant, CreateInput{
		Type:       model.TypeWxpay,
		OutTradeNo: "MATCH_REUSE_1000",
		Name:       "锁释放复用验证",
		Money:      "10.00",
		NotifyURL:  "https://merchant.example.com/notify",
	})
	if err != nil {
		t.Fatalf("Create oReuse failed: %v", err)
	}
	if oReuse.RealMoney != 1000 {
		t.Fatalf("expected released RealMoney=1000 to be immediately reused, got %d", oReuse.RealMoney)
	}

	// 3. 过期订单被 RunExpirer 关闭并释放 AmountLock 后，调用 ManualPaid 人工补单仍可将其置为 OrderPaid
	past := time.Now().Add(-time.Minute)
	env.db.Model(&model.Order{}).Where("id = ?", oReuse.ID).Update("expire_at", past)
	env.db.Model(&model.AmountLock{}).Where("trade_no = ?", oReuse.TradeNo).Update("expire_at", past)

	expCtx, expCancel := context.WithCancel(context.Background())
	defer expCancel()
	go env.orderSvc.RunExpirer(expCtx)

	deadline := time.Now().Add(13 * time.Second)
	closed := false
	for time.Now().Before(deadline) {
		cur, err := env.orderSvc.Get(oReuse.TradeNo)
		var lockLeft int64
		env.db.Model(&model.AmountLock{}).Where("trade_no = ?", oReuse.TradeNo).Count(&lockLeft)
		if err == nil && cur.Status == model.OrderClosed && lockLeft == 0 {
			closed = true
			break
		}
		time.Sleep(150 * time.Millisecond)
	}
	expCancel()
	if !closed {
		t.Fatalf("RunExpirer did not close expired order and release AmountLock within timeout")
	}

	manualOrder, err := env.orderSvc.ManualPaid(oReuse.TradeNo)
	if err != nil {
		t.Fatalf("ManualPaid on closed order failed: %v", err)
	}
	if manualOrder.Status != model.OrderPaid || manualOrder.PaidAt == nil {
		t.Fatalf("expected closed order to become OrderPaid after ManualPaid, got %+v", manualOrder)
	}

	// 已支付订单再次补单应返回 ErrOrderStatus
	if _, err := env.orderSvc.ManualPaid(oReuse.TradeNo); !errors.Is(err, ErrOrderStatus) {
		t.Fatalf("expected ErrOrderStatus when calling ManualPaid on already paid order, got %v", err)
	}
}

func TestNotifierSuccessVerifyAndRetryBackoff(t *testing.T) {
	env := setupTestEnv(t, nil)
	addQRCode(t, env.db, model.TypeWxpay, 0, "wxp://generic")

	epayClient, err := epay.NewClient("http://localhost:8080", env.merchant.Pid, env.signer.PublicKeyBase64(), env.mchPriv)
	if err != nil {
		t.Fatalf("epay.NewClient failed: %v", err)
	}

	var (
		mu             sync.Mutex
		receivedValues = map[string]url.Values{}
		verifyPassed   = map[string]bool{}
		failMode       atomic.Bool
	)

	merchantSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if failMode.Load() {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte("internal server error"))
			return
		}
		q := r.URL.Query()
		ok := epayClient.VerifyValues(q)
		mu.Lock()
		receivedValues[q.Get("out_trade_no")] = q
		verifyPassed[q.Get("out_trade_no")] = ok
		mu.Unlock()

		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(" SUCCESS \n"))
	}))
	defer merchantSrv.Close()

	notifier := NewNotifier(env.db, env.signer)
	attachTestServer(t, merchantSrv, notifier.client)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go notifier.Run(ctx)

	env.orderSvc.OnPaid = func(_ *model.Order) {
		notifier.Kick()
	}

	// 创建两笔同金额 10.00 元订单：
	// 第 1 笔 RealMoney=1000（用于测试商户 500 失败退避）
	// 第 2 笔 RealMoney=1001（带 +0.01 尾差，用于测试商户返回 " SUCCESS \n"、SDK 验签以及回调 money 为原价 "10.00"）
	orderFail, err := env.orderSvc.Create(env.merchant, CreateInput{
		Type:       model.TypeWxpay,
		OutTradeNo: "NOTIFY_FAIL_500",
		Name:       "回调500退避测试",
		Money:      "10.00",
		NotifyURL:  merchantSrv.URL + "/notify",
		Param:      "attach_fail",
	})
	if err != nil {
		t.Fatalf("Create orderFail failed: %v", err)
	}

	orderTailSuccess, err := env.orderSvc.Create(env.merchant, CreateInput{
		Type:       model.TypeWxpay,
		OutTradeNo: "NOTIFY_TAIL_OK",
		Name:       "尾差回调成功测试",
		Money:      "10.00",
		NotifyURL:  merchantSrv.URL + "/notify",
		Param:      "attach_ok",
	})
	if err != nil {
		t.Fatalf("Create orderTailSuccess failed: %v", err)
	}
	if orderTailSuccess.Money != 1000 || orderTailSuccess.RealMoney != 1001 {
		t.Fatalf("expected Money=1000 RealMoney=1001, got Money=%d RealMoney=%d",
			orderTailSuccess.Money, orderTailSuccess.RealMoney)
	}

	// 场景 A：商户返回 " SUCCESS \n" -> NotifySuccess + epay.Client.VerifyValues 通过 + money 为原价 "10.00"
	failMode.Store(false)
	if _, err := env.orderSvc.MatchPayment(model.TypeWxpay, 1001, "push_1001"); err != nil {
		t.Fatalf("MatchPayment(1001) failed: %v", err)
	}

	waitForCondition(t, 3*time.Second, func() bool {
		cur, err := env.orderSvc.Get(orderTailSuccess.TradeNo)
		return err == nil && cur.NotifyStatus == model.NotifySuccess && cur.NotifyCount == 1
	}, "orderTailSuccess NotifyStatus -> NotifySuccess")

	mu.Lock()
	q := receivedValues["NOTIFY_TAIL_OK"]
	verified := verifyPassed["NOTIFY_TAIL_OK"]
	mu.Unlock()

	if !verified {
		t.Fatalf("merchant epay.Client.VerifyValues failed on notify query: %v", q)
	}
	if q.Get("money") != "10.00" {
		t.Fatalf("notify callback money = %q, want original order price \"10.00\" (not tail RealMoney \"10.01\")", q.Get("money"))
	}
	if q.Get("trade_status") != "TRADE_SUCCESS" || q.Get("param") != "attach_ok" {
		t.Fatalf("unexpected callback query params: %v", q)
	}

	// 场景 B：商户返回 HTTP 500 -> NotifyCount 递增为 1，NotifyStatus 仍为 NotifyPending，且推进 NextNotifyAt
	failMode.Store(true)
	beforeFail := time.Now()
	if _, err := env.orderSvc.MatchPayment(model.TypeWxpay, 1000, "push_1000"); err != nil {
		t.Fatalf("MatchPayment(1000) failed: %v", err)
	}

	waitForCondition(t, 3*time.Second, func() bool {
		cur, err := env.orderSvc.Get(orderFail.TradeNo)
		return err == nil && cur.NotifyCount == 1
	}, "orderFail NotifyCount -> 1")

	failedCur, err := env.orderSvc.Get(orderFail.TradeNo)
	if err != nil {
		t.Fatalf("Get(orderFail) failed: %v", err)
	}
	if failedCur.NotifyStatus != model.NotifyPending {
		t.Fatalf("expected NotifyPending after 1st 500 error, got %d", failedCur.NotifyStatus)
	}
	if failedCur.NextNotifyAt == nil || !failedCur.NextNotifyAt.After(beforeFail.Add(10*time.Second)) {
		t.Fatalf("expected NextNotifyAt to advance by ~15s backoff, got %v (before=%v)", failedCur.NextNotifyAt, beforeFail)
	}

	// 场景 C：重试次数耗尽后标记 NotifyFailed，且 Renotify 可重置并再次通知成功
	now := time.Now().Add(-time.Second)
	env.db.Model(&model.Order{}).Where("id = ?", failedCur.ID).Updates(map[string]any{
		"notify_count":   len(notifyBackoff),
		"next_notify_at": now,
	})
	notifier.Kick()
	waitForCondition(t, 3*time.Second, func() bool {
		cur, err := env.orderSvc.Get(orderFail.TradeNo)
		return err == nil && cur.NotifyStatus == model.NotifyFailed
	}, "orderFail NotifyStatus -> NotifyFailed after exhausting retries")

	failMode.Store(false)
	if err := env.orderSvc.Renotify(orderFail.TradeNo); err != nil {
		t.Fatalf("Renotify failed: %v", err)
	}
	notifier.Kick()
	waitForCondition(t, 3*time.Second, func() bool {
		cur, err := env.orderSvc.Get(orderFail.TradeNo)
		return err == nil && cur.NotifyStatus == model.NotifySuccess && cur.NotifyCount == 1
	}, "orderFail Renotify -> NotifySuccess")
}

func waitForCondition(t *testing.T, timeout time.Duration, cond func() bool, desc string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(30 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", desc)
}

type pipeListener struct {
	ch     chan net.Conn
	closed chan struct{}
	once   sync.Once
}

func newPipeListener() *pipeListener {
	return &pipeListener{
		ch:     make(chan net.Conn, 16),
		closed: make(chan struct{}),
	}
}

func (l *pipeListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.ch:
		return c, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

func (l *pipeListener) Close() error {
	l.once.Do(func() { close(l.closed) })
	return nil
}

func (l *pipeListener) Addr() net.Addr {
	return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0}
}

func (l *pipeListener) DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	if c, err := (&net.Dialer{}).DialContext(ctx, network, addr); err == nil {
		return c, nil
	}
	c1, c2 := net.Pipe()
	select {
	case l.ch <- c2:
		return c1, nil
	case <-l.closed:
		_ = c1.Close()
		_ = c2.Close()
		return nil, net.ErrClosed
	case <-ctx.Done():
		_ = c1.Close()
		_ = c2.Close()
		return nil, ctx.Err()
	}
}

func attachTestServer(t *testing.T, srv *httptest.Server, cli *http.Client) {
	t.Helper()
	pl := newPipeListener()
	go func() { _ = srv.Config.Serve(pl) }()
	t.Cleanup(func() { _ = pl.Close() })
	cli.Transport = &http.Transport{DialContext: pl.DialContext}
}

func TestCommonHelpersAndOrderValidate(t *testing.T) {
	env := setupTestEnv(t, nil)
	addQRCode(t, env.db, model.TypeAlipay, 0, "https://qr.alipay.com/generic")

	if TypeName(model.TypeAlipay) != "支付宝" || TypeName(model.TypeWxpay) != "微信" || TypeName("other") != "other" {
		t.Fatalf("unexpected TypeName outputs")
	}

	signedAny := env.signer.SignAny(map[string]any{
		"code":   0,
		"status": 1,
		"money":  "10.00",
	})
	epayCli, err := epay.NewClient("http://localhost", env.merchant.Pid, env.signer.PublicKeyBase64(), env.mchPriv)
	if err != nil {
		t.Fatalf("epay.NewClient failed: %v", err)
	}
	if !epayCli.Verify(epay.Stringify(signedAny)) {
		t.Fatalf("SignAny failed epay.Client.Verify")
	}

	// Input validation error branches
	badInputs := []CreateInput{
		{Type: "qqpay", OutTradeNo: "V1", Name: "N", Money: "1.00", NotifyURL: "https://a.com/n"},
		{Type: model.TypeAlipay, OutTradeNo: "", Name: "N", Money: "1.00", NotifyURL: "https://a.com/n"},
		{Type: model.TypeAlipay, OutTradeNo: "V2", Name: "   ", Money: "1.00", NotifyURL: "https://a.com/n"},
		{Type: model.TypeAlipay, OutTradeNo: "V3", Name: "N", Money: "1.00", NotifyURL: "ftp://a.com/n"},
		{Type: model.TypeAlipay, OutTradeNo: "V4", Name: "N", Money: "1.00", NotifyURL: "https://a.com/n", ReturnURL: "not-a-url"},
		{Type: model.TypeAlipay, OutTradeNo: "V5", Name: "N", Money: "0.00", NotifyURL: "https://a.com/n"},
		{Type: model.TypeAlipay, OutTradeNo: "V6", Name: "N", Money: "1.00", NotifyURL: "https://a.com/n", Param: strings.Repeat("x", 513)},
	}
	for i, in := range badInputs {
		if _, err := env.orderSvc.Create(env.merchant, in); err == nil {
			t.Fatalf("badInput #%d expected validation error, got nil", i)
		}
	}

	okOrder, err := env.orderSvc.Create(env.merchant, CreateInput{
		Type:       model.TypeAlipay,
		OutTradeNo: "GET_BY_OUT_001",
		Name:       "查询测试",
		Money:      "1.00",
		NotifyURL:  "https://a.com/n",
		ReturnURL:  "https://a.com/r",
	})
	if err != nil {
		t.Fatalf("Create failed: %v", err)
	}
	gotByOut, err := env.orderSvc.GetByOut(env.merchant.Pid, "GET_BY_OUT_001")
	if err != nil || gotByOut.TradeNo != okOrder.TradeNo {
		t.Fatalf("GetByOut mismatch: got=%+v err=%v", gotByOut, err)
	}
}

