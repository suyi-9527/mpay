package service

import (
	"context"
	"io"
	"log"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"gorm.io/gorm"

	"mpay/internal/model"
)

// 第 N 次失败后的重试间隔；全部用完仍失败则标记为通知失败。
var notifyBackoff = []time.Duration{
	15 * time.Second, 15 * time.Second, 30 * time.Second, 3 * time.Minute, 10 * time.Minute,
	20 * time.Minute, 30 * time.Minute, 1 * time.Hour, 2 * time.Hour,
}

// Notifier 异步通知商户 notify_url（GET，商户返回 success 视为成功）。
type Notifier struct {
	db     *gorm.DB
	signer *Signer
	client *http.Client
	kick   chan struct{}
}

func NewNotifier(db *gorm.DB, signer *Signer) *Notifier {
	return &Notifier{
		db: db, signer: signer,
		client: &http.Client{Timeout: 10 * time.Second},
		kick:   make(chan struct{}, 1),
	}
}

// Kick 立即触发一轮通知。
func (n *Notifier) Kick() {
	select {
	case n.kick <- struct{}{}:
	default:
	}
}

func (n *Notifier) Run(ctx context.Context) {
	t := time.NewTicker(5 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-n.kick:
		}
		n.batch(ctx)
	}
}

func (n *Notifier) batch(ctx context.Context) {
	var orders []model.Order
	n.db.Where("status = ? AND notify_status = ? AND next_notify_at <= ?",
		model.OrderPaid, model.NotifyPending, time.Now()).Limit(100).Find(&orders)
	sem := make(chan struct{}, 10)
	var wg sync.WaitGroup
	for i := range orders {
		wg.Add(1)
		sem <- struct{}{}
		go func(o *model.Order) {
			defer func() { <-sem; wg.Done() }()
			n.send(ctx, o)
		}(&orders[i])
	}
	wg.Wait()
}

func (n *Notifier) send(ctx context.Context, o *model.Order) {
	ok, msg := n.post(ctx, o)
	upd := map[string]any{"notify_count": o.NotifyCount + 1}
	if ok {
		upd["notify_status"] = model.NotifySuccess
	} else if o.NotifyCount >= len(notifyBackoff) {
		upd["notify_status"] = model.NotifyFailed
	} else {
		next := time.Now().Add(notifyBackoff[o.NotifyCount])
		upd["next_notify_at"] = next
	}
	n.db.Model(&model.Order{}).Where("id = ?", o.ID).Updates(upd)
	if !ok {
		log.Printf("通知失败 trade_no=%s 第%d次: %s", o.TradeNo, o.NotifyCount+1, msg)
	}
}

func (n *Notifier) post(ctx context.Context, o *model.Order) (bool, string) {
	u, err := url.Parse(o.NotifyURL)
	if err != nil {
		return false, err.Error()
	}
	q := u.Query()
	for k, v := range n.signer.OrderParams(o) {
		q.Set(k, v)
	}
	u.RawQuery = q.Encode()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	req.Header.Set("User-Agent", "mpay-notify/1.0")
	resp, err := n.client.Do(req)
	if err != nil {
		return false, err.Error()
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
	text := strings.TrimSpace(string(body))
	if strings.EqualFold(text, "success") {
		return true, ""
	}
	if len(text) > 100 {
		text = text[:100]
	}
	return false, resp.Status + " " + text
}
