// internal/ledger/storage.go
package ledger

import (
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

var fileWriteMu sync.Mutex

var yearlyFileRegex = regexp.MustCompile(`^(\d{4})\.bean$`)

// AppendBatchTransactions 自动按年份拆分文件并追加写入
func AppendBatchTransactions(dataDir string, req *BatchTransactions, cfg Config, ctx RequestContext) error {
	yearlyTextMap := make(map[string]*strings.Builder)

	req.EnsureDefaults(cfg, ctx)

	// 1. 遍历写入常规交易行
	for _, tx := range req.Transactions {
		if err := tx.Validate(); err != nil {
			return err
		}

		targetPath := GetYearlyFilePath(dataDir, tx.Date)
		if _, exists := yearlyTextMap[targetPath]; !exists {
			yearlyTextMap[targetPath] = &strings.Builder{}
		}
		yearlyTextMap[targetPath].WriteString(tx.ToBeancountFormat())
	}

	for i := range req.BalanceAssertions {
		b := &req.BalanceAssertions[i]
		if err := b.Validate(); err != nil {
			slog.Warn("跳过无效资产断言", "err", err)
			continue
		}
		if b.Date == "" {
			b.Date = ctx.MessageTime.Format("2006-01-02")
		}

		targetPath := GetYearlyFilePath(dataDir, b.Date)
		if _, exists := yearlyTextMap[targetPath]; !exists {
			yearlyTextMap[targetPath] = &strings.Builder{}
		}
		yearlyTextMap[targetPath].WriteString(b.ToBeancountFormat(cfg))
	}

	// 3. 遍历年份 map，加锁串行追加写入对应的 .bean 文件，防止多用户并发写同一年度账本交错
	fileWriteMu.Lock()
	defer fileWriteMu.Unlock()

	for targetPath, builder := range yearlyTextMap {
		dir := filepath.Dir(targetPath)
		if err := os.MkdirAll(dir, 0755); err != nil {
			return fmt.Errorf("创建账本目录失败 [%s]: %w", dir, err)
		}

		file, err := os.OpenFile(targetPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0644)
		if err != nil {
			return fmt.Errorf("打开/创建账单文件失败 [%s]: %w", targetPath, err)
		}

		_, err = file.WriteString(builder.String())
		_ = file.Close()
		if err != nil {
			return fmt.Errorf("写入账单文件失败 [%s]: %w", targetPath, err)
		}
		slog.Info("成功追加账单/断言到文件", "path", targetPath)
	}

	return nil
}

// GetYearlyFilePath 辅助函数：根据交易日期推导年份文件路径
func GetYearlyFilePath(dataDir string, dateStr string) string {
	year := time.Now().Format("2006")
	parts := strings.Split(dateStr, "-")
	if len(parts) > 0 && len(parts[0]) == 4 {
		year = parts[0]
	}

	return filepath.Join(dataDir, fmt.Sprintf("%s.bean", year))
}

// ListYearlyFiles 枚举指定年份及以前的所有年度账本文件路径（按年份升序）
func ListYearlyFiles(dataDir string, maxYear int) ([]string, error) {
	entries, err := os.ReadDir(dataDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("read ledger dir error: %w", err)
	}

	var matchedNames []string
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		matches := yearlyFileRegex.FindStringSubmatch(name)
		if len(matches) < 2 {
			continue
		}
		year, err := strconv.Atoi(matches[1])
		if err != nil || year > maxYear {
			continue
		}
		matchedNames = append(matchedNames, name)
	}

	slices.Sort(matchedNames)

	paths := make([]string, 0, len(matchedNames))
	for _, name := range matchedNames {
		paths = append(paths, filepath.Join(dataDir, name))
	}
	return paths, nil
}
