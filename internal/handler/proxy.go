// internal/handler/proxy.go
package handler

import (
	"log/slog"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"time"

	"tallymind/internal/crypto"

	"github.com/gin-gonic/gin"
)

const SessionCookieName = "tallymind_session"

// RegisterPanelProxy 注册通用的带安全 SSO 票据核验与会话控制的反向代理网关
func RegisterPanelProxy(r gin.IRouter, mountPath, targetURL, signSecret string) error {
	mountPath = strings.TrimSpace(mountPath)
	targetURL = strings.TrimSpace(targetURL)

	if mountPath == "" || targetURL == "" {
		return nil
	}

	target, err := url.Parse(targetURL)
	if err != nil {
		return err
	}

	cleanMountPath := "/" + strings.Trim(mountPath, "/")
	proxy := &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(target)
			pr.SetXForwarded()
			// 剥离 token，避免透传给 Fava 日志
			if q := pr.Out.URL.Query(); q.Has("token") {
				q.Del("token")
				pr.Out.URL.RawQuery = q.Encode()
			}
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			slog.Error("❌ [Proxy] 转发 Fava 看板失败", "path", r.URL.Path, "err", err)
			http.Error(w, "财务大盘服务暂不可用，请确认看板容器已启动", http.StatusBadGateway)
		},
	}

	unifiedHandler := func(c *gin.Context) {
		reqPath := c.Request.URL.Path
		token := c.Query("token")
		cookie, cookieErr := c.Cookie(SessionCookieName)

		slog.Debug("🔍 [Proxy] 收到看板路由请求",
			"method", c.Request.Method,
			"path", reqPath,
			"query_token_present", token != "",
			"cookie_present", cookieErr == nil,
		)

		// -------------------------------------------------------------
		// 方式 A：请求携带了 SSO Token (首屏直通：验签 + 隐式下发 Cookie + 直接反代)
		// -------------------------------------------------------------
		if token != "" {
			if crypto.VerifySignedToken(signSecret, "panel_sso", token) {
				slog.Info("🔑 [Proxy] Token 验签成功！下发 Cookie 并直接转发 Fava", "path", reqPath)

				sessionToken := crypto.GenerateSignedToken(
					signSecret,
					"session_user",
					2*time.Hour,
					crypto.DefaultTokenSignLen,
				)

				// 兼容公网 HTTPS (Cloudflare Tunnel 会透传 X-Forwarded-Proto=https) 与内网 HTTP 直连
				isHTTPS := c.Request.TLS != nil || strings.EqualFold(c.GetHeader("X-Forwarded-Proto"), "https")
				c.SetSameSite(http.SameSiteLaxMode)
				c.SetCookie(
					SessionCookieName,
					sessionToken,
					7200, // 2 小时有效
					"/",  // 根路径全站有效
					"",
					isHTTPS, // 公网 HTTPS 自动启用 Secure
					true,    // HttpOnly 防脚本窃取
				)

				c.Header("Referrer-Policy", "no-referrer")

				// ⭐️ 下发 HttpOnly Cookie 后执行 302 跳转洗掉地址栏 ?token=...，避免截图/历史/F5 泄露
				q := c.Request.URL.Query()
				q.Del("token")
				cleanTarget := reqPath
				if encoded := q.Encode(); encoded != "" {
					cleanTarget += "?" + encoded
				}
				c.Redirect(http.StatusFound, cleanTarget)
				return
			}
			slog.Warn("❌ [Proxy] URL 携带的 Token 验签失败或已过期", "path", reqPath)
		}

		// -------------------------------------------------------------
		// 方式 B：无 Token 但携带合法 Session Cookie (Fava 内部跳转与静态资源)
		// -------------------------------------------------------------
		if cookieErr == nil && crypto.VerifySignedToken(signSecret, "session_user", cookie) {
			slog.Debug("🚀 [Proxy] Cookie 会话有效，转发 Fava", "path", reqPath)
			proxy.ServeHTTP(c.Writer, c.Request)
			return
		}

		// -------------------------------------------------------------
		// 方式 C：无 Token 且无 Cookie 的陌生访问 ➔ 404 伪装拦截
		// -------------------------------------------------------------
		slog.Warn("🔒 [Proxy] 无有效凭证，触发 404 伪装拦截", "path", reqPath)
		c.AbortWithStatus(http.StatusNotFound)
	}

	r.Any(cleanMountPath, unifiedHandler)
	r.Any(cleanMountPath+"/*any", unifiedHandler)

	return nil
}
