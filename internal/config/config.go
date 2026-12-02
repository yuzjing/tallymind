package config

import (
	"cmp"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/pelletier/go-toml/v2"

	"tallymind/internal/ledger"
	"tallymind/internal/llm"
)

type Config struct {
	App    AppConfig     `toml:"app"`
	Log    LogConfig     `toml:"log"`
	Ledger ledger.Config `toml:"ledger"`
	LLM    LLMConfig     `toml:"llm"`
	WeCom  WeComConfig   `toml:"wecom"`
}

// AppConfig 基础服务配置
type AppConfig struct {
	Env               string   `toml:"env"`                 // "development" / "production"
	Debug             bool     `toml:"debug"`               // true / false
	Port              int      `toml:"port"`                // 监听端口
	ReceiptSignSecret string   `toml:"receipt_sign_secret"` // 小票签名密钥
	APIToken          string   `toml:"api_token"`           // 通用 REST API 鉴权密钥 (可选，留空则不校验)
	TemplateDir       string   `toml:"template_dir"`        // 模板目录路径
	ReceiptTemplate   string   `toml:"receipt_template"`    // 小票模板路径
	ReportTemplate    string   `toml:"report_template"`     // 报告模板路径
	PublicURL         string   `toml:"public_url"`          // 应用外部公网主域名
	PanelMode         string   `toml:"panel_mode"`          // 看板模式: "proxy" (公网SSO反代) | "direct" (私网直连) | "off" (关闭)
	PanelURL          string   `toml:"panel_url"`           // 看板后端容器地址 (proxy模式) 或私有直连地址 (direct模式)
	PanelPath         string   `toml:"panel_path"`          // 看板动态挂载路由前缀 (仅 proxy 模式使用)
	TrustedProxies    []string `toml:"trusted_proxies"`     // 可信反向代理网段/IP 列表 (支持环境变量 TRUSTED_PROXIES 覆盖)

	// 功能开关
	EnableWeComWSS  bool `toml:"enable_wecom_wss"`
	EnableWeComHTTP bool `toml:"enable_wecom_http"`
	EnableHTTPAPI   bool `toml:"enable_http_api"`
	EnableLLM       bool `toml:"enable_llm"`
	EnableReporter  bool `toml:"enable_reporter"`

	WeeklyReportTime  string `toml:"weekly_report_time"`  // 默认 "Monday 08:30" 或 "Sunday 20:00"
	MonthlyReportTime string `toml:"monthly_report_time"` // 默认 "1 09:00"

	ReporterTargets []ReporterTarget `toml:"reporter_targets"`

	ReportChannels []string `toml:"report_channels"`
	AlertChannels  []string `toml:"alert_channels"`
}

type LogConfig struct {
	Level    string        `toml:"level"`
	ToStdout bool          `toml:"to_stdout"`
	File     FileLogConfig `toml:"file"`
}

type FileLogConfig struct {
	Enabled    bool   `toml:"enabled"`
	Dir        string `toml:"dir"`
	MaxSize    int    `toml:"max_size"`
	MaxBackups int    `toml:"max_backups"`
	MaxAge     int    `toml:"max_age"`
	Compress   bool   `toml:"compress"`
}

// WeComConfig 企业微信配置
type WeComConfig struct {
	CorpID          string `toml:"corp_id"`
	AgentID         int64  `toml:"agent_id"`
	Secret          string `toml:"secret"`
	Token           string `toml:"token"`
	EncodingAESKey  string `toml:"encoding_aes_key"`
	SuccessTemplate string `toml:"success_template"`
	FailureTemplate string `toml:"failure_template"`
	ReportTemplate  string `toml:"report_template"`
	BotID           string `toml:"bot_id"`
	BotSecret       string `toml:"bot_secret"`
}

