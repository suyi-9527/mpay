package main

import (
	"context"
	"errors"
	"flag"
	"log"
	"net/http"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/gin-gonic/gin"

	"mpay/internal/config"
	"mpay/internal/handler"
	"mpay/internal/model"
	"mpay/internal/router"
	"mpay/internal/service"
	"mpay/internal/store"
)

func main() {
	cfgPath := flag.String("config", "config.yaml", "配置文件路径")
	flag.Parse()

	gin.SetMode(gin.ReleaseMode)

	cfg, err := config.Load(*cfgPath)
	if err != nil {
		log.Fatalf("加载配置失败 (%s): %v", *cfgPath, err)
	}

	db, err := store.Open(cfg)
	if err != nil {
		log.Fatalf("打开数据库失败: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		log.Fatalf("获取数据库连接失败: %v", err)
	}
	defer func() {
		if err := sqlDB.Close(); err != nil {
			log.Printf("关闭数据库连接失败: %v", err)
		}
	}()

	signer, err := service.LoadOrCreateSigner(cfg.PlatformKeyFile)
	if err != nil {
		log.Fatalf("加载平台密钥失败: %v", err)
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
	engine := router.New(h)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		notifier.Run(ctx)
	}()
	go func() {
		defer wg.Done()
		orders.RunExpirer(ctx)
	}()

	srv := &http.Server{
		Addr:              cfg.Server.Addr,
		Handler:           engine,
		ReadHeaderTimeout: 10 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		log.Printf("mpay 已启动，监听地址 %s (管理后台: /admin)", cfg.Server.Addr)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
	}()

	select {
	case <-ctx.Done():
		log.Println("收到退出信号，正在优雅关闭服务...")
	case err := <-errCh:
		log.Printf("HTTP 服务异常退出: %v", err)
		stop()
	}

	shutCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutCtx); err != nil {
		log.Printf("HTTP 服务关闭超时或出错: %v", err)
	}

	stop()
	wg.Wait()
	log.Println("mpay 已安全退出")
}
