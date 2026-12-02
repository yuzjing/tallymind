// internal/handler/report.go
package handler

import (
	"fmt"
	"html/template"
	"net/http"
	"path/filepath"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"log/slog"
	"tallymind/internal/config"
	"tallymind/internal/crypto"
	"tallymind/internal/service"
)

const ReportSessionCookieName = "tallymind_report_session"

type ReportHandler struct {
	cfg            *config.Config
	accountService *service.AccountingService
}

func NewReportHandler(cfg *config.Config, accountService *service.AccountingService) *ReportHandler {
	return &ReportHandler{
		cfg:            cfg,
		accountService: accountService,
	}
}

func (h *ReportHandler) RegisterRoutes(r gin.IRouter) {
	r.GET("/report", h.RenderReport)
}

// RenderReport 响应用户的实时请求 (从 URL 动态提取 period: weekly | monthly | quarterly | yearly)
func (h *ReportHandler) RenderReport(c *gin.Context) {
	token := c.Query("token")
	period := c.DefaultQuery("period", "weekly")
	dateStr := c.Query("date")

	startDate := c.Query("start")
	endDate := c.Query("end")

	// 解析基准时间，未传则默认取当前时间
	targetTime := time.Now()
	if dateStr != "" {
		if t, err := time.Parse("2006-01-02", dateStr); err == nil {
			targetTime = t
		}
	}

	cookie, cookieErr := c.Cookie(ReportSessionCookieName)

	authorized := false

	// -------------------------------------------------------------
	// 通行证 A: URL 携带合法 Token
	// -------------------------------------------------------------
	if token != "" && crypto.VerifySignedToken(h.cfg.App.ReceiptSignSecret, "report_view", token) {
		authorized = true
		// 顺手下发 2 小时临时 Session Cookie (全站有效)
		sessionToken := crypto.GenerateSignedToken(
			h.cfg.App.ReceiptSignSecret,
			"report_session",
			2*time.Hour,
			crypto.DefaultTokenSignLen,
		)
		isHTTPS := c.Request.TLS != nil || strings.EqualFold(c.GetHeader("X-Forwarded-Proto"), "https")
		c.SetSameSite(http.SameSiteLaxMode)
		c.SetCookie(ReportSessionCookieName, sessionToken, 7200, "/", "", isHTTPS, true)
	}

	// -------------------------------------------------------------
	// 通行证 B: 浏览器已持有合法 Session Cookie
	// -------------------------------------------------------------
	if !authorized && cookieErr == nil && crypto.VerifySignedToken(h.cfg.App.ReceiptSignSecret, "report_session", cookie) {
		authorized = true
	}

	// -------------------------------------------------------------
	// 拦截未授权访问
	// -------------------------------------------------------------
	if !authorized {
		c.String(http.StatusForbidden, "403 Forbidden")
		return
	}

	//  实时按需调用计算引擎
	reportData, err := h.accountService.GetPeriodicReport(c.Request.Context(), period, targetTime, startDate, endDate)
	if err != nil {
		slog.ErrorContext(c.Request.Context(), "计算报表失败", "err", err)
		c.String(http.StatusInternalServerError, "实时计算报表失败: %v", err)
		return
	}

	reportData.Token = token
	// ⭐️ 5. 按 panel_mode 动态生成大盘直达链接 (proxy 带签名 Token / direct 原样直链)
	switch h.cfg.App.EffectivePanelMode() {
	case "proxy":
		ssoToken := crypto.GenerateSignedToken(
			h.cfg.App.ReceiptSignSecret,
			"panel_sso",
			2*time.Hour,
			crypto.DefaultTokenSignLen,
		)
		cleanPath := "/" + strings.Trim(h.cfg.App.PanelPath, "/")
		reportData.PanelPath = fmt.Sprintf("%s/?token=%s", cleanPath, ssoToken)
	case "direct":
		reportData.PanelPath = strings.TrimSpace(h.cfg.App.PanelURL)
	}

	// 即时渲染 templates/web/periodic_report.html
	tmplPath := filepath.Join(h.cfg.App.TemplateDir, h.cfg.App.ReportTemplate)
	tmpl, err := template.New("periodic_report.html").Funcs(template.FuncMap{
		"add": func(a, b int) int { return a + b },
		"min": func(a, b int) int {
			if a < b {
				return a
			}
			return b
		},
		"neg": func(val float64) float64 {
			return -val
		},
	}).ParseFiles(tmplPath)
	if err != nil {
		slog.ErrorContext(c.Request.Context(), "加载报表模板失败", "path", tmplPath, "err", err)
		c.String(http.StatusInternalServerError, "模板解析失败: %v", err)
		return
	}

	c.Header("Content-Type", "text/html; charset=utf-8")
	c.Header("Referrer-Policy", "no-referrer")
	c.Header("Cache-Control", "no-store")
	c.Header("X-Content-Type-Options", "nosniff")
	c.Header("X-Frame-Options", "SAMEORIGIN")
	if err := tmpl.Execute(c.Writer, reportData); err != nil {
		slog.ErrorContext(c.Request.Context(), "执行模板渲染失败", "err", err)
	}
}