// LLMProviderConfig 专门用于反序列化 toml 的 Provider DTO
type LLMProviderConfig struct {
	APIKey           string            `toml:"api_key"`
	BaseURL          string            `toml:"base_url"`
	Model            string            `toml:"model"`
	MaxTokens        int64             `toml:"max_tokens"`
	ReasoningEffort  string            `toml:"reasoning_effort"` // "none" | "low" | "medium" | "high"
	Temperature      *float64          `toml:"temperature"`
	TopP             *float64          `toml:"top_p"`
	FrequencyPenalty *float64          `toml:"frequency_penalty"`
	PresencePenalty  *float64          `toml:"presence_penalty"`
	Timeout          string            `toml:"timeout"`
	ExtraHeaders     map[string]string `toml:"extra_headers"`
}

// LLMConfig 专门用于反序列化 toml 的 LLM DTO
type LLMConfig struct {
	Providers      []LLMProviderConfig `toml:"providers"`
	PromptTemplate string              `toml:"prompt_template"`
	MaxInputRunes  int                 `toml:"max_input_runes"` // 单次纯文本字数上限 (默认 3000，设 -1 不限制)
}

// 推送目标
type ReporterTarget struct {
	Name    string   `toml:"name"`    // 目标名称
	Channel string   `toml:"channel"` // 通道类型“webhook”/"app"
	URL     string   `toml:"url"`     // 目标 URL
	ToUser  string   `toml:"to_user"` // 接收人 UserID，多人员用 | 分隔 (channel="app" 时必填)
	Scope   string   `toml:"scope"`   // 统计口径: "family" (全家大盘) 或具体成员如 "zhaozhao"
	Periods []string `toml:"periods"` // 订阅周期列表: ["weekly", "monthly"]
}

// ToDomain 将 toml 配置转换为纯净的 llm.Config 领域实体
func (c *LLMConfig) ToDomain(templateDir string) llm.Config {
	fullPromptPath := filepath.Join(templateDir, c.PromptTemplate)
	providers := make([]llm.Provider, len(c.Providers))
	for i, p := range c.Providers {
		// 解析超时时间 (默认 60 秒，适配长账单生成)
		timeoutDur, err := time.ParseDuration(p.Timeout)
		if err != nil || timeoutDur <= 0 {
			timeoutDur = 60 * time.Second
		}

		providers[i] = llm.Provider{
			APIKey:           p.APIKey,
			BaseURL:          p.BaseURL,
			Model:            p.Model,
			MaxTokens:        cmp.Or(p.MaxTokens, int64(65536)), // 提升默认上限至 16K
			ReasoningEffort:  p.ReasoningEffort,
			Temperature:      derefOr(p.Temperature, 0.2),
			TopP:             derefOr(p.TopP, 0.0),
			FrequencyPenalty: derefOr(p.FrequencyPenalty, 0.0),
			PresencePenalty:  derefOr(p.PresencePenalty, 0.0),
			Timeout:          timeoutDur,
			ExtraHeaders:     p.ExtraHeaders,
		}
	}

	return llm.Config{
		Providers:      providers,
		PromptTemplate: fullPromptPath,
	}
}

// Load 读取并解析 toml 配置文件 (支持环境变量替换)
func Load(configPath ...string) (*Config, error) {
	path := "config.toml"
	if len(configPath) > 0 && configPath[0] != "" {
		path = configPath[0]
	}

	rawBytes, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("读取配置文件 [%s] 失败: %w", path, err)
	}

	// ⭐️ 核心增强：自动支持环境变量替换 (如 ${GEMINI_API_KEY})
	expandedtoml := os.ExpandEnv(string(rawBytes))

	var cfg Config
	if err := toml.Unmarshal([]byte(expandedtoml), &cfg); err != nil {
		return nil, fmt.Errorf("解析 toml 配置失败: %w", err)
	}

	// 默认值保底注入
	setDefaults(&cfg)

	// 生产环境强制安全拦截：严禁使用默认开源签名密钥保护 Fava SSO
	if cfg.App.Env == "production" && cfg.App.ReceiptSignSecret == "tallymind_default_secret_key" {
		return nil, fmt.Errorf("安全拦截: production 环境下必须在 config.toml 中配置自定义的 app.receipt_sign_secret")
	}

	return &cfg, nil
}

