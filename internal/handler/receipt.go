// internal/handler/receipt.go
package handler

import (
	"fmt"
	"html/template"
	"log/slog"
	"net/http"
	"path/filepath"
	"strings"
	"time"

	"tallymind/internal/config"
	"tallymind/internal/crypto"
	"tallymind/internal/service"

	"github.com/gin-gonic/gin"
)

type ReceiptHandler struct {
	cfg            *config.Config
	accountService *service.AccountingService
}

func NewReceiptHandler(cfg *config.Config, accountService *service.AccountingService) *ReceiptHandler {
	return &ReceiptHandler{
		cfg:            cfg,
		accountService: accountService,
	}
}

// RegisterRoutes 注册小票页面路由
func (h *ReceiptHandler) RegisterRoutes(r gin.IRouter) {
	r.GET("/receipt/:id", h.RenderReceipt)
}

// RenderReceipt 渲染移动端 HTML 小票页面
func (h *ReceiptHandler) RenderReceipt(c *gin.Context) {
	id := c.Param("id")
	token := c.Query("token")

	// 1. 直接向 service 查询小票数据 (内部已自动完成安全验签与 2 小时时效判定)
	data, ok := h.accountService.GetReceipt(id, token)
	if !ok {
		c.String(http.StatusForbidden, "403 Forbidden: 签名无效")
		return
	}

	// 计算动态看板跳转链接 (proxy 带签名 Token / direct 私网直链 / off 留空隐藏)
	panelPath := ""
	switch h.cfg.App.EffectivePanelMode() {
	case "proxy":
		ssoToken := crypto.GenerateSignedToken(
			h.cfg.App.ReceiptSignSecret,
			"panel_sso",
			2*time.Hour,
			crypto.DefaultTokenSignLen,
		)
		cleanPath := "/" + strings.Trim(h.cfg.App.PanelPath, "/")
		panelPath = fmt.Sprintf("%s/?token=%s", cleanPath, ssoToken)
		slog.Debug("🧾 [Receipt] 动态渲染小票大盘代理链接", "panel_path", panelPath)
	case "direct":
		panelPath = strings.TrimSpace(h.cfg.App.PanelURL)
		slog.Debug("🧾 [Receipt] 动态渲染小票大盘直连链接", "panel_path", panelPath)
	}

	// 生成 H5 周期报表安全链接
	reportToken := crypto.GenerateSignedToken(
		h.cfg.App.ReceiptSignSecret,
		"report_view",
		2*time.Hour,
		crypto.DefaultTokenSignLen,
	)
	reportPath := fmt.Sprintf("/report?period=weekly&token=%s", reportToken)
	slog.Debug("🧾 [Receipt] 动态渲染小票报表安全链接", "report_path", reportPath)

	// 2. 动态拼接模板路径
	tmplPath := filepath.Join(h.cfg.App.TemplateDir, h.cfg.App.ReceiptTemplate)
	tmpl, err := template.ParseFiles(tmplPath)
	if err != nil {
		c.String(http.StatusInternalServerError, "小票模板加载失败: %v", err)
		return
	}

	// 3. 输出 HTML 响应
	c.Header("Content-Type", "text/html; charset=utf-8")
	c.Header("Referrer-Policy", "no-referrer")
	c.Header("Cache-Control", "no-store")
	c.Header("X-Content-Type-Options", "nosniff")
	c.Header("X-Frame-Options", "SAMEORIGIN")
	_ = tmpl.Execute(c.Writer, ReceiptPageData{
		Receipt:    data,
		NowTime:    time.Now().Format("2006-01-02 15:04:05"),
		PanelPath:  panelPath,
		ReportPath: reportPath,
	})

}
