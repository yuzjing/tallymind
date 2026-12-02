// internal/reporter/analytics.go
package reporter

import (
	"bufio"
	"cmp"
	"fmt"
	"math"
	"os"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"tallymind/internal/ledger"
)

var (
	txHeaderRegex = regexp.MustCompile(`^(\d{4}-\d{2}-\d{2})\s+[*!]\s+"([^"]+)"(?:\s+"([^"]+)")?`)
	postingRegex  = regexp.MustCompile(`^\s+([A-Za-z0-9:]+)\s+([-\d.]+)\s+([A-Za-z]+)`)
	metaRegex     = regexp.MustCompile(`^\s+([a-z_]+):\s+"([^"]+)"`)
)

type rawTxRecord struct {
	Date               string
	Payee              string
	Narration          string
	Category           string
	Amount             float64
	Owner              string
	Beneficiary        string
	maxItemAmount      float64
	hasIncomeCredit    bool
	receivablePostings []float64
}

// scanAndAggregatePeriod 扫描并聚合指定时间区间的全量财务流水
func scanAndAggregatePeriod(basePath string, startDate, endDate time.Time, isYearly bool, targetMember string) (*PeriodicReportData, error) {
	var records []rawTxRecord
	var totalExpense, totalIncome float64
	var periodLent, periodRecovered, surplusCloseAmt float64
	categoryMap := make(map[string]float64)
	memberExpenseMap := make(map[string]float64)
	trendMap := make(map[string]float64)

	targetMember = strings.ToLower(strings.TrimSpace(targetMember))
	isFamilyScope := targetMember == "" || targetMember == "family" || targetMember == "all"

	startYear, endYear := startDate.Year(), endDate.Year()
	for y := startYear; y <= endYear; y++ {
		targetFile := ledger.GetYearlyFilePath(basePath, fmt.Sprintf("%d-01-01", y))
		file, err := os.Open(targetFile)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return nil, fmt.Errorf("open ledger file error: %w", err)
		}

		scanner := bufio.NewScanner(file)
		var currentTx *rawTxRecord

		flushTx := func() {
			if currentTx != nil {
				for _, rAmt := range currentTx.receivablePostings {
					if rAmt > 0 {
						// 同笔交易包含 Income: 负分录，说明是报销溢余结转平仓，不是新增垫付
						if currentTx.hasIncomeCredit {
							surplusCloseAmt += rAmt
						} else {
							periodLent += rAmt
						}
					} else if rAmt < 0 {
						periodRecovered += -rAmt
					}
				}
				if currentTx.Amount > 0 {
					records = append(records, *currentTx)
				}
				currentTx = nil
			}
		}

		for scanner.Scan() {
			line := scanner.Text()

			// 1. 匹配交易主行
			if matches := txHeaderRegex.FindStringSubmatch(line); len(matches) > 0 {
				flushTx()
				txDate, _ := time.ParseInLocation("2006-01-02", matches[1], startDate.Location())
				if !txDate.Before(startDate) && !txDate.After(endDate) {
					dateStr := matches[1]
					p1 := matches[2]
					p2 := ""
					if len(matches) > 3 {
						p2 = matches[3]
					}
					payee, narration := p1, p2
					if p2 == "" {
						payee, narration = "", p1
					}
					currentTx = &rawTxRecord{
						Date:      dateStr,
						Payee:     payee,
						Narration: narration,
					}
				} else {
					currentTx = nil
				}
				continue
			}

			if currentTx != nil {
				// 2. 匹配元数据行
				if mMatches := metaRegex.FindStringSubmatch(line); len(mMatches) > 0 {
					switch mMatches[1] {
					case "owner":
						currentTx.Owner = mMatches[2]
					case "beneficiary":
						currentTx.Beneficiary = mMatches[2]
					case "reporter":
						if currentTx.Owner == "" {
							currentTx.Owner = mMatches[2]
						}
					}
					continue
				}

				// 3. 匹配账户分录行
				if pMatches := postingRegex.FindStringSubmatch(line); len(pMatches) > 0 {
					account := pMatches[1]
					amt, _ := strconv.ParseFloat(pMatches[2], 64)

					// 成员口径过滤
					if !isFamilyScope {
						own := strings.ToLower(currentTx.Owner)
						ben := strings.ToLower(currentTx.Beneficiary)
						acc := strings.ToLower(account)
						matchMember := (own == targetMember) || (ben == targetMember) || strings.Contains(acc, ":"+targetMember+":")
						if !matchMember {
							continue
						}
					}

					// 支出统计与双轨冲减
					if strings.HasPrefix(account, "Expenses:") {
						if amt > currentTx.maxItemAmount || currentTx.Category == "" {
							currentTx.maxItemAmount = amt
							currentTx.Category = account
						}
						currentTx.Amount += amt
						totalExpense += amt

						macroCat := formatCategory(account, 1)
						categoryMap[macroCat] += amt

						trendKey := currentTx.Date
						if isYearly && len(currentTx.Date) >= 7 {
							trendKey = currentTx.Date[:7]
						}
						trendMap[trendKey] += amt

						targetDisplayMember := cmp.Or(currentTx.Beneficiary, currentTx.Owner, "家庭公用")
						memberExpenseMap[targetDisplayMember] += amt

					} else if strings.HasPrefix(account, "Income:") && amt < 0 {
						totalIncome += -amt
					} else if strings.HasPrefix(account, "Income:") && amt < 0 {
						totalIncome += -amt
						currentTx.hasIncomeCredit = true
					} else if isReceivableAccount(account) {
						currentTx.receivablePostings = append(currentTx.receivablePostings, amt)
					}
				}
			}

			if strings.TrimSpace(line) == "" {
				flushTx()
			}
		}

		flushTx()

		if scanErr := scanner.Err(); scanErr != nil {
			_ = file.Close()
			return nil, fmt.Errorf("scan ledger file error: %w", scanErr)
		}
		_ = file.Close()
	}

	categoryStats := make([]CategoryStat, 0, len(categoryMap))
	for cat, sum := range categoryMap {
		if sum <= 0 {
			continue
		}
		pct := 0.0
		if totalExpense > 0 {
			pct = (sum / totalExpense) * 100
		}
		categoryStats = append(categoryStats, CategoryStat{
			Category:    cat,
			DisplayName: cat,
			Amount:      roundFloat(sum, 2),
			Percentage:  roundFloat(pct, 1),
		})
	}
	sort.Slice(categoryStats, func(i, j int) bool {
		return categoryStats[i].Amount > categoryStats[j].Amount
	})

	memberStats := make([]CategoryStat, 0, len(memberExpenseMap))
	for mem, sum := range memberExpenseMap {
		if sum <= 0 {
			continue
		}
		pct := 0.0
		if totalExpense > 0 {
			pct = (sum / totalExpense) * 100
		}
		memberStats = append(memberStats, CategoryStat{
			DisplayName: mem,
			Amount:      roundFloat(sum, 2),
			Percentage:  roundFloat(pct, 1),
		})
	}
	sort.Slice(memberStats, func(i, j int) bool {
		return memberStats[i].Amount > memberStats[j].Amount
	})

	sort.Slice(records, func(i, j int) bool {
		return records[i].Amount > records[j].Amount
	})
	topCount := 5
	if len(records) < 5 {
		topCount = len(records)
	}
	topExpenses := make([]ExpenseItem, 0, topCount)
	for i := 0; i < topCount; i++ {
		topExpenses = append(topExpenses, ExpenseItem{
			Date:        records[i].Date,
			DisplayName: cmp.Or(records[i].Payee, records[i].Narration, "日常消费"),
			Category:    formatCategory(records[i].Category, 2),
			Amount:      roundFloat(records[i].Amount, 2),
		})
	}

	trends := make([]TrendItem, 0, len(trendMap))
	for d, sum := range trendMap {
		trends = append(trends, TrendItem{Date: d, Amount: roundFloat(sum, 2)})
	}
	sort.Slice(trends, func(i, j int) bool {
		return trends[i].Date < trends[j].Date
	})

	savings := totalIncome - totalExpense
	savingsRate := 0.0
	if totalIncome > 0 && savings > 0 {
		savingsRate = (savings / totalIncome) * 100
	}

	if surplusCloseAmt > 0 && periodRecovered >= surplusCloseAmt {
		periodRecovered -= surplusCloseAmt
	}

	return &PeriodicReportData{
		TotalExpense:      roundFloat(totalExpense, 2),
		TotalIncome:       roundFloat(totalIncome, 2),
		NetSavings:        roundFloat(savings, 2),
		SavingsRate:       roundFloat(savingsRate, 1),
		TransactionCount:  len(records),
		CategoryBreakdown: categoryStats,
		MemberBreakdown:   memberStats,
		TopExpenses:       topExpenses,
		Trends:            trends,
		Receivables: &ReceivableSummary{
			PeriodLent:      roundFloat(periodLent, 2),
			PeriodRecovered: roundFloat(periodRecovered, 2),
		},
	}, nil
}