func setDefaults(cfg *Config) {
	cfg.App.Env = cmp.Or(cfg.App.Env, "development")
	cfg.App.Port = cmp.Or(cfg.App.Port, 8080)
	cfg.App.TemplateDir = cmp.Or(cfg.App.TemplateDir, "templates")

	cfg.App.ReceiptTemplate = cmp.Or(cfg.App.ReceiptTemplate, "web/receipt.html")
	cfg.App.ReceiptSignSecret = cmp.Or(cfg.App.ReceiptSignSecret, "tallymind_default_secret_key")
	cfg.App.ReportTemplate = cmp.Or(cfg.App.ReportTemplate, "web/periodic_report.html")

	// 支持通过容器环境变量覆盖看板拓扑配置 (LookupEnv 允许显式传空值 "" 覆盖 config.toml)
	if v, ok := os.LookupEnv("PANEL_MODE"); ok {
		cfg.App.PanelMode = v
	}
	if v, ok := os.LookupEnv("PANEL_URL"); ok {
		cfg.App.PanelURL = v
	}
	if v, ok := os.LookupEnv("PANEL_PATH"); ok {
		cfg.App.PanelPath = v
	}

	cfg.App.PanelMode = strings.ToLower(strings.TrimSpace(cfg.App.PanelMode))
	cfg.App.PanelURL = strings.TrimSpace(cfg.App.PanelURL)
	cfg.App.PanelPath = strings.TrimSpace(cfg.App.PanelPath)

	if rawProxies := strings.TrimSpace(os.Getenv("TRUSTED_PROXIES")); rawProxies != "" {
		var proxies []string
		for p := range strings.SplitSeq(rawProxies, ",") {
			if trimmed := strings.TrimSpace(p); trimmed != "" {
				proxies = append(proxies, trimmed)
			}
		}
		cfg.App.TrustedProxies = proxies
	}

	// Log 默认值注入
	cfg.Log.Level = cmp.Or(cfg.Log.Level, "info")
	cfg.Log.File.Dir = cmp.Or(cfg.Log.File.Dir, "./logs")
	cfg.Log.File.MaxSize = cmp.Or(cfg.Log.File.MaxSize, 10)
	cfg.Log.File.MaxBackups = cmp.Or(cfg.Log.File.MaxBackups, 3)
	cfg.Log.File.MaxAge = cmp.Or(cfg.Log.File.MaxAge, 14)

	cfg.LLM.PromptTemplate = cmp.Or(cfg.LLM.PromptTemplate, "prompt/system_prompt.md")
	cfg.LLM.MaxInputRunes = cmp.Or(cfg.LLM.MaxInputRunes, 3000)

	cfg.Ledger.DataDir = cmp.Or(cfg.Ledger.DataDir, "data")
	cfg.Ledger.DefaultCurrency = cmp.Or(cfg.Ledger.DefaultCurrency, "CNY")
	cfg.Ledger.DefaultReporter = cmp.Or(cfg.Ledger.DefaultReporter, "User")
	cfg.Ledger.FallbackCategory = cmp.Or(cfg.Ledger.FallbackCategory, "Expenses:Uncategorized")
	cfg.Ledger.FallbackAccount = cmp.Or(cfg.Ledger.FallbackAccount, "Assets:Pending:Unknown")
	cfg.Ledger.FallbackPayee = cmp.Or(cfg.Ledger.FallbackPayee, "日常消费")

	cfg.WeCom.SuccessTemplate = cmp.Or(cfg.WeCom.SuccessTemplate, "wecom/expense_success.toml")
	cfg.WeCom.FailureTemplate = cmp.Or(cfg.WeCom.FailureTemplate, "wecom/expense_fail.toml")
	cfg.WeCom.ReportTemplate = cmp.Or(cfg.WeCom.ReportTemplate, "wecom/report.toml")

	cfg.App.WeeklyReportTime = cmp.Or(cfg.App.WeeklyReportTime, "Monday 08:30")
	cfg.App.MonthlyReportTime = cmp.Or(cfg.App.MonthlyReportTime, "1 09:00")

}

