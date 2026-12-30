package config

import (
	"errors"
	"os"
	"strings"

	"gopkg.in/yaml.v3"
)

type Config struct {
	Server struct {
		Addr    string `yaml:"addr"`
		BaseURL string `yaml:"base_url"` // 对外访问地址，如 https://pay.example.com；留空则按请求 Host 推断
	} `yaml:"server"`
	Database struct {
		Driver string `yaml:"driver"` // sqlite | mysql
		DSN    string `yaml:"dsn"`
	} `yaml:"database"`
	AdminToken      string `yaml:"admin_token"`
	PlatformKeyFile string `yaml:"platform_key_file"`
	Monitor         struct {
		Key               string `yaml:"key"`                 // 监控 APP 通讯密钥
		OfflineSeconds    int    `yaml:"offline_seconds"`     // 超过该时间无心跳视为离线
		RejectWhenOffline bool   `yaml:"reject_when_offline"` // 监控离线时拒绝下单
	} `yaml:"monitor"`
	Order struct {
		ExpireMinutes  int    `yaml:"expire_minutes"`
		AmountOffset   string `yaml:"amount_offset"`    // up: 金额递增 0.01；down: 递减 0.01
		MaxOffsetSteps int    `yaml:"max_offset_steps"` // 同金额最多并发订单数
	} `yaml:"order"`
}

func Load(path string) (*Config, error) {
	c := &Config{}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if err := yaml.Unmarshal(b, c); err != nil {
		return nil, err
	}
	c.applyDefaults()
	return c, c.validate()
}

func (c *Config) applyDefaults() {
	if c.Server.Addr == "" {
		c.Server.Addr = ":8080"
	}
	c.Server.BaseURL = strings.TrimRight(c.Server.BaseURL, "/")
	if c.Database.Driver == "" {
		c.Database.Driver = "sqlite"
	}
	if c.Database.DSN == "" {
		c.Database.DSN = "data/mpay.db"
	}
	if c.PlatformKeyFile == "" {
		c.PlatformKeyFile = "data/platform_private.pem"
	}
	if c.Monitor.OfflineSeconds <= 0 {
		c.Monitor.OfflineSeconds = 180
	}
	if c.Order.ExpireMinutes <= 0 {
		c.Order.ExpireMinutes = 5
	}
	if c.Order.AmountOffset != "down" {
		c.Order.AmountOffset = "up"
	}
	if c.Order.MaxOffsetSteps <= 0 {
		c.Order.MaxOffsetSteps = 50
	}
}

func (c *Config) validate() error {
	if len(c.AdminToken) < 16 {
		return errors.New("admin_token 至少 16 位")
	}
	if len(c.Monitor.Key) < 8 {
		return errors.New("monitor.key 至少 8 位")
	}
	return nil
}
