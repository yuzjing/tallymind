// internal/service/accounting.go
package service

import (
	"cmp"
	"context"
	"fmt"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"tallymind/internal/config"
	"tallymind/internal/crypto"
	"tallymind/internal/ledger"
	"tallymind/internal/llm"
	"tallymind/internal/reporter"
)

// BatchTransactions 结构化账单批次 (映射底层领域实体，屏蔽外层导入)
type BatchTransactions = ledger.BatchTransactions

// Attachment 通用多模态附件定义 (支持图片、文档、音频等各类媒体)
type Attachment struct {
	Type     string `json:"type"`                // 附件类型: "image_url", "audio", "document"
	URL      string `json:"url"`                 // 资源直链、DataURI 或本地路径
	MimeType string `json:"mime_type,omitempty"` // 媒体 MIME 类型 (可选)
}

// AccountingInput 统一记账输入载体 (通用数据传输对象 DTO，与具体渠道完全解耦)
type AccountingInput struct {
	// 1. 调用上下文与审计追踪元数据
	UserID        string            // 操作人 / 发信人标识
	SourceChannel string            // 入站渠道来源 (如 "wecom", "telegram", "rest_api")
	MessageID     string            // 消息或单据唯一标识 (用于幂等与小票溯源)
	MessageTime   time.Time         // 消息产生时间
	Location      string            // 地理位置信息 (可选)
	ExtraMetadata map[string]string // 渠道扩展元数据 (可选)

	// 2. 核心业务荷载
	UserText    string       // 用户输入的自然语言或附加说明
	Attachments []Attachment // 多模态附件列表
}

// AccountingService 核心记账业务应用服务 (系统主业务管道门面)
type receiptEntry struct {
	data      reporter.ReplyData
	expiresAt time.Time
}

type AccountingService struct {
	cfg          *config.Config
	llmClient    *llm.Client
	ledgerConfig ledger.Config

	// 内存小票临时状态缓存 (并发安全)
	mu       sync.RWMutex
	receipts map[string]receiptEntry
}

// NewAccountingService 实例化记账核心应用服务
func NewAccountingService(cfg *config.Config, llmClient *llm.Client) *AccountingService {
	return &AccountingService{
		cfg:          cfg,
		llmClient:    llmClient,
		ledgerConfig: cfg.Ledger,
		receipts:     make(map[string]receiptEntry),
	}
}

