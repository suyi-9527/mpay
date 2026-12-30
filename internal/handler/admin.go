package handler

import (
	"crypto/subtle"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	qrcode "github.com/skip2/go-qrcode"
	"gorm.io/gorm"

	"mpay/internal/model"
	"mpay/internal/service"
	"mpay/pkg/epay"
)

// AdminAuth Authorization: Bearer <admin_token>
func (h *Handler) AdminAuth(c *gin.Context) {
	tok := strings.TrimPrefix(c.GetHeader("Authorization"), "Bearer ")
	if subtle.ConstantTimeCompare([]byte(tok), []byte(h.Cfg.AdminToken)) != 1 {
		c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"code": -1, "msg": "未授权"})
		return
	}
	c.Next()
}

func ok(c *gin.Context, data any) { c.JSON(http.StatusOK, gin.H{"code": 0, "data": data}) }

// AdminPage GET /admin 可视化管理后台页面
func (h *Handler) AdminPage(c *gin.Context) {
	c.HTML(http.StatusOK, "admin.html", gin.H{})
}

func (h *Handler) monitorConfig(c *gin.Context) string {
	base := h.baseURL(c)
	host := base
	if u, err := url.Parse(base); err == nil && u.Host != "" {
		host = u.Host
	}
	return host + "/" + h.Cfg.Monitor.Key
}

// Overview GET /admin/api/overview 平台公钥、监控状态、监控端配置
func (h *Handler) Overview(c *gin.Context) {
	base := h.baseURL(c)
	last := h.Monitor.LastHeart()
	var lastStr string
	if !last.IsZero() {
		lastStr = last.Format("2006-01-02 15:04:05")
	}
	ok(c, gin.H{
		"api_url":             base + "/",
		"platform_public_key": h.Signer.PublicKeyBase64(),
		"monitor_online":      h.Monitor.Online(),
		"monitor_last_heart":  lastStr,
		"monitor_config":      h.monitorConfig(c), // V免签 APP 扫码配置内容
	})
}

// MonitorQRCode GET /admin/api/monitor_qrcode.png 监控端扫码配置二维码
func (h *Handler) MonitorQRCode(c *gin.Context) {
	png, err := qrcode.Encode(h.monitorConfig(c), qrcode.Medium, 280)
	if err != nil {
		c.Status(http.StatusInternalServerError)
		return
	}
	c.Header("Cache-Control", "no-store")
	c.Data(http.StatusOK, "image/png", png)
}

// CreateMerchant POST /admin/api/merchants {"name":"","public_key":"可选"}
func (h *Handler) CreateMerchant(c *gin.Context) {
	var req struct {
		Name      string `json:"name"`
		PublicKey string `json:"public_key"`
	}
	if err := c.ShouldBindJSON(&req); err != nil || req.Name == "" {
		fail(c, "name 不能为空")
		return
	}
	var privOut string
	if req.PublicKey == "" {
		priv, pub, err := epay.GenerateKeyPair()
		if err != nil {
			fail(c, err.Error())
			return
		}
		req.PublicKey, privOut = pub, priv
	} else if _, err := epay.ParsePublicKey(req.PublicKey); err != nil {
		fail(c, "商户公钥格式错误")
		return
	}
	m := &model.Merchant{Name: req.Name, PublicKey: req.PublicKey, Status: 1}
	err := h.DB.Transaction(func(tx *gorm.DB) error {
		m.Pid = "tmp" + strconv.FormatInt(time.Now().UnixNano(), 36)
		if err := tx.Create(m).Error; err != nil {
			return err
		}
		m.Pid = strconv.Itoa(1000 + int(m.ID))
		return tx.Model(m).Update("pid", m.Pid).Error
	})
	if err != nil {
		fail(c, err.Error())
		return
	}
	ok(c, gin.H{
		"merchant":             m,
		"merchant_private_key": privOut, // 仅返回一次，平台不保存
		"platform_public_key":  h.Signer.PublicKeyBase64(),
		"api_url":              h.baseURL(c) + "/",
	})
}

func (h *Handler) ListMerchants(c *gin.Context) {
	var list []model.Merchant
	h.DB.Order("id desc").Find(&list)
	ok(c, list)
}