// derefOr 泛型安全解引用辅助函数：若指针存在则解引用，若为 nil 则返回 fallback 默认值
func derefOr[T any](ptr *T, fallback T) T {
	if ptr != nil {
		return *ptr
	}
	return fallback
}

// ✅ 优化后 (追加到 internal/config/config.go 末尾：实现 slog.LogValuer 自动打码脱敏)
// maskSecret 对敏感凭据执行头尾保留打码，同时直观反馈空值或未展开的状态
func maskSecret(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return "(empty)"
	}
	runes := []rune(s)
	if len(runes) <= 8 {
		return fmt.Sprintf("****(len=%d)", len(runes))
	}
	return fmt.Sprintf("%s****%s(len=%d)", string(runes[:4]), string(runes[len(runes)-4:]), len(runes))
}

// EffectivePanelMode 解析最终生效的大盘模式: "proxy" | "direct" | "off"
func (a AppConfig) EffectivePanelMode() string {
	url := strings.TrimSpace(a.PanelURL)
	path := strings.TrimSpace(a.PanelPath)
	mode := strings.ToLower(strings.TrimSpace(a.PanelMode))

	if url == "" || mode == "off" {
		return "off"
	}
	switch mode {
	case "direct":
		return "direct"
	case "proxy":
		if path != "" {
			return "proxy"
		}
		return "off"
	default:
		// 未显式指定 panel_mode 时的向后兼容推导：有 path 走 proxy，无 path 走 direct
		if path != "" {
			return "proxy"
		}
		return "direct"
	}
}

func (a AppConfig) LogValue() slog.Value {
	return slog.GroupValue(
		slog.String("env", a.Env),
		slog.Int("port", a.Port),
		slog.String("public_url", a.PublicURL),
		slog.String("panel_mode", a.EffectivePanelMode()),
		slog.String("panel_url", a.PanelURL),
		slog.String("panel_path", a.PanelPath),
		slog.String("trusted_proxies", strings.Join(a.TrustedProxies, ",")),
		slog.String("receipt_sign_secret", maskSecret(a.ReceiptSignSecret)),
		slog.String("api_token", maskSecret(a.APIToken)),
		slog.Bool("enable_llm", a.EnableLLM),
		slog.Bool("enable_http_api", a.EnableHTTPAPI),
		slog.Bool("enable_wecom_http", a.EnableWeComHTTP),
		slog.Bool("enable_wecom_wss", a.EnableWeComWSS),
		slog.Bool("enable_reporter", a.EnableReporter),
	)
}

func (p LLMProviderConfig) LogValue() slog.Value {
	return slog.GroupValue(
		slog.String("model", p.Model),
		slog.String("base_url", p.BaseURL),
		slog.String("api_key", maskSecret(p.APIKey)),
		slog.Int64("max_tokens", p.MaxTokens),
		slog.String("reasoning_effort", cmp.Or(p.ReasoningEffort, "default")),
		slog.String("timeout", p.Timeout),
	)
}

func (c LLMConfig) LogValue() slog.Value {
	attrs := make([]slog.Attr, 0, len(c.Providers)+2)
	attrs = append(attrs,
		slog.String("prompt_template", c.PromptTemplate),
		slog.Int("max_input_runes", c.MaxInputRunes),
	)
	for i, p := range c.Providers {
		attrs = append(attrs, slog.Any(fmt.Sprintf("provider_%d", i), p))
	}
	return slog.GroupValue(attrs...)
}