// Process 多模态智能记账用例：AI 结构化解析 ➔ 实体反查与双重保底 ➔ 账本落盘 ➔ 生成小票并暂存
func (s *AccountingService) Process(ctx context.Context, in AccountingInput) (reporter.ReplyData, error) {
	// 1. 防腐层适配：将通用业务 Attachment 转换为大模型网关所需的 DTO 结构
	if s.llmClient == nil {
		return reporter.ReplyData{}, fmt.Errorf("大模型服务未启用或初始化失败，当前处于降级运行状态")
	}
	llmAttachments := make([]llm.Attachment, len(in.Attachments))
	for i, att := range in.Attachments {
		llmAttachments[i] = llm.Attachment{
			Type:     att.Type,
			URL:      att.URL,
			MimeType: att.MimeType,
		}
	}

	// 2. 身份归一化与业务上下文提取 (从 in.UserID 反查出标准 Key，如 ZiYuZhao -> zhaozhao)
	currentActor := resolveActor(in.UserID, s.ledgerConfig.Members, s.ledgerConfig.DefaultReporter)
	contextHints := formatContextHints(currentActor, s.ledgerConfig.Members)

	// 2.5 前置防线：超长纯文本直接引导拆分，避免上下文跨段失真与推理超时
	if maxRunes := s.cfg.LLM.MaxInputRunes; maxRunes > 0 {
		if runeCount := utf8.RuneCountInString(in.UserText); runeCount > maxRunes {
			return reporter.ReplyData{}, fmt.Errorf("单次输入过长（当前 %d 字，上限 %d 字），为保证记账准确率，请按账户或日期拆分后分批发送", runeCount, maxRunes)
		}
	}
	// 3. 调用大模型进行多模态语义解析 (图片/音频/文本统一由 client.go 的 finish_reason=="length" 做输出溢出兜底)
	batch, err := s.llmClient.ParseTransaction(ctx, in.UserText, contextHints, llmAttachments...)
	if err != nil {
		return reporter.ReplyData{}, fmt.Errorf("AI 解析账单失败: %w", err)
	}

	// ⭐️ 核心修复：放行纯资产对账请求 (只要有交易流水或有资产断言，均视为有效)
	if batch == nil || (len(batch.Transactions) == 0 && len(batch.BalanceAssertions) == 0) {
		return reporter.ReplyData{}, fmt.Errorf("未识别出有效记账或对账指令")
	}

	// ⭐️ 3.5 交易流水智能反查与双重保底
	for i := range batch.Transactions {
		tx := &batch.Transactions[i]
		if tx.Meta == nil {
			tx.Meta = &ledger.Metadata{}
		}
		tx.Meta.Reporter = currentActor

		if strings.TrimSpace(tx.Meta.Owner) == "" {
			tx.Meta.Owner = currentActor
		} else {
			tx.Meta.Owner = resolveActor(tx.Meta.Owner, s.ledgerConfig.Members, currentActor)
		}

		switch tx.Type {
		case "reimburse", "transfer", "income":
			// 报销回款、内部转账、常规收入不强制回填受益人，保持与 Prompt 规则一致
			if strings.TrimSpace(tx.Meta.Beneficiary) != "" {
				tx.Meta.Beneficiary = resolveActor(tx.Meta.Beneficiary, s.ledgerConfig.Members, "")
			}
		default:
			if strings.TrimSpace(tx.Meta.Beneficiary) == "" {
				tx.Meta.Beneficiary = currentActor
			} else {
				tx.Meta.Beneficiary = resolveActor(tx.Meta.Beneficiary, s.ledgerConfig.Members, currentActor)
			}
		}
	}

	// ⭐️ 3.6 资产断言智能反查与发信人保底
	for i := range batch.BalanceAssertions {
		b := &batch.BalanceAssertions[i]
		if strings.TrimSpace(b.Owner) == "" {
			b.Owner = currentActor
		} else {
			b.Owner = resolveActor(b.Owner, s.ledgerConfig.Members, currentActor)
		}
	}

	// 4. 组装审计上下文并持久化写入底层账本 (同时写入流水与断言)
	reqCtx := ledger.RequestContext{
		UserID:        currentActor,
		SourceChannel: cmp.Or(in.SourceChannel, "api"),
		MessageID:     in.MessageID,
		MessageTime:   in.MessageTime,
		Location:      in.Location,
	}
	if err := ledger.AppendBatchTransactions(s.ledgerConfig.DataDir, batch, s.ledgerConfig, reqCtx); err != nil {
		return reporter.ReplyData{}, fmt.Errorf("账本存盘失败: %w", err)
	}

	// 5. 若具备唯一消息 ID 且包含常规交易，生成带时效签名的 H5 电子小票并放入缓存
	var jumpURL string
	if in.MessageID != "" {
		if len(batch.Transactions) > 0 {
			// 常规交易：生成 H5 电子小票链接
			jumpURL = s.BuildReceiptURL(in.MessageID)
		} else if len(batch.BalanceAssertions) > 0 {
			switch s.cfg.App.EffectivePanelMode() {
			case "proxy":
				ssoToken := crypto.GenerateSignedToken(
					s.cfg.App.ReceiptSignSecret,
					"panel_sso",
					2*time.Hour,
					crypto.DefaultTokenSignLen,
				)
				cleanPath := "/" + strings.Trim(s.cfg.App.PanelPath, "/")
				jumpURL = fmt.Sprintf("%s%s/?token=%s", strings.TrimRight(s.cfg.App.PublicURL, "/"), cleanPath, ssoToken)
			case "direct":
				jumpURL = strings.TrimSpace(s.cfg.App.PanelURL)
			}
		}

		previewImage := extractFirstImageURL(in.Attachments)
		replyData := reporter.BuildReplyData(batch, jumpURL, previewImage)

		if len(batch.Transactions) > 0 {
			s.SaveReceipt(in.MessageID, replyData)
		}
		return replyData, nil
	}

	// 纯对账或免小票场景直接返回基础展示数据
	return reporter.BuildReplyData(batch, "", ""), nil
}

// RecordDirect 直接结构化记账用例 (供标准 REST API 等免 AI 场景直接持久化)
func (s *AccountingService) RecordDirect(ctx context.Context, userID, sourceChannel string, req *BatchTransactions) (reporter.ReplyData, error) {
	if req == nil || (len(req.Transactions) == 0 && len(req.BalanceAssertions) == 0) {
		return reporter.ReplyData{}, fmt.Errorf("交易批次为空，无需存盘")
	}

	currentActor := resolveActor(userID, s.ledgerConfig.Members, s.ledgerConfig.DefaultReporter)
	reqCtx := ledger.RequestContext{
		UserID:        currentActor,
		SourceChannel: cmp.Or(sourceChannel, "rest_api"),
		MessageTime:   time.Now(),
	}

	if err := ledger.AppendBatchTransactions(s.ledgerConfig.DataDir, req, s.ledgerConfig, reqCtx); err != nil {
		return reporter.ReplyData{}, fmt.Errorf("账本存盘失败: %w", err)
	}

	return reporter.BuildReplyData(req, "", ""), nil
}

