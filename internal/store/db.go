package store

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/glebarez/sqlite"
	"gorm.io/driver/mysql"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"mpay/internal/config"
	"mpay/internal/model"
)

func Open(cfg *config.Config) (*gorm.DB, error) {
	gcfg := &gorm.Config{Logger: logger.Default.LogMode(logger.Warn)}
	var (
		db  *gorm.DB
		err error
	)
	switch cfg.Database.Driver {
	case "sqlite":
		dsn := cfg.Database.DSN
		if dir := filepath.Dir(strings.SplitN(dsn, "?", 2)[0]); dir != "." {
			_ = os.MkdirAll(dir, 0o755)
		}
		if !strings.Contains(dsn, "?") {
			dsn += "?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)"
		}
		db, err = gorm.Open(sqlite.Open(dsn), gcfg)
		if err == nil {
			sqlDB, _ := db.DB()
			sqlDB.SetMaxOpenConns(1) // SQLite 单写，串行化事务，避免 database is locked
		}
	case "mysql":
		db, err = gorm.Open(mysql.Open(cfg.Database.DSN), gcfg)
	default:
		return nil, fmt.Errorf("不支持的数据库驱动: %s", cfg.Database.Driver)
	}
	if err != nil {
		return nil, err
	}
	err = db.AutoMigrate(&model.Merchant{}, &model.QRCode{}, &model.Order{},
		&model.AmountLock{}, &model.PaymentLog{}, &model.Setting{})
	return db, err
}
