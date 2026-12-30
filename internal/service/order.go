package service

import (
	"context"
	"crypto/rand"
	"errors"
	"log"
	"math/big"
	"net/url"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"mpay/internal/config"
	"mpay/internal/model"
)

var (
	ErrNoMatch     = errors.New("未找到匹配的待支付订单")
	ErrDuplicate   = errors.New("商户订单号已存在")
	ErrNoQRCode    = errors.New("暂无可用收款码")
	ErrAmountBusy  = errors.New("该金额待支付订单过多，请稍后再试")
	ErrOffline     = errors.New("收款监控端不在线，暂停收款")
	ErrOrderStatus = errors.New("订单状态不允许该操作")
)

type CreateInput struct {
	Type, OutTradeNo, NotifyURL, ReturnURL, Name, Money, ClientIP, Param, Method string
}

type OrderService struct {
	db      *gorm.DB
	cfg     *config.Config
	monitor *Monitor
	OnPaid  func(o *model.Order) // 支付成功回调（触发通知）
}

func NewOrderService(db *gorm.DB, cfg *config.Config, m *Monitor) *OrderService {
	return &OrderService{db: db, cfg: cfg, monitor: m}
}

func validURL(s string) bool {
	u, err := url.Parse(s)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != ""
}

func (in *CreateInput) validate() (int64, error) {
	if in.Type != model.TypeAlipay && in.Type != model.TypeWxpay {
		return 0, errors.New("不支持的支付方式，仅支持 alipay / wxpay")
	}
	if in.OutTradeNo == "" || len(in.OutTradeNo) > 64 {
		return 0, errors.New("out_trade_no 不能为空且不超过 64 位")
	}
	if in.Name = strings.TrimSpace(in.Name); in.Name == "" || len([]rune(in.Name)) > 127 {
		return 0, errors.New("商品名称不能为空且不超过 127 字")
	}
	if !validURL(in.NotifyURL) || len(in.NotifyURL) > 512 {
		return 0, errors.New("notify_url 格式错误")
	}
	if in.ReturnURL != "" && (!validURL(in.ReturnURL) || len(in.ReturnURL) > 512) {
		return 0, errors.New("return_url 格式错误")
	}
	if len(in.Param) > 512 {
		return 0, errors.New("param 过长")
	}
	cents, err := ParseMoney(in.Money)
	if err != nil {
		return 0, err
	}
	if cents <= 0 {
		return 0, errors.New("金额必须大于 0")
	}
	return cents, nil
}

// Create 创建订单：分配唯一实付金额 → 选择收款码 → 入库。同商户订单号重复提交且仍有效时返回原订单。
func (s *OrderService) Create(m *model.Merchant, in CreateInput) (*model.Order, error) {
	cents, err := in.validate()
	if err != nil {
		return nil, err
	}
	if s.cfg.Monitor.RejectWhenOffline && !s.monitor.Online() {
		return nil, ErrOffline
	}
	var exist model.Order
	err = s.db.Where("pid = ? AND out_trade_no = ?", m.Pid, in.OutTradeNo).First(&exist).Error
	if err == nil {
		if exist.Status == model.OrderPending && exist.Money == cents && exist.Type == in.Type && time.Now().Before(exist.ExpireAt) {
			return &exist, nil
		}
		return nil, ErrDuplicate
	} else if !errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, err
	}

	now := time.Now()
	o := &model.Order{
		TradeNo:    NewTradeNo(),
		Pid:        m.Pid,
		OutTradeNo: in.OutTradeNo,
		Type:       in.Type,
		Method:     in.Method,
		Name:       in.Name,
		Money:      cents,
		NotifyURL:  in.NotifyURL,
		ReturnURL:  in.ReturnURL,
		ClientIP:   in.ClientIP,
		Param:      in.Param,
		Status:     model.OrderPending,
		ExpireAt:   now.Add(time.Duration(s.cfg.Order.ExpireMinutes) * time.Minute),
	}
	err = s.db.Transaction(func(tx *gorm.DB) error {
		real, err := s.allocAmount(tx, o.Type, cents, o.TradeNo, o.ExpireAt)
		if err != nil {
			return err
		}
		qr, err := s.pickQRCode(tx, o.Type, real)
		if err != nil {
			return err
		}
		o.RealMoney, o.QRCodeID, o.QRContent = real, qr.ID, qr.Content
		return tx.Create(o).Error
	})
	if err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "unique") || strings.Contains(err.Error(), "Duplicate") {
			return nil, ErrDuplicate
		}
		return nil, err
	}
	return o, nil
}

// allocAmount 从下单金额起按 0.01 递增/递减，找到一个当前未被占用的实付金额并加锁。
func (s *OrderService) allocAmount(tx *gorm.DB, typ string, cents int64, tradeNo string, expire time.Time) (int64, error) {
	if err := tx.Where("expire_at < ?", time.Now()).Delete(&model.AmountLock{}).Error; err != nil {
		return 0, err
	}
	step := int64(1)
	if s.cfg.Order.AmountOffset == "down" {
		step = -1
	}
	for i := 0; i < s.cfg.Order.MaxOffsetSteps; i++ {
		amt := cents + step*int64(i)
		if amt <= 0 {
			break
		}
		res := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&model.AmountLock{
			Type: typ, RealMoney: amt, TradeNo: tradeNo, ExpireAt: expire,
		})
		if res.Error != nil {
			return 0, res.Error
		}
		if res.RowsAffected == 1 {
			return amt, nil
		}
	}
	return 0, ErrAmountBusy
}

