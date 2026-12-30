package service

import (
	"crypto/md5"
	"crypto/subtle"
	"encoding/hex"
	"strconv"
	"sync"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"mpay/internal/model"
)

const settingLastHeart = "monitor_last_heart"

// Monitor 维护监控端（安卓 APP）在线状态与推送防重放。
type Monitor struct {
	db      *gorm.DB
	key     string
	offline time.Duration

	mu     sync.Mutex
	last   time.Time
	nonces map[string]time.Time
}

func NewMonitor(db *gorm.DB, key string, offlineSeconds int) *Monitor {
	m := &Monitor{db: db, key: key, offline: time.Duration(offlineSeconds) * time.Second, nonces: map[string]time.Time{}}
	var s model.Setting
	if db.Where("`key` = ?", settingLastHeart).First(&s).Error == nil {
		if ts, err := strconv.ParseInt(s.Value, 10, 64); err == nil {
			m.last = time.Unix(ts, 0)
		}
	}
	return m
}

// CheckSign 校验 md5(拼接内容 + key)。
func (m *Monitor) CheckSign(content, sign string) bool {
	h := md5.Sum([]byte(content + m.key))
	return subtle.ConstantTimeCompare([]byte(hex.EncodeToString(h[:])), []byte(sign)) == 1
}

// CheckTime 校验客户端时间戳（兼容秒/毫秒），允许 ±5 分钟误差。
func (m *Monitor) CheckTime(t string) bool {
	v, err := strconv.ParseInt(t, 10, 64)
	if err != nil {
		return false
	}
	if v > 1e12 {
		v /= 1000
	}
	d := time.Now().Unix() - v
	return d <= 300 && d >= -300
}

// UseNonce 同一签名 10 分钟内只能使用一次，防止抓包重放伪造到账。
func (m *Monitor) UseNonce(sign string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now()
	for k, t := range m.nonces {
		if now.Sub(t) > 10*time.Minute {
			delete(m.nonces, k)
		}
	}
	if _, ok := m.nonces[sign]; ok {
		return false
	}
	m.nonces[sign] = now
	return true
}

func (m *Monitor) Heart() {
	now := time.Now()
	m.mu.Lock()
	m.last = now
	m.mu.Unlock()
	m.db.Clauses(clause.OnConflict{UpdateAll: true}).Create(&model.Setting{
		Key: settingLastHeart, Value: strconv.FormatInt(now.Unix(), 10),
	})
}

func (m *Monitor) LastHeart() time.Time {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.last
}

func (m *Monitor) Online() bool {
	return time.Since(m.LastHeart()) < m.offline
}
