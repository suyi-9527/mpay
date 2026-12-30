package model

import "time"

const (
	OrderPending = 0 // 待支付
	OrderPaid    = 1 // 已支付
	OrderClosed  = 2 // 已过期/关闭

	NotifyPending = 0
	NotifySuccess = 1
	NotifyFailed  = 2

	TypeAlipay = "alipay"
	TypeWxpay  = "wxpay"
)

// Merchant 商户（接入方），使用 RSA 公钥验证其请求。
type Merchant struct {
	ID        uint      `gorm:"primaryKey" json:"id"`
	Pid       string    `gorm:"size:32;uniqueIndex" json:"pid"`
	Name      string    `gorm:"size:64" json:"name"`
	PublicKey string    `gorm:"type:text" json:"public_key"`
	Status    int       `json:"status"` // 1 启用 0 禁用
	CreatedAt time.Time `json:"created_at"`
}

// QRCode 个人收款码。Amount=0 表示通用码（用户手动输入金额），>0 表示固定金额码。
type QRCode struct {
	ID        uint      `gorm:"primaryKey" json:"id"`
	Type      string    `gorm:"size:16;index" json:"type"`
	Amount    int64     `gorm:"index" json:"amount"` // 分
	Content   string    `gorm:"type:text" json:"content"`
	Remark    string    `gorm:"size:64" json:"remark"`
	Status    int       `json:"status"`
	CreatedAt time.Time `json:"created_at"`
}

type Order struct {
	ID           uint       `gorm:"primaryKey" json:"id"`
	TradeNo      string     `gorm:"size:32;uniqueIndex" json:"trade_no"`
	Pid          string     `gorm:"size:32;uniqueIndex:idx_pid_out" json:"pid"`
	OutTradeNo   string     `gorm:"size:64;uniqueIndex:idx_pid_out" json:"out_trade_no"`
	Type         string     `gorm:"size:16" json:"type"`
	Method       string     `gorm:"size:16" json:"method"`
	Name         string     `gorm:"size:128" json:"name"`
	Money        int64      `json:"money"`      // 商户下单金额（分）
	RealMoney    int64      `json:"real_money"` // 用户实际需支付金额（分），用于匹配
	QRCodeID     uint       `json:"qrcode_id"`
	QRContent    string     `gorm:"type:text" json:"-"`
	NotifyURL    string     `gorm:"size:512" json:"notify_url"`
	ReturnURL    string     `gorm:"size:512" json:"return_url"`
	ClientIP     string     `gorm:"size:64" json:"client_ip"`
	Param        string     `gorm:"size:512" json:"param"`
	Status       int        `gorm:"index" json:"status"`
	NotifyStatus int        `gorm:"index" json:"notify_status"`
	NotifyCount  int        `json:"notify_count"`
	NextNotifyAt *time.Time `json:"next_notify_at"`
	ExpireAt     time.Time  `gorm:"index" json:"expire_at"`
	PaidAt       *time.Time `json:"paid_at"`
	CreatedAt    time.Time  `json:"created_at"`
	UpdatedAt    time.Time  `json:"updated_at"`
}

// AmountLock 保证同一支付方式下，待支付订单的实付金额唯一，监控推送凭 (type, 金额) 定位订单。
type AmountLock struct {
	Type      string    `gorm:"primaryKey;size:16"`
	RealMoney int64     `gorm:"primaryKey;autoIncrement:false"`
	TradeNo   string    `gorm:"size:32"`
	ExpireAt  time.Time `gorm:"index"`
}

// PaymentLog 监控端推送的每一笔收款，未匹配的可在后台人工补单。
type PaymentLog struct {
	ID        uint      `gorm:"primaryKey" json:"id"`
	Type      string    `gorm:"size:16" json:"type"`
	Money     int64     `json:"money"`
	TradeNo   string    `gorm:"size:32" json:"trade_no"`
	Matched   bool      `json:"matched"`
	Raw       string    `gorm:"size:512" json:"raw"`
	CreatedAt time.Time `json:"created_at"`
}

type Setting struct {
	Key   string `gorm:"primaryKey;size:64"`
	Value string `gorm:"type:text"`
}