// UpdateMerchant PATCH /admin/api/merchants/:pid {"status":0|1}
func (h *Handler) UpdateMerchant(c *gin.Context) {
	var req struct {
		Status *int `json:"status"`
	}
	if err := c.ShouldBindJSON(&req); err != nil || req.Status == nil {
		fail(c, "参数错误")
		return
	}
	h.DB.Model(&model.Merchant{}).Where("pid = ?", c.Param("pid")).Update("status", *req.Status)
	ok(c, nil)
}

// CreateQRCode POST /admin/api/qrcodes {"type":"wxpay","amount":"0","content":"wxp://...","remark":""}
func (h *Handler) CreateQRCode(c *gin.Context) {
	var req struct {
		Type    string `json:"type"`
		Amount  string `json:"amount"`
		Content string `json:"content"`
		Remark  string `json:"remark"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		fail(c, "参数错误")
		return
	}
	if req.Type != model.TypeAlipay && req.Type != model.TypeWxpay {
		fail(c, "type 仅支持 alipay / wxpay")
		return
	}
	if strings.TrimSpace(req.Content) == "" {
		fail(c, "content 为收款码解析出的链接，不能为空")
		return
	}
	var cents int64
	if req.Amount != "" {
		var err error
		if cents, err = service.ParseMoney(req.Amount); err != nil {
			fail(c, err.Error())
			return
		}
	}
	q := &model.QRCode{Type: req.Type, Amount: cents, Content: strings.TrimSpace(req.Content), Remark: req.Remark, Status: 1}
	if err := h.DB.Create(q).Error; err != nil {
		fail(c, err.Error())
		return
	}
	ok(c, q)
}

func (h *Handler) ListQRCodes(c *gin.Context) {
	var list []model.QRCode
	h.DB.Order("id desc").Find(&list)
	ok(c, list)
}

// UpdateQRCode PATCH /admin/api/qrcodes/:id {"status":0|1}
func (h *Handler) UpdateQRCode(c *gin.Context) {
	var req struct {
		Status *int `json:"status"`
	}
	if err := c.ShouldBindJSON(&req); err != nil || req.Status == nil || (*req.Status != 0 && *req.Status != 1) {
		fail(c, "status 仅支持 0 或 1")
		return
	}
	if err := h.DB.Model(&model.QRCode{}).Where("id = ?", c.Param("id")).Update("status", *req.Status).Error; err != nil {
		fail(c, err.Error())
		return
	}
	ok(c, nil)
}

func (h *Handler) DeleteQRCode(c *gin.Context) {
	h.DB.Delete(&model.QRCode{}, c.Param("id"))
	ok(c, nil)
}

// ListOrders GET /admin/api/orders?status=&pid=&page=&size=
func (h *Handler) ListOrders(c *gin.Context) {
	page, _ := strconv.Atoi(c.DefaultQuery("page", "1"))
	size, _ := strconv.Atoi(c.DefaultQuery("size", "20"))
	if page < 1 {
		page = 1
	}
	if size < 1 || size > 100 {
		size = 20
	}
	q := h.DB.Model(&model.Order{})
	if s := c.Query("status"); s != "" {
		q = q.Where("status = ?", s)
	}
	if p := c.Query("pid"); p != "" {
		q = q.Where("pid = ?", p)
	}
	var total int64
	q.Count(&total)
	var list []model.Order
	q.Order("id desc").Offset((page - 1) * size).Limit(size).Find(&list)
	ok(c, gin.H{"total": total, "list": list})
}

// MarkPaid POST /admin/api/orders/:trade_no/paid 人工补单
func (h *Handler) MarkPaid(c *gin.Context) {
	o, err := h.Orders.ManualPaid(c.Param("trade_no"))
	if err != nil {
		fail(c, err.Error())
		return
	}
	ok(c, o)
}

// Renotify POST /admin/api/orders/:trade_no/renotify
func (h *Handler) Renotify(c *gin.Context) {
	if err := h.Orders.Renotify(c.Param("trade_no")); err != nil {
		fail(c, err.Error())
		return
	}
	h.Notify.Kick()
	ok(c, nil)
}

// ListPayments GET /admin/api/payments?matched=0 监控端收款记录
func (h *Handler) ListPayments(c *gin.Context) {
	q := h.DB.Model(&model.PaymentLog{})
	if m := c.Query("matched"); m != "" {
		q = q.Where("matched = ?", m == "1")
	}
	var list []model.PaymentLog
	q.Order("id desc").Limit(100).Find(&list)
	ok(c, list)
}