// BuildReceiptURL 生成带安全签名与时效控制的小票访问 URL
func (s *AccountingService) BuildReceiptURL(id string) string {
	token := crypto.GenerateSignedToken(
		s.cfg.App.ReceiptSignSecret,
		id,
		2*time.Hour,
		crypto.DefaultTokenSignLen,
	)
	baseURL := strings.TrimRight(s.cfg.App.PublicURL, "/")
	return fmt.Sprintf("%s/receipt/%s?token=%s", baseURL, id, token)
}

// SaveReceipt 保存小票展示数据 (先清理过期条目，满上限时精准淘汰最早过期的条目)
func (s *AccountingService) SaveReceipt(id string, data reporter.ReplyData) {
	s.mu.Lock()
	defer s.mu.Unlock()

	now := time.Now()
	for k, v := range s.receipts {
		if now.After(v.expiresAt) {
			delete(s.receipts, k)
		}
	}

	if len(s.receipts) >= 50 {
		var oldestKey string
		var oldestExp time.Time
		for k, v := range s.receipts {
			if oldestKey == "" || v.expiresAt.Before(oldestExp) {
				oldestKey = k
				oldestExp = v.expiresAt
			}
		}
		if oldestKey != "" {
			delete(s.receipts, oldestKey)
		}
	}

	s.receipts[id] = receiptEntry{
		data:      data,
		expiresAt: now.Add(2 * time.Hour),
	}
}

// GetReceipt 供 H5 控制器读取小票数据并执行安全验签
func (s *AccountingService) GetReceipt(id, token string) (reporter.ReplyData, bool) {
	if !crypto.VerifySignedToken(s.cfg.App.ReceiptSignSecret, id, token) {
		return reporter.ReplyData{}, false
	}

	s.mu.RLock()
	defer s.mu.RUnlock()
	entry, ok := s.receipts[id]
	if !ok {
		return reporter.ReplyData{}, false
	}
	return entry.data, true
}

// formatContextHints 构造注入给大模型的通用业务上下文与实体对照提示词
func formatContextHints(currentActor string, members map[string][]string) string {
	var sb strings.Builder
	sb.WriteString("【业务上下文与实体别名映射】：\n")
	sb.WriteString(fmt.Sprintf("- 当前操作人/发信人 (Reporter): %s\n", currentActor))

	if len(members) > 0 {
		sb.WriteString("- 实体标准Key与别名对照表：\n")
		for standardKey, aliases := range members {
			fmt.Fprintf(&sb, "  • %s: %s\n", standardKey, strings.Join(aliases, ", "))
		}
	}
	return sb.String()
}

// extractFirstImageURL 从多模态附件列表中提取首张可用图片作为快照
func extractFirstImageURL(atts []Attachment) string {
	for _, a := range atts {
		if a.Type == "image" || a.Type == "image_url" {
			return a.URL
		}
	}
	return ""
}

// resolveActor 核心统一反查函数：根据 members 字典全量反查标准 Key (消除重复定义)
func resolveActor(rawInput string, members map[string][]string, fallback string) string {
	target := strings.TrimSpace(rawInput)
	if target == "" {
		return cmp.Or(fallback, "unknown")
	}

	// 1. 遍历 members 字典进行全量反查 (支持大小写不敏感匹配)
	for standardKey, aliases := range members {
		if strings.EqualFold(target, standardKey) {
			return standardKey
		}
		for _, alias := range aliases {
			if strings.EqualFold(target, alias) {
				return standardKey
			}
		}
	}

	// 2. 如果字典里没有 (如 AI 自由推断的 "parents", "friends", "colleague")，原样保留
	return target
}

// GetPeriodicReport 业务用例：获取指定周期的财务分析报表
func (s *AccountingService) GetPeriodicReport(ctx context.Context, periodType string, refTime time.Time, customStart, customEnd string, targetMember ...string) (*reporter.PeriodicReportData, error) {
	jumpURL := s.BuildReportURL(periodType)
	return reporter.GeneratePeriodicReport(s.ledgerConfig.DataDir, periodType, refTime, customStart, customEnd, jumpURL, targetMember...)
}

// BuildReportURL 生成带 2 小时时效签名的周期报表安全链接
func (s *AccountingService) BuildReportURL(periodType string) string {
	token := crypto.GenerateSignedToken(
		s.cfg.App.ReceiptSignSecret,
		"report_view",
		2*time.Hour,
		crypto.DefaultTokenSignLen,
	)
	baseURL := strings.TrimRight(s.cfg.App.PublicURL, "/")
	return fmt.Sprintf("%s/report?period=%s&token=%s", baseURL, periodType, token)
}
