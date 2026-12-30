package router

import (
	"net/http"

	"github.com/gin-gonic/gin"

	"mpay/internal/handler"
	"mpay/internal/web"
)

// New 创建并配置 mpay HTTP 路由引擎。
func New(h *handler.Handler) *gin.Engine {
	r := gin.New()
	r.Use(gin.Logger(), gin.Recovery())
	r.SetHTMLTemplate(web.MustTemplates())

	r.GET("/healthz", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"code": 0, "status": "ok"})
	})
	r.GET("/", func(c *gin.Context) {
		c.Redirect(http.StatusFound, "/admin")
	})

	// 兼容彩虹易支付 V2（RSA）接口
	api := r.Group("/api/pay")
	{
		api.POST("/create", h.Create)
		api.GET("/submit", h.Submit)
		api.POST("/submit", h.Submit)
		api.GET("/query", h.Query)
		api.POST("/query", h.Query)
		api.POST("/refund", h.Refund)
	}

	// 收银台
	r.GET("/pay/:trade_no", h.Cashier)
	r.GET("/pay/:trade_no/qrcode.png", h.QRCodeImage)
	r.GET("/pay/:trade_no/status", h.PayStatus)

	// 收款监控端（兼容开源 V免签 vmqApk）
	r.GET("/appHeart", h.AppHeart)
	r.POST("/appHeart", h.AppHeart)
	r.GET("/appPush", h.AppPush)
	r.POST("/appPush", h.AppPush)

	// 管理后台
	r.GET("/admin", h.AdminPage)
	adm := r.Group("/admin/api", h.AdminAuth)
	{
		adm.GET("/overview", h.Overview)
		adm.GET("/monitor_qrcode.png", h.MonitorQRCode)

		adm.POST("/merchants", h.CreateMerchant)
		adm.GET("/merchants", h.ListMerchants)
		adm.PATCH("/merchants/:pid", h.UpdateMerchant)

		adm.POST("/qrcodes", h.CreateQRCode)
		adm.GET("/qrcodes", h.ListQRCodes)
		adm.PATCH("/qrcodes/:id", h.UpdateQRCode)
		adm.DELETE("/qrcodes/:id", h.DeleteQRCode)

		adm.GET("/orders", h.ListOrders)
		adm.POST("/orders/:trade_no/paid", h.MarkPaid)
		adm.POST("/orders/:trade_no/renotify", h.Renotify)

		adm.GET("/payments", h.ListPayments)
	}

	return r
}