// populateHistoricalTracking 单次扫描历史账本至 asOfDate，补全待清存量与 Unknown 待处理笔数
func populateHistoricalTracking(basePath string, asOfDate time.Time, targetMember string, data *PeriodicReportData) error {
	if data == nil {
		return nil
	}
	if data.Receivables == nil {
		data.Receivables = &ReceivableSummary{}
	}

	files, err := ledger.ListYearlyFiles(basePath, asOfDate.Year())
	if err != nil {
		return err
	}

	targetMember = strings.ToLower(strings.TrimSpace(targetMember))
	isFamilyScope := targetMember == "" || targetMember == "family" || targetMember == "all"

	balanceMap := make(map[string]float64)
	pendingCount := 0

	for _, filePath := range files {
		file, err := os.Open(filePath)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return fmt.Errorf("open historical ledger error: %w", err)
		}

		scanner := bufio.NewScanner(file)
		inValidTx := false
		txOwner := ""
		txBeneficiary := ""
		txHasPending := false

		flushPending := func() {
			if inValidTx && txHasPending {
				pendingCount++
			}
			inValidTx = false
			txOwner = ""
			txBeneficiary = ""
			txHasPending = false
		}

		for scanner.Scan() {
			line := scanner.Text()

			if matches := txHeaderRegex.FindStringSubmatch(line); len(matches) > 0 {
				flushPending()
				txDate, err := time.ParseInLocation("2006-01-02", matches[1], asOfDate.Location())
				if err == nil && !txDate.After(asOfDate) {
					inValidTx = true
				}
				continue
			}

			if !inValidTx {
				continue
			}

			if mMatches := metaRegex.FindStringSubmatch(line); len(mMatches) > 0 {
				switch mMatches[1] {
				case "owner":
					txOwner = mMatches[2]
				case "beneficiary":
					txBeneficiary = mMatches[2]
				case "reporter":
					if txOwner == "" {
						txOwner = mMatches[2]
					}
				}
				continue
			}

			if pMatches := postingRegex.FindStringSubmatch(line); len(pMatches) > 0 {
				account := pMatches[1]
				amt, _ := strconv.ParseFloat(pMatches[2], 64)

				if !isFamilyScope {
					own := strings.ToLower(txOwner)
					ben := strings.ToLower(txBeneficiary)
					acc := strings.ToLower(account)
					if own != targetMember && ben != targetMember && !strings.Contains(acc, ":"+targetMember+":") {
						continue
					}
				}

				if isReceivableAccount(account) {
					balanceMap[account] += amt
				}
				if isPendingAccount(account) {
					txHasPending = true
				}
				continue
			}

			if strings.TrimSpace(line) == "" {
				flushPending()
			}
		}

		flushPending()
		if scanErr := scanner.Err(); scanErr != nil {
			_ = file.Close()
			return fmt.Errorf("scan historical ledger error: %w", scanErr)
		}
		_ = file.Close()
	}

	var totalOutstanding, totalSurplus float64
	accounts := make([]ReceivableAccount, 0, len(balanceMap))
	for fullAcc, rawBal := range balanceMap {
		bal := roundFloat(rawBal, 2)
		if math.Abs(bal) < 0.005 {
			continue
		}
		owner, target := parseReceivableAccount(fullAcc)
		isSurplus := bal < 0
		if isSurplus {
			totalSurplus += -bal
		} else {
			totalOutstanding += bal
		}
		accounts = append(accounts, ReceivableAccount{
			FullAccount: fullAcc,
			Owner:       owner,
			TargetName:  target,
			Balance:     bal,
			IsSurplus:   isSurplus,
		})
	}

	// 排序：待收回金额从大到小，溢余排在最后
	sort.Slice(accounts, func(i, j int) bool {
		if accounts[i].IsSurplus != accounts[j].IsSurplus {
			return !accounts[i].IsSurplus
		}
		if accounts[i].Balance != accounts[j].Balance {
			return accounts[i].Balance > accounts[j].Balance
		}
		return accounts[i].FullAccount < accounts[j].FullAccount
	})

	data.Receivables.TotalOutstanding = roundFloat(totalOutstanding, 2)
	data.Receivables.TotalSurplus = roundFloat(totalSurplus, 2)
	data.Receivables.Accounts = accounts
	data.Receivables.HasActivity = data.Receivables.PeriodLent > 0 ||
		data.Receivables.PeriodRecovered > 0 ||
		len(accounts) > 0

	if pendingCount > 0 {
		data.PendingAlert = &PendingAlert{Count: pendingCount}
	}

	return nil
}

