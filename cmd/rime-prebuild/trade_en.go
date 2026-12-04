//go:build windows

package main

// 外贸英文词典补丁安装（2026-12-01，用户拍板"做"）：
// patches/moqi_trade_en.dict.yaml → <data>/en_dicts/moqi_trade_en.dict.yaml，
// 并挂进 melt_eng.dict.yaml 的 import_tables（en 之后）。
//
// 背景：上游 en.dict 是通用英语词表（google 两万词），外贸缩写、纺织/化工
// 材料名、物流术语不在其中——实测常用外贸词收录 33/36、行业术语/缩写 17/36，
// 缺词时候选只剩中文垃圾，只能靠回车原码上屏兜底。
//
// 构建期再对 en/en_ext 已有码去重（词表生成时已去过一次；上游更新后仍幂等）。
// 缩写大小写双录（MOQ/moq）：大写输入走 en_keep_filter 的英文意图闸门。
// 幂等：内容一致且已挂载则跳过。
import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

func installTradeEnglishDictPatch(dataDir string) error {
	src := filepath.Join("input_methods", "rime", "patches", "moqi_trade_en.dict.yaml")
	body, err := os.ReadFile(src)
	if err != nil {
		return err
	}

	// 现有英文码集合（en + en_ext），用于去重。
	existing := map[string]bool{}
	for _, name := range []string{"en.dict.yaml", "en_ext.dict.yaml"} {
		b, err := os.ReadFile(filepath.Join(dataDir, "en_dicts", name))
		if err != nil {
			continue
		}
		for _, ln := range strings.Split(string(b), "\n") {
			parts := strings.SplitN(ln, "\t", 2)
			if len(parts) == 2 && !strings.HasPrefix(ln, "#") {
				existing[strings.TrimSpace(parts[0])] = true
			}
		}
	}

	// 过滤：只保留 en/en_ext 里没有的词条；头部与非词条行原样保留。
	var out []string
	kept, dropped := 0, 0
	inBody := false
	for _, ln := range strings.Split(string(body), "\n") {
		ln = strings.TrimRight(ln, "\r")
		if strings.TrimSpace(ln) == "..." {
			inBody = true
			out = append(out, ln)
			continue
		}
		if inBody && !strings.HasPrefix(ln, "#") && strings.Contains(ln, "\t") {
			code := strings.TrimSpace(strings.SplitN(ln, "\t", 2)[0])
			if existing[code] {
				dropped++
				continue
			}
			kept++
		}
		out = append(out, ln)
	}
	filtered := strings.Join(out, "\n")

	dst := filepath.Join(dataDir, "en_dicts", "moqi_trade_en.dict.yaml")
	if cur, err := os.ReadFile(dst); err != nil || string(cur) != filtered {
		if err := os.WriteFile(dst, []byte(filtered), 0o644); err != nil {
			return err
		}
		fmt.Printf("[prebuild] trade-en dict installed (%d entries, %d duplicates dropped) -> %s\n", kept, dropped, dst)
	}

	// 挂 import_tables：锚在 "- en_dicts/en" 之后。
	dictPath := filepath.Join(dataDir, "melt_eng.dict.yaml")
	dictBody, err := os.ReadFile(dictPath)
	if err != nil {
		return err
	}
	const marker = "en_dicts/moqi_trade_en"
	if strings.Contains(string(dictBody), marker) {
		return nil
	}
	lines := strings.Split(string(dictBody), "\n")
	inserted := false
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if !strings.HasPrefix(trimmed, "- en_dicts/en") || strings.Contains(trimmed, "_ext") {
			continue
		}
		indent := line[:len(line)-len(strings.TrimLeft(line, " \t"))]
		lines[i] = line + "\n" + indent + "- en_dicts/moqi_trade_en   # 外贸英文补丁（moqi 打包期合入：单证/物流/纺织/化工/缩写）"
		inserted = true
		break
	}
	if !inserted {
		return fmt.Errorf("melt_eng.dict.yaml: import anchor %q not found", "- en_dicts/en")
	}
	fmt.Printf("[prebuild] trade-en dict hooked into melt_eng import_tables\n")
	return os.WriteFile(dictPath, []byte(strings.Join(lines, "\n")), 0o644)
}
