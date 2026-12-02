// internal/ledger/defaults.go
package ledger

import (
	"cmp"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"strings"
	"time"
)

// EnsureDefaults 单笔交易降级与默认值注入
func (t *Transaction) EnsureDefaults(cfg Config, ctx RequestContext) {
	if t.Meta == nil {
		t.Meta = &Metadata{}
	}

	// 1. 身份归属 (Reporter 优先取元数据，其次取通信上下文，最后取系统默认)
	t.Meta.Reporter = cmp.Or(t.Meta.Reporter, ctx.UserID, cfg.DefaultReporter, "User")
	t.Meta.Owner = cmp.Or(t.Meta.Owner, t.Meta.Reporter)

	// 2. 交易日期 (YYYY-MM-DD)
	defaultDate := time.Now().Format("2006-01-02")
	if !ctx.MessageTime.IsZero() {
		defaultDate = ctx.MessageTime.Format("2006-01-02")
	}
	t.Date = cmp.Or(t.Date, defaultDate)

	// 3. 币种与商户保底
	t.Currency = cmp.Or(t.Currency, cfg.DefaultCurrency, "CNY")
	t.Payee = cmp.Or(t.Payee, cfg.FallbackPayee, "日常消费")

	// 4. 自动关联消息单号
	if t.Meta.Link == "" && ctx.MessageID != "" {
		t.Meta.Link = fmt.Sprintf("msg-%s", ctx.MessageID)
	}

	// 5. 继承地点与渠道
	if t.Meta.Location == "" && ctx.Location != "" {
		t.Meta.Location = ctx.Location
	}
	t.Meta.SourceChannel = cmp.Or(t.Meta.SourceChannel, ctx.SourceChannel)

	// 6. 继承 Extra 自定义字典
	if len(ctx.Extra) > 0 {
		if t.Meta.Extra == nil {
			t.Meta.Extra = make(map[string]string)
		}
		for k, v := range ctx.Extra {
			if _, exists := t.Meta.Extra[k]; !exists {
				t.Meta.Extra[k] = v
			}
		}
	}

	needsReview := false

	// ⭐️ 核心改进 1：支持多分录模式 (postings 优先)
	if len(t.Postings) > 0 {
		var totalExpenseSum, positiveSum float64
		var expenseCat, receivableCat, incomeCat string

		for i := range t.Postings {
			p := &t.Postings[i]
			p.Currency = cmp.Or(p.Currency, t.Currency)
			// 自动对 Assets/Liabilities 注入人名命名空间 (如 Assets:Zhaozhao:WeChat:Wallet)
			p.Account = formatAccountWithOwner(p.Account, t.Meta.Owner)

			if p.Amount > 0 {
				positiveSum += p.Amount
			}

			// 分别记录支出、往来债权、收入科目，兼容报销溢余/平仓等多分录场景
			switch {
			case strings.HasPrefix(p.Account, "Expenses:") && p.Amount > 0:
				totalExpenseSum += p.Amount
				if expenseCat == "" {
					expenseCat = p.Account
				}
			case strings.Contains(p.Account, ":Receivables:") || strings.Contains(p.Account, ":Prepaid:"):
				if receivableCat == "" {
					receivableCat = p.Account
				}
			case strings.HasPrefix(p.Account, "Income:"):
				if incomeCat == "" {
					incomeCat = p.Account
				}
			}
		}

		if t.Amount == 0 {
			if totalExpenseSum > 0 {
				t.Amount = math.Abs(totalExpenseSum)
			} else {
				t.Amount = math.Abs(positiveSum)
			}
		}
		if t.Category == "" {
			switch t.Type {
			case "reimburse", "transfer":
				t.Category = cmp.Or(receivableCat, expenseCat, incomeCat)
			case "income":
				t.Category = cmp.Or(incomeCat, receivableCat, expenseCat)
			default:
				t.Category = cmp.Or(expenseCat, receivableCat, incomeCat)
			}
		}

	} else {
		// ⭐️ 核心改进 2：单分录传统模式
		isCatValid := false
		// ⭐️ 放行 transfer 与 reimburse！Category 允许为资产/负债债权账户，避免被误杀降级
		if t.Type == "transfer" || t.Type == "reimburse" {
			isCatValid = isValidAccount(t.Category)
		} else {
			isCatValid = isValidCategory(t.Category)
		}

		if !isCatValid || t.Category == "" {
			slog.Debug("科目格式不合规，自动降级", "raw_category", t.Category, "fallback", cfg.FallbackCategory, "type", t.Type)
			t.Category = cfg.FallbackCategory
			needsReview = true
		}

		// 8. 账户检查与保底
		if !isValidAccount(t.Account) || t.Account == "" {
			t.Account = cfg.FallbackAccount
			needsReview = true
		}

		// 9. 将出账账户注入人名；若为转账/回款，入账方 Category 也注入人名
		t.Account = formatAccountWithOwner(t.Account, t.Meta.Owner)
		if t.Type == "transfer" || t.Type == "reimburse" {
			t.Category = formatAccountWithOwner(t.Category, t.Meta.Owner)
		}
	}

	// 10. 标记与标签处理
	if needsReview && !slices.Contains(t.Tags, "#needs-review") {
		t.Tags = append(t.Tags, "#needs-review")
	}
	if t.Flag == "" {
		t.Flag = "*"
	}
}

// EnsureDefaults 单笔资产断言与自动找平的默认值注入
func (b *BalanceAssertion) EnsureDefaults(cfg Config, ctx RequestContext) {
	if b.Date == "" {
		if !ctx.MessageTime.IsZero() {
			b.Date = ctx.MessageTime.Format("2006-01-02")
		} else {
			b.Date = time.Now().Format("2006-01-02")
		}
	}
	b.Currency = cmp.Or(b.Currency, cfg.DefaultCurrency, "CNY")
	b.Owner = cmp.Or(b.Owner, ctx.UserID, cfg.DefaultReporter, "User")

	b.Account = formatAccountWithOwner(b.Account, b.Owner)
}

// EnsureDefaults 批量交易与断言统一默认值注入
func (b *BatchTransactions) EnsureDefaults(cfg Config, ctx RequestContext) {
	for i := range b.Transactions {
		b.Transactions[i].EnsureDefaults(cfg, ctx)
	}
	for i := range b.BalanceAssertions {
		b.BalanceAssertions[i].EnsureDefaults(cfg, ctx)
	}
}

// isValidCategory 检查是否为合法的损益或权益类科目
func isValidCategory(category string) bool {
	return strings.HasPrefix(category, "Expenses:") ||
		strings.HasPrefix(category, "Income:") ||
		strings.HasPrefix(category, "Equity:")
}

// isValidAccount 检查是否为合法的资金流转账户 (资产或负债)
func isValidAccount(account string) bool {
	return strings.HasPrefix(account, "Assets:") ||
		strings.HasPrefix(account, "Liabilities:")
}
