// internal/reporter/types.go
package reporter

// PostingItem ⭐️ 视图层专用分录项 (纯净 ViewModel，彻底杜绝跨包循环依赖)
type PostingItem struct {
	Account  string  `json:"account"`            // 账户/科目全名 (供小票展示)
	Amount   float64 `json:"amount"`             // 金额 (正数为借方增加，负数为贷方减少)
	Currency string  `json:"currency,omitempty"` // 币种
}

// TransactionItem 单笔交易明细视图
type TransactionItem struct {
	Date            string   `json:"date"`
	Payee           string   `json:"payee"`
	Narration       string   `json:"narration"`
	Category        string   `json:"category"`
	DisplayCategory string   `json:"display_category"`
	Type            string   `json:"type"`
	Account         string   `json:"account"`
	Amount          float64  `json:"amount"`
	Currency        string   `json:"currency"`
	DisplayName     string   `json:"display_name"`             // 商户优先，备注兜底
	Reporter        string   `json:"reporter,omitempty"`       // 记账操作人
	Owner           string   `json:"owner,omitempty"`          // 出资归属人
	Beneficiary     string   `json:"beneficiary,omitempty"`    // 实际受益人
	SourceChannel   string   `json:"source_channel,omitempty"` // 渠道来源 (如 wecom_plugin)
	Link            string   `json:"link,omitempty"`           // 消息溯源 (^msg-xxxx)
	Tags            []string `json:"tags,omitempty"`           // 特征标签列表

	// ⭐️ 核心新增：纯净视图层分录切片 (小票展示组合支付与拆单清单)
	Postings []PostingItem `json:"postings,omitempty"`
}

// ReplyData 即时记账回执视图模型
type ReplyData struct {
	Count           int               `json:"count"`
	TotalAmount     float64           `json:"total_amount"`  // 综合主金额
	ExpenseTotal    float64           `json:"expense_total"` // 纯支出总额 (正数)
	IncomeTotal     float64           `json:"income_total"`  // 纯入账总额 (收入+退款入账, 正数)
	HasExpense      bool              `json:"has_expense"`   // 是否包含支出
	HasIncome       bool              `json:"has_income"`    // 是否包含入账
	Currency        string            `json:"currency"`
	IsSingle        bool              `json:"is_single"`
	PrimaryName     string            `json:"primary_name"`
	PrimaryCategory string            `json:"primary_category"`
	Items           []TransactionItem `json:"items"`
	FirstItem       TransactionItem   `json:"first_item"`
	JumpURL         string            `json:"jump_url,omitempty"`
	ImageURL        string            `json:"image_url,omitempty"`
}

// CategoryStat 分类/成员开销占比项
type CategoryStat struct {
	Category    string  `json:"category"`     // 完整科目名 (如 Expenses:Food:Lunch)
	DisplayName string  `json:"display_name"` // 分类或成员名 (如 Food > Lunch 或 zhaozhao)
	Amount      float64 `json:"amount"`       // 发生总额
	Percentage  float64 `json:"percentage"`   // 占总支出的百分比 (0~100)
}

// ExpenseItem 单笔大额开销项
type ExpenseItem struct {
	Date        string  `json:"date"`
	DisplayName string  `json:"display_name"`
	Category    string  `json:"category"`
	Amount      float64 `json:"amount"`
}

// TrendItem 趋势项 (按日走势如 "2026-08-26"，按月走势如 "2026-08")
type TrendItem struct {
	Date   string  `json:"date"`   // 日期或月份标签
	Amount float64 `json:"amount"` // 支出金额
}

// ReceivableAccount 单个待清/往来账户存量视图
type ReceivableAccount struct {
	FullAccount string  `json:"full_account"` // 完整科目，如 Assets:Zhaozhao:Receivables:Company
	Owner       string  `json:"owner"`        // 归属人 (Zhaozhao / Jingjing，无则为空)
	TargetName  string  `json:"target_name"`  // 往来对象 (Company / Family / 其他扩展子科目)
	Balance     float64 `json:"balance"`      // 截至期末累计净额 (>0 待收回, <0 溢余)
	IsSurplus   bool    `json:"is_surplus"`   // 是否为报销溢余 (Balance < 0)
}

// ReceivableSummary 往来与待清汇总模块 (独立于纯收支口径)
type ReceivableSummary struct {
	HasActivity      bool                `json:"has_activity"`      // 本期有往来流水或当前存在未结清余额
	PeriodLent       float64             `json:"period_lent"`       // 本期新增垫付/借出
	PeriodRecovered  float64             `json:"period_recovered"`  // 本期回款/已报销
	TotalOutstanding float64             `json:"total_outstanding"` // 真实待收回总额 (仅汇总 Balance > 0)
	TotalSurplus     float64             `json:"total_surplus"`     // 溢余总额 (汇总 Balance < 0 的绝对值)
	Accounts         []ReceivableAccount `json:"accounts"`          // 非零待清账户明细
}

// PendingAlert Unknown 兜底账户待处理计数
type PendingAlert struct {
	Count int `json:"count"` // 命中 *:Pending:Unknown 的交易笔数
}

// PeriodicReportData 周期财务报表视图模型
type PeriodicReportData struct {
	PeriodType string `json:"period_type"`
	Title      string `json:"title"`
	StartDate  string `json:"start_date"`
	EndDate    string `json:"end_date"`
	DateRange  string `json:"date_range"`
	TargetDate string `json:"target_date"`
	PrevDate   string `json:"prev_date"`
	NextDate   string `json:"next_date"`
	HasNext    bool   `json:"has_next"`
	Token      string `json:"token"`
	PanelPath  string `json:"panel_path,omitempty"`

	TotalExpense float64 `json:"total_expense"`
	TotalIncome  float64 `json:"total_income"`
	NetSavings   float64 `json:"net_savings"`
	SavingsRate  float64 `json:"savings_rate"`

	DailyAverage      float64 `json:"daily_average"`       // 日均支出
	AvgPerTransaction float64 `json:"avg_per_transaction"` // 笔均消费

	HasPrevData       bool    `json:"has_prev_data"`
	PrevExpense       float64 `json:"prev_expense"`
	ExpenseChangeRate float64 `json:"expense_change_rate"`
	ExpenseChangeDiff float64 `json:"expense_change_diff"`

	PrevIncome       float64 `json:"prev_income"`
	IncomeChangeDiff float64 `json:"income_change_diff"`

	PrevSavings       float64 `json:"prev_savings"`
	SavingsChangeDiff float64 `json:"savings_change_diff"`

	TransactionCount  int                `json:"transaction_count"`
	CategoryBreakdown []CategoryStat     `json:"category_breakdown"`
	MemberBreakdown   []CategoryStat     `json:"member_breakdown"`
	Trends            []TrendItem        `json:"trends"`
	TopExpenses       []ExpenseItem      `json:"top_expenses"`
	Receivables       *ReceivableSummary `json:"receivables,omitempty"`
	PendingAlert      *PendingAlert      `json:"pending_alert,omitempty"`
	JumpURL           string             `json:"jump_url,omitempty"`
}