func isReceivableAccount(account string) bool {
	if !strings.HasPrefix(account, "Assets:") {
		return false
	}
	parts := strings.Split(account, ":")
	return slices.Index(parts, "Receivables") >= 1
}

func parseReceivableAccount(account string) (owner, target string) {
	parts := strings.Split(account, ":")
	idx := slices.Index(parts, "Receivables")
	if idx < 0 {
		return "", account
	}
	if idx >= 2 {
		owner = parts[1]
	}
	if idx+1 < len(parts) {
		target = strings.Join(parts[idx+1:], " > ")
	}
	return owner, cmp.Or(target, "待清款项")
}

func isPendingAccount(account string) bool {
	return strings.HasSuffix(account, ":Pending:Unknown")
}

// formatCategory 剥离会计根前缀，并按指定最大层级深度 depth 截断格式化 (纯粹基础函数)
func formatCategory(fullCategory string, maxDepth int) string {
	if fullCategory == "" {
		return "未分类"
	}

	// 1. 剥离 Expenses:/Income:/Liabilities:/Assets:/Equity: 根前缀
	trimmed := fullCategory
	for _, prefix := range []string{"Expenses:", "Income:", "Liabilities:", "Assets:", "Equity:"} {
		if after, ok := strings.CutPrefix(trimmed, prefix); ok {
			trimmed = after
			break
		}
	}

	parts := strings.Split(trimmed, ":")

	// 2. 若为资产/负债转账科目 (如 Assets:Zhaozhao:Bank:BOC)，跳过人名避免暴露 Zhaozhao > Bank
	if len(parts) >= 3 && (strings.HasPrefix(fullCategory, "Assets:") || strings.HasPrefix(fullCategory, "Liabilities:")) {
		parts = parts[1:]
	}

	// 3. 历史旧分类平滑过渡到新 10 大标准分类 (解决饼图同时出现 Home 和 Housing，使用 switch 消除 QF1003)
	if len(parts) > 0 {
		switch parts[0] {
		case "Home":
			parts[0] = "Housing"
		case "Medical":
			parts[0] = "Health"
		}
	}

	if maxDepth > 0 && len(parts) > maxDepth {
		parts = parts[:maxDepth]
	}
	return strings.Join(parts, " > ")
}

func roundFloat(val float64, precision ...int) float64 {
	p := 6
	if len(precision) > 0 {
		p = precision[0]
	}
	ratio := math.Pow(10, float64(p))
	return math.Round(val*ratio) / ratio
}