// pickQRCode 优先使用与实付金额一致的固定金额码，否则随机选一个通用码。
func (s *OrderService) pickQRCode(tx *gorm.DB, typ string, amount int64) (*model.QRCode, error) {
	var list []model.QRCode
	if err := tx.Where("type = ? AND status = 1 AND amount = ?", typ, amount).Find(&list).Error; err != nil {
		return nil, err
	}
	if len(list) == 0 {
		if err := tx.Where("type = ? AND status = 1 AND amount = 0", typ).Find(&list).Error; err != nil {
			return nil, err
		}
	}
	if len(list) == 0 {
		return nil, ErrNoQRCode
	}
	n, _ := rand.Int(rand.Reader, big.NewInt(int64(len(list))))
	return &list[n.Int64()], nil
}

// MatchPayment 监控端推送收款后调用：凭 (支付方式, 金额) 找到唯一待支付订单并置为已支付。
func (s *OrderService) MatchPayment(typ string, cents int64, raw string) (*model.Order, error) {
	var o model.Order
	err := s.db.Transaction(func(tx *gorm.DB) error {
		var lock model.AmountLock
		if err := tx.Where("type = ? AND real_money = ?", typ, cents).First(&lock).Error; err != nil {
			return ErrNoMatch
		}
		if err := s.markPaid(tx, lock.TradeNo, []int{model.OrderPending}); err != nil {
			return err
		}
		return tx.Where("trade_no = ?", lock.TradeNo).First(&o).Error
	})
	logEntry := &model.PaymentLog{Type: typ, Money: cents, Raw: raw}
	if err == nil {
		logEntry.Matched, logEntry.TradeNo = true, o.TradeNo
	}
	if e := s.db.Create(logEntry).Error; e != nil {
		log.Printf("记录收款日志失败: %v", e)
	}
	if err != nil {
		return nil, err
	}
	s.firePaid(&o)
	return &o, nil
}

// ManualPaid 后台人工补单（含已过期订单）。
func (s *OrderService) ManualPaid(tradeNo string) (*model.Order, error) {
	var o model.Order
	err := s.db.Transaction(func(tx *gorm.DB) error {
		if err := s.markPaid(tx, tradeNo, []int{model.OrderPending, model.OrderClosed}); err != nil {
			return err
		}
		return tx.Where("trade_no = ?", tradeNo).First(&o).Error
	})
	if err != nil {
		return nil, err
	}
	s.firePaid(&o)
	return &o, nil
}

func (s *OrderService) markPaid(tx *gorm.DB, tradeNo string, from []int) error {
	now := time.Now()
	res := tx.Model(&model.Order{}).Where("trade_no = ? AND status IN ?", tradeNo, from).Updates(map[string]any{
		"status": model.OrderPaid, "paid_at": now,
		"notify_status": model.NotifyPending, "notify_count": 0, "next_notify_at": now,
	})
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return ErrOrderStatus
	}
	return tx.Where("trade_no = ?", tradeNo).Delete(&model.AmountLock{}).Error
}

func (s *OrderService) firePaid(o *model.Order) {
	log.Printf("订单支付成功 trade_no=%s out_trade_no=%s money=%s", o.TradeNo, o.OutTradeNo, FormatMoney(o.RealMoney))
	if s.OnPaid != nil {
		s.OnPaid(o)
	}
}

// Renotify 重新触发异步通知。
func (s *OrderService) Renotify(tradeNo string) error {
	res := s.db.Model(&model.Order{}).Where("trade_no = ? AND status = ?", tradeNo, model.OrderPaid).
		Updates(map[string]any{"notify_status": model.NotifyPending, "notify_count": 0, "next_notify_at": time.Now()})
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return ErrOrderStatus
	}
	return nil
}

// RunExpirer 定期关闭超时订单并释放金额锁。
func (s *OrderService) RunExpirer(ctx context.Context) {
	t := time.NewTicker(10 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			now := time.Now()
			s.db.Model(&model.Order{}).Where("status = ? AND expire_at < ?", model.OrderPending, now).
				Update("status", model.OrderClosed)
			s.db.Where("expire_at < ?", now).Delete(&model.AmountLock{})
		}
	}
}

func (s *OrderService) Get(tradeNo string) (*model.Order, error) {
	var o model.Order
	if err := s.db.Where("trade_no = ?", tradeNo).First(&o).Error; err != nil {
		return nil, err
	}
	return &o, nil
}

func (s *OrderService) GetByOut(pid, outTradeNo string) (*model.Order, error) {
	var o model.Order
	if err := s.db.Where("pid = ? AND out_trade_no = ?", pid, outTradeNo).First(&o).Error; err != nil {
		return nil, err
	}
	return &o, nil
}
