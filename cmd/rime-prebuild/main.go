//go:build windows

// rime-prebuild 预编译 Rime 词库（消除用户首键等待）。
//
// 全新用户目录第一次按键时，librime 要现场编译全部 yaml 词库（约 10 分钟，
// 用户表现为"装完第一次按键卡几分钟"）。librime 的 PrebuiltDataDir 机制：
// <data>/build/ 里已有编译好的 .table.bin/.prism.bin 时，部署只做校验拷贝。
//
// 本工具在打包阶段把词库编译一遍，产物放回 <data>/build/ 随安装包分发：
//
//	go run ./cmd/rime-prebuild -data <打包后的 input_methods/rime/data>
//
// 目录布局要求：rime.dll 在 data 的上级目录（与 server 运行时一致）。
package main

import (
	"io/fs"
	"strings"

	"flag"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"

	"github.com/gaboolic/moqi-ime/input_methods/rime"
)

func main() {
	dataDir := flag.String("data", "", "packaged rime shared data dir (input_methods/rime/data)")
	patchSet := flag.String("patch-set", "all", "patches to apply: all|bugfix|bigram|none")
	deploy := flag.Bool("deploy", true, "run deploy after patches (-deploy=false to only patch files)")
	flag.Parse()
	if *dataDir == "" {
		fmt.Fprintln(os.Stderr, "missing required flag: -data")
		os.Exit(2)
	}
	cleanupStaleWorkspaces()

	apply := func(set string) bool { return *patchSet == "all" || *patchSet == set }

	// 包体精简（2026-11-04）：tencent 词库在 import_tables 里已注释，essay.txt
	// 无任何运行时引用，二者只增加安装包体积。
	if err := patchRemoveUnusedData(*dataDir); err != nil {
		log.Printf("清理未使用数据失败，继续打包: %v", err)
	}

	if apply("bugfix") {
		if err := patchSlashDirectCommit(*dataDir); err != nil {
			log.Printf("斜杠直通补丁失败（继续）: %v", err)
		}
		if err := patchCandidateMarksLua(*dataDir); err != nil {
			log.Printf("候选标记 lua 改写失败（继续）: %v", err)
		}
		if err := patchDisableRadicalLookup(*dataDir); err != nil {
			log.Printf("特殊模式禁用补丁失败（继续）: %v", err)
		}
		if err := patchPageSizeDefault(*dataDir); err != nil {
			log.Printf("候选数默认值对齐失败（继续）: %v", err)
		}
		if err := installPlainNumberProcessor(*dataDir); err != nil {
			log.Printf("数字直通处理器安装失败（继续）: %v", err)
		}
		if err := installRareDemoteFilter(*dataDir); err != nil {
			log.Printf("生僻字降位过滤器安装失败（继续）: %v", err)
		}
		if err := installCalculatorGuard(*dataDir); err != nil {
			log.Printf("计算器守卫补丁失败（继续）: %v", err)
		}
		if err := installContextReorder(*dataDir); err != nil {
			log.Printf("跨提交上下文调频安装失败（继续）: %v", err)
		}
		if err := installEnSpacer(*dataDir); err != nil {
			log.Printf("英文自动空格安装失败（继续）: %v", err)
		}
		if err := installEnKeepFilter(*dataDir); err != nil {
			log.Printf("英文词保位过滤器安装失败（继续）: %v", err)
		}
		if err := patchEnSpacerSaveOption(*dataDir); err != nil {
			log.Printf("en_spacer 开关记忆失败（继续）: %v", err)
		}
		if err := patchSyllablePrefixAbbrev(*dataDir); err != nil {
			log.Printf("音节前缀规则补丁失败（继续）: %v", err)
		}
	}
	if apply("bigram") {
		if err := mergeJianpinPatch(*dataDir); err != nil {
			log.Printf("简拼补丁合并失败（继续预编译）: %v", err)
		}
		if err := mergeBigramDictPatch(*dataDir); err != nil {
			log.Printf("bigram 补充词典合入失败（继续预编译）: %v", err)
		}
		if err := mergeColloquialDictPatch(*dataDir); err != nil {
			log.Printf("口语词典补丁合入失败（继续预编译）: %v", err)
		}
		if err := mergeProperNounsDictPatch(*dataDir); err != nil {
			log.Printf("专名词典补丁合入失败（继续预编译）: %v", err)
		}
		if err := mergeHonorificsDictPatch(*dataDir); err != nil {
			log.Printf("称呼词典补丁合入失败（继续预编译）: %v", err)
		}
		if err := mergeUserDictPatch(*dataDir); err != nil {
			log.Printf("用户积累词库补丁合入失败（继续预编译）: %v", err)
		}
		if err := mergePlaceWeightPatch(*dataDir); err != nil {
			log.Printf("地名权重提升补丁失败（继续预编译）: %v", err)
		}
		if err := installTradeEnglishDictPatch(*dataDir); err != nil {
			log.Printf("外贸英文词典补丁失败（继续预编译）: %v", err)
		}
		if err := patchDemoteJunk(*dataDir); err != nil {
			log.Printf("速朽热词降权失败（继续预编译）: %v", err)
		}
	}
	if *patchSet == "all" {
		if err := patchDefaultShiftR(*dataDir); err != nil {
			log.Printf("右 Shift 配置对齐失败（继续预编译）: %v", err)
		}
		if err := patchSwitcherHotkey(*dataDir); err != nil {
			log.Printf("方案选单快捷键补丁失败（继续预编译）: %v", err)
		}
		if err := patchMeltEngT9Include(*dataDir); err != nil {
			log.Printf("melt_eng_t9 include 收窄失败（继续预编译）: %v", err)
		}
	}
	// 全部补丁落盘后、部署开始前，把 yaml 源文件 mtime 向下截到偶数秒
	// （根因见 normalizeYamlMtimes：librime 秒级 == 比对 + Inno 2 秒粒度取整，不截齐则装机后必判 source file changed、首切逐个重编）。
	if err := normalizeYamlMtimes(*dataDir); err != nil {
		log.Printf("yaml 时间戳对齐失败（继续预编译）: %v", err)
	}
	if !*deploy {
		return
	}

	tmp, err := os.MkdirTemp("", "moqi-rime-prebuild-*")
	if err != nil {
		log.Fatalf("create temp user dir: %v", err)
	}
	defer removeDirAfterExit(tmp)

	start := time.Now()
	if !rime.RimeInit(*dataDir, tmp, "MoqiIM", "prebuild", true) {
		log.Fatal("RimeInit failed")
	}
	rime.JoinMaintenanceThread()
	rime.Finalize()
	fmt.Printf("deploy done in %s\n", time.Since(start))

	src := filepath.Join(tmp, "build")
	dst := filepath.Join(*dataDir, "build")
	if err := copyTree(src, dst); err != nil {
		log.Fatalf("copy build artifacts: %v", err)
	}
	fmt.Printf("prebuilt artifacts installed to %s\n", dst)
}

// removeDirAfterExit 起一个分离的 cmd 进程，等约 7 秒（本进程退出、glog
// 与引擎 mmap 的句柄全部释放；实测进程退出有数十秒级滞后，2 秒窗口会删
// 早了）后 rmdir 整个工作区。进程内 RemoveAll 删不动自己打开的日志文件。
// 设 MOQI_PREBUILD_KEEP_WORKSPACE=1 可保留工作区供排查。
func removeDirAfterExit(dir string) {
	if dir == "" || os.Getenv("MOQI_PREBUILD_KEEP_WORKSPACE") != "" {
		return
	}
	del := exec.Command("cmd", "/c", "ping -n 8 127.0.0.1 >nul & rmdir /s /q \""+dir+"\"")
	// CREATE_NO_WINDOW（0x08000000）：给 cmd 一个隐藏控制台。先前用的
	// DETACHED_PROCESS（0x8）实测藏不住——打包时用户会看到 ping -n 的
	// 终端窗口闪出来（2026-11-22 用户实报）。
	const createNoWindow = 0x08000000 // CREATE_NO_WINDOW（syscall 包未导出该常量）
	del.SysProcAttr = &syscall.SysProcAttr{CreationFlags: createNoWindow}
	if err := del.Start(); err != nil {
		_ = os.RemoveAll(dir) // 分离进程起不来时退回进程内尽力删除
	}
}

// cleanupStaleWorkspaces 清扫 %TEMP% 里超过 1 小时的本工具残留工作区
// （延迟 rmdir 失败或进程被杀时的自愈）。1 小时年龄门槛避免误删并发运行
// 的另一实例刚建的工作区。
func cleanupStaleWorkspaces() {
	pattern := filepath.Join(os.TempDir(), "moqi-rime-prebuild-*")
	entries, err := filepath.Glob(pattern)
	if err != nil {
		return
	}
	cutoff := time.Now().Add(-time.Hour)
	for _, entry := range entries {
		if fi, err := os.Stat(entry); err != nil || fi.ModTime().After(cutoff) {
			continue
		}
		_ = os.RemoveAll(entry)
	}
}

func copyTree(src, dst string) error {
	entries, err := os.ReadDir(src)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dst, 0o755); err != nil {
		return err
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		body, err := os.ReadFile(filepath.Join(src, e.Name()))
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dst, e.Name()), body, 0o644); err != nil {
			return err
		}
	}
	return nil
}

// patchRemoveUnusedData 删除不参与产品的上游素材：
//   - cn_dicts/tencent.dict.yaml：import_tables 中已注释，不参与编译；
//   - essay.txt：上游仅注释提及，无运行时引用。
func patchRemoveUnusedData(dataDir string) error {
	unused := []string{
		filepath.Join(dataDir, "cn_dicts", "tencent.dict.yaml"),
		filepath.Join(dataDir, "essay.txt"),
	}
	removed := 0
	for _, path := range unused {
		if err := os.Remove(path); err == nil {
			removed++
		} else if !os.IsNotExist(err) {
			return err
		}
	}
	if removed > 0 {
		fmt.Printf("[prebuild] removed %d unused data file(s)\n", removed)
	}
	return nil
}

// patchDefaultShiftR 把打包数据 default.yaml 里 ascii_composer/switch_key
// 的 Shift_R 从上游默认 noop 对齐为 commit_code（与 Shift_L 一致）。
// 引擎按 Shift 释放事件的键身份查 switch_key 表：右 Shift 若为 noop，
// 无论后端判别多准确都无法切换中英。上游子模块指向原作者仓库，不便
// 直接改，故在打包期统一改写。幂等：已是目标值则原样返回。
func patchDefaultShiftR(dataDir string) error {
	path := filepath.Join(dataDir, "default.yaml")
	body, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	lines := strings.Split(string(body), "\n")
	patched := false
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if !strings.HasPrefix(trimmed, "Shift_R:") {
			continue
		}
		value := trimmed[len("Shift_R:"):]
		if idx := strings.Index(value, "#"); idx >= 0 {
			value = value[:idx]
		}
		if strings.TrimSpace(value) != "noop" {
			break // 已是目标值（或被用户改过非 noop 的动作），不动
		}
		comment := ""
		if idx := strings.Index(line, "#"); idx >= 0 {
			comment = " " + strings.TrimSpace(line[idx:])
		}
		indent := line[:len(line)-len(strings.TrimLeft(line, " \t"))]
		lines[i] = indent + "Shift_R: commit_code" + comment
		patched = true
		break // switch_key 下只有一个 Shift_R
	}
	if !patched {
		return nil
	}
	return os.WriteFile(path, []byte(strings.Join(lines, "\n")), 0o644)
}

// patchSlashDirectCommit 让斜线 '/' 直接上屏半角原样（用户要求：不进任何
// 输入模式、不变全角、不弹菜单，按键即出）。
// 三处联动，缺一不可：
//  1. default.yaml punctuator half/full_shape 的 '/' 从复选菜单 [ ／, ÷ ]
//     改为单值 '/'（rime 语义：单值标点立即上屏）；
//  2. schema speller/alphabet 摘掉 '/'——否则 speller 先把 '/' 吸进组字框，
//     标点处理器永远接管不到该键；
//  3. recognizer/patterns/punct 覆写为 "$^"（'/xx' 符号查表模式彻底关闭，
//     在 patchDisableRadicalLookup 里做）。
//
// 组字框有待选内容时的标准标点语义保持：先上屏组字内容（有效拼音转汉字、
// 无候选字母串按原文），再立即输出 '/'。幂等：已是目标形态则跳过。
func patchSlashDirectCommit(dataDir string) error {
	path := filepath.Join(dataDir, "default.yaml")
	body, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	lines := strings.Split(string(body), "\n")
	patched := 0
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if !strings.HasPrefix(trimmed, "'/' :") {
			continue
		}
		value := strings.TrimSpace(trimmed[len("'/' :"):])
		if !strings.HasPrefix(value, "[") {
			continue // 已是单值（直接上屏）或用户自定义，不动
		}
		indent := line[:len(line)-len(strings.TrimLeft(line, " \t"))]
		lines[i] = indent + "'/' : /"
		patched++
	}
	if patched > 0 {
		fmt.Printf("[prebuild] slash direct-commit patched %d mapping(s) in default.yaml\n", patched)
		if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")), 0o644); err != nil {
			return err
		}
	}

	// alphabet 摘 '/'
	schemaPath := filepath.Join(dataDir, "rime_frost.schema.yaml")
	schema, err := os.ReadFile(schemaPath)
	if err != nil {
		return err
	}
	schemaLines := strings.Split(string(schema), "\n")
	for i, line := range schemaLines {
		trimmed := strings.TrimSpace(line)
		if !strings.HasPrefix(trimmed, "alphabet:") {
			continue
		}
		value := strings.TrimSpace(trimmed[len("alphabet:"):])
		if !strings.HasSuffix(value, "/") {
			continue
		}
		indent := line[:len(line)-len(strings.TrimLeft(line, " \t"))]
		schemaLines[i] = indent + "alphabet: " + strings.TrimSuffix(value, "/") + "  # '/' 已移除（直通上屏，prebuild 对齐）"
		patched++
	}
	if strings.Join(schemaLines, "\n") != string(schema) {
		if err := os.WriteFile(schemaPath, []byte(strings.Join(schemaLines, "\n")), 0o644); err != nil {
			return err
		}
	}
	if patched == 0 {
		return nil
	}
	return nil
}

// patchCandidateMarksLua 重写打包数据的 lua/is_in_user_dict.lua：
// 上游给用户词加 * 、整句候选加 ∞ 的自造标记对普通用户是视觉噪声
// （用户实报）。改为默认不加标记，仅当 schema 配置 debug/show_candidate_marks
// 为 true（由 Go 侧在 MoqiLauncher 日志档=debug/trace 时下发）才显示，
// 供排查用户词典/组句来源时用。幂等：lua 已含新标记头则跳过。
func patchCandidateMarksLua(dataDir string) error {
	path := filepath.Join(dataDir, "lua", "is_in_user_dict.lua")
	body, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	const head = "-- moqi-prebuild: 标记仅调试配置显示（debug/show_candidate_marks）"
	if strings.Contains(string(body), head) {
		return nil
	}
	replacement := head + `
-- 默认不显示 * / ∞ 标记；调试档（Go 侧下发 show_candidate_marks）恢复上游行为。
local M = {}

function M.init(env)
    local config = env.engine.schema.config
    M.show_marks = config:get_bool("debug/show_candidate_marks") or false
end

function M.func(input, env)
    if not M.show_marks then
        for cand in input:iter() do
            yield(cand)
        end
        return
    end
    for cand in input:iter() do
        if cand.type == "user_phrase" then
            cand.comment = '*'
        end
        if cand.type == 'sentence' then
            cand.comment = '∞'
        end
        yield(cand)
    end
end

return M
`
	return os.WriteFile(path, []byte(replacement), 0o644)
}

// patchPageSizeDefault 把 default.yaml 的 menu/page_size 从上游默认 8 对齐为 9。
// 根因：界面"候选字数量"默认 9（可选 3/5/7/9），引擎分页来自打包数据
// page_size: 8；两个默认值只在用户手动改设置时才同步，首次安装即出现
// "设置 9 实显 8"。UI 从不提供 8 选项，8 是永远够不到的死值，直接对齐。
func patchPageSizeDefault(dataDir string) error {
	path := filepath.Join(dataDir, "default.yaml")
	body, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	lines := strings.Split(string(body), "\n")
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if !strings.HasPrefix(trimmed, "page_size:") {
			continue
		}
		value := strings.TrimSpace(strings.TrimPrefix(trimmed, "page_size:"))
		if idx := strings.Index(value, "#"); idx >= 0 {
			value = strings.TrimSpace(value[:idx])
		}
		if value != "8" {
			return nil // 已对齐或用户自定义，不动
		}
		indent := line[:len(line)-len(strings.TrimLeft(line, " \t"))]
		lines[i] = indent + "page_size: 9  # 候选词个数（与界面默认对齐，prebuild）"
		fmt.Printf("[prebuild] menu/page_size aligned 8 -> 9\n")
		return os.WriteFile(path, []byte(strings.Join(lines, "\n")), 0o644)
	}
	return nil
}



// installPlainNumberProcessor 安装"数字/小数点直通上屏"的 Lua 处理器，
// 并挂进 frost 系 schema 的 engine/processors（ascii_composer 之后）。
//
// 背景（用户实报）：按 "4." 光标停在 "." 上、数字 4 被吞。根因是
// speller/alphabet 不含数字，数字键既进不了组字框也没有 punctuator 规则，
// 引擎直接丢弃；"." 则被 punctuator 收进组字框，要按空格才上屏。
// 处理器把"无组字时的数字"和"紧跟数字的小数点"直接上屏，对齐微软拼音；
// 组字中（有拼音/有候选）的数字仍由 selector 选候选，不影响选字。
//
// 幂等：lua 内容一致且 schema 已挂载时不动。
func installPlainNumberProcessor(dataDir string) error {
	src := filepath.Join("input_methods", "rime", "patches", "moqi_plain_number.lua")
	body, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	dst := filepath.Join(dataDir, "lua", "moqi_plain_number.lua")
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	if cur, err := os.ReadFile(dst); err != nil || string(cur) != string(body) {
		if err := os.WriteFile(dst, body, 0o644); err != nil {
			return err
		}
		fmt.Printf("[prebuild] plain-number lua installed -> %s\n", dst)
	}

	entries, err := os.ReadDir(dataDir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasPrefix(name, "rime_frost") || !strings.HasSuffix(name, ".schema.yaml") {
			continue
		}
		if strings.Contains(strings.ToLower(name), "t9") {
			continue // T9 数字九宫格：数字是输入，不能接管
		}
		path := filepath.Join(dataDir, name)
		body, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		text := string(body)
		if strings.Contains(text, "lua_processor@*moqi_plain_number") {
			continue // 已挂载
		}
		lines := strings.Split(text, "\n")
		idx := -1
		for i, line := range lines {
			trimmed := strings.TrimSpace(line)
			if trimmed == "- ascii_composer" {
				if idx >= 0 {
					idx = -1 // 出现多处，放弃自动挂载
					break
				}
				idx = i
			}
		}
		if idx < 0 {
			fmt.Printf("[prebuild] skip %s (no unique ascii_composer anchor)\n", name)
			continue
		}
		indent := lines[idx][:len(lines[idx])-len(strings.TrimLeft(lines[idx], " \t"))]
		inserted := append([]string{}, lines[:idx+1]...)
		inserted = append(inserted, indent+"- lua_processor@*moqi_plain_number   # 数字/小数点直通上屏（prebuild）")
		inserted = append(inserted, lines[idx+1:]...)
		if err := os.WriteFile(path, []byte(strings.Join(inserted, "\n")), 0o644); err != nil {
			return err
		}
		fmt.Printf("[prebuild] plain-number processor hooked into %s\n", name)
	}
	return nil
}

// patchSwitcherHotkey 清空 default.yaml 的方案选单快捷键（hotkeys: []）。
// 根因：Control+grave 劫持 VS/VSCode 的集成终端快捷键 Ctrl+`；换绑 F4 又
// 撞 Total Commander。方案选单没有无冲突的全局键可用，产品形态上切换走
// 托盘菜单"切换方案集"（保留），快捷键一律不提供。
// 幂等：hotkeys 已为空列表则跳过。
func patchSwitcherHotkey(dataDir string) error {
	path := filepath.Join(dataDir, "default.yaml")
	body, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	lines := strings.Split(string(body), "\n")
	hotkeysIdx := -1
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if !strings.HasPrefix(trimmed, "hotkeys:") {
			continue
		}
		// 只动 switcher 下的 hotkeys（default.yaml 里该键唯一，仍校验缩进
		// 归属：switcher: 行之后、下一个同级键之前）。
		for j := i - 1; j >= 0; j-- {
			if strings.HasPrefix(lines[j], "switcher:") {
				hotkeysIdx = i
				break
			}
			trimmedJ := strings.TrimRight(lines[j], " \t")
			if trimmedJ != "" && !strings.HasPrefix(trimmedJ, "#") && !strings.HasPrefix(trimmedJ, " ") && !strings.HasPrefix(trimmedJ, "\t") {
				break // 到达上一个同级键，说明不在 switcher 块内
			}
		}
		if hotkeysIdx >= 0 {
			break
		}
	}
	if hotkeysIdx < 0 {
		return nil
	}
	// 已是空列表（hotkeys: []）：幂等出口。
	if strings.TrimSpace(strings.SplitN(strings.TrimSpace(lines[hotkeysIdx]), "#", 2)[0]) == "hotkeys: []" {
		return nil
	}
	// 找到 hotkeys 块的缩进与列表项范围。
	indent := lines[hotkeysIdx][:len(lines[hotkeysIdx])-len(strings.TrimLeft(lines[hotkeysIdx], " \t"))]
	end := hotkeysIdx + 1
	for ; end < len(lines); end++ {
		trimmed := strings.TrimSpace(lines[end])
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue // 空行/注释行不算块结束，但也不搬运
		}
		if strings.HasPrefix(lines[end], indent+"  ") || strings.HasPrefix(lines[end], indent+"\t") {
			continue // 列表项或其后续行
		}
		break
	}
	// 替换为空列表：hotkeys: []，丢弃 grave/F4 行；紧邻的纯注释行一并
	// 删除（避免留下无主的 "# - Alt+grave"）。后续块（save_options）
	// 原样保留。
	replacement := indent + "hotkeys: []  # 不提供全局快捷键（与常用软件冲突），切换走托盘菜单（prebuild）"
	newLines := append([]string{}, lines[:hotkeysIdx]...)
	newLines = append(newLines, replacement)
	// 找下一个实质内容行（跳过空行与紧邻注释）
	k := end
	for k < len(lines) {
		trimmed := strings.TrimSpace(lines[k])
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			k++
			continue
		}
		break
	}
	newLines = append(newLines, lines[k:]...)
	fmt.Printf("[prebuild] switcher hotkeys cleared (no global hotkey)\n")
	return os.WriteFile(path, []byte(strings.Join(newLines, "\n")), 0o644)
}

// patchMeltEngT9Include 把 melt_eng_t9.schema.yaml 的整树 include 收窄到
// engine 段。根因：__include: melt_eng.schema.yaml:/ 拉入整棵 melt_eng 树，
// 而 melt_eng 自身又有本文件内的 algebra include 链；librime
// HasCircularDependencies 对同资源多次展开按前缀匹配误判为循环依赖
// （config_compiler.cc:527 刷屏），每次部署对 melt_eng/radical_pinyin 反复
// 重试，单 schema 3~7 秒——装机后首切 ~10-24s 的主体（探针实测 config 编译
// 17.4s / deploy 17.6s）。t9 自带 schema/translator/speller 覆盖，缺的只有
// engine 骨架，收窄到 /engine 后环断、t9 语义不变。
// 幂等：已是 /engine 则跳过。
func patchMeltEngT9Include(dataDir string) error {
	path := filepath.Join(dataDir, "melt_eng_t9.schema.yaml")
	body, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	// 只匹配行尾是 ":/" 的整树引用，天然幂等（/engine 行不会被再匹配）。
	const oldLine = "__include: melt_eng.schema.yaml:/\n"
	const newLine = "__include: melt_eng.schema.yaml:/engine\n"
	if !strings.Contains(string(body), oldLine) {
		return nil
	}
	patched := strings.Replace(string(body), oldLine, newLine, 1)
	fmt.Printf("[prebuild] melt_eng_t9 include narrowed to /engine (breaks deploy loop)\n")
	return os.WriteFile(path, []byte(patched), 0o644)
}

// patchDisableRadicalLookup 默认禁用全部字母/符号触发的特殊模式（对齐微软
// 拼音设计原则：特殊模式用 Shift+字母触发、有开关、默认禁用；用户反馈
// 输入 u 稍停顿就误入〔拆字〕，直接字母触发违反打字预期）。
// 覆写的识别模式（值改为 "$^" 永不匹配）：
//   - radical_lookup  "^u[a-z]+$"   部件拆字反查（u）
//   - punct          "^/..."        符号查表（/，与斜杠直通配套）
//   - calculator     "^[Vv].*$"     计算器（连小写 v 都劫持）
//   - unicode        "^U[a-f0-9]+"  Unicode 输入（U）
//   - number         "^R[0-9]+..."  数字金额大写（R）
//   - gregorian_to_lunar "^N..."    公历转农历（N）
//
// 同时删除 engine/segmentors 的 affix_segmentor@radical_lookup 挂载（双保险）。
// 恢复任一模式：用户目录 rime_frost.custom.yaml 里 patch 对应 recognizer
// 模式回原值即可（即开关）。后续待办：产品设置界面开关 + Shift+字母触发。
// 大写字母参与英文造句（nihaoASDFzaijian）不是特殊模式，不受影响；
// email/url/underscore 识别保留（让 google.com 不被句号打断）。
// 幂等：值已是目标形态则跳过。
func patchDisableRadicalLookup(dataDir string) error {
	path := filepath.Join(dataDir, "rime_frost.schema.yaml")
	body, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	const never = "\"$^\""
	disableKeys := map[string]bool{
		"punct": true, "radical_lookup": true, "calculator": true,
		"unicode": true, "number": true, "gregorian_to_lunar": true,
	}
	lines := strings.Split(string(body), "\n")
	patched := 0
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		key := trimmed
		if idx := strings.Index(key, ":"); idx >= 0 {
			key = key[:idx]
		}
		if !disableKeys[key] {
			// engine/segmentors 的拆字挂载一并移除
			if strings.HasPrefix(trimmed, "- affix_segmentor@radical_lookup") && line != "" {
				lines[i] = ""
				patched++
			}
			continue
		}
		// 只认带引号正则值的识别模式行；schema 里另有同名配置段
		// （radical_lookup: 后跟 tag/dictionary/prefix 的 map），值列为空，不能动
		value := strings.TrimSpace(trimmed[len(key)+1:])
		if !strings.HasPrefix(value, "\"") {
			continue
		}
		if strings.Contains(line, never) {
			continue // 已禁用
		}
		indent := line[:len(line)-len(strings.TrimLeft(line, " \t"))]
		lines[i] = indent + key + ": " + never + "  # 默认禁用（prebuild；恢复方法见 rime-prebuild/main.go）"
		patched++
	}
	if patched == 0 {
		return nil
	}
	fmt.Printf("[prebuild] special-mode patterns disabled in rime_frost.schema.yaml (%d edit(s))\n", patched)
	return os.WriteFile(path, []byte(strings.Join(lines, "\n")), 0o644)
}

// installRareDemoteFilter 安装生僻字降位 lua 过滤器并挂到 rime_frost 全系
// schema 的 filters 链尾（uniquifier 之后）。
// 背景：上游默认挂载 41448/GB18030-2022 字表（2026-06 起随子模块进包），
// fe/tin/bun/won/den 等输入被精确音节匹配的 Ext-A/B+ 生僻字霸占首名，
// 且这些字走系统后备字体渲染、字号巨大（2026-10-22 用户实报，bug-list #7/#9）。
// 用户拍板：不能完全关（椑/𫸴 要能打出来），降优先级、翻页可达。
// 判据与实现见 patches/moqi_rare_demote.lua；幂等：内容一致且已挂载则跳过。
func installRareDemoteFilter(dataDir string) error {
	src := filepath.Join("input_methods", "rime", "patches", "moqi_rare_demote.lua")
	body, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	dst := filepath.Join(dataDir, "lua", "moqi_rare_demote.lua")
	if cur, err := os.ReadFile(dst); err != nil || string(cur) != string(body) {
		if err := os.WriteFile(dst, body, 0o644); err != nil {
			return err
		}
		fmt.Printf("[prebuild] rare-demote lua installed -> %s\n", dst)
	}
	const marker = "lua_filter@*moqi_rare_demote"
	const anchor = "- uniquifier"
	matches, _ := filepath.Glob(filepath.Join(dataDir, "rime_frost*.schema.yaml"))
	patched := 0
	for _, schema := range matches {
		b, err := os.ReadFile(schema)
		if err != nil || !strings.Contains(string(b), anchor) || strings.Contains(string(b), marker) {
			continue
		}
		lines := strings.Split(string(b), "\n")
		for i, line := range lines {
			// 行尾普遍带注释（"- uniquifier  # 去重"），按前缀匹配
			if !strings.HasPrefix(strings.TrimSpace(line), anchor) {
				continue
			}
			indent := line[:len(line)-len(strings.TrimLeft(line, " \t"))]
			lines[i] = line + "\n" + indent + "- lua_filter@*moqi_rare_demote   # 生僻字降位（moqi 打包期；翻页可达）"
			patched++
			break
		}
		if err := os.WriteFile(schema, []byte(strings.Join(lines, "\n")), 0o644); err != nil {
			return err
		}
	}
	if patched > 0 {
		fmt.Printf("[prebuild] rare-demote filter hooked into %d schema(s)\n", patched)
	}
	return nil
}

// installCalculatorGuard 整文件替换 calculator.lua（2026-11-07）：
// trigger 配置缺省 'V' 且 init 自动补小写 'v'，任何 v 开头长度>=3 的普通
// 拼音输入（vuole/vhulaide…）被当算式送 load()，纯字母式求值为 nil，
// Candidate(text=nil) 让 LuaTranslation 每键报 "bad argument #5 (string
// expected, got nil)"——产品里日常 v 开头输入每次会话都会落一个 glog
// ERROR 文件（eval 复现链见 62 §十九）。补丁=算式须含数字+result nil
// 守卫；代价 vpi 类字母常量失效（注释见 patches/calculator.lua 头部）。
// calculator 上游已挂载，无需改 schema；幂等：内容一致跳过。
func installCalculatorGuard(dataDir string) error {
	src := filepath.Join("input_methods", "rime", "patches", "calculator.lua")
	body, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	dst := filepath.Join(dataDir, "lua", "calculator.lua")
	if cur, err := os.ReadFile(dst); err == nil && string(cur) == string(body) {
		return nil
	}
	if err := os.WriteFile(dst, body, 0o644); err != nil {
		return err
	}
	fmt.Printf("[prebuild] calculator guard installed -> %s\n", dst)
	return nil
}

// installContextReorder 安装跨提交上下文调频（2026-11-05 PoC 定稿）：
// 拷 patches/context_reorder.lua → <data>/lua/，并把
//   processors 链尾(express_editor 之后)挂 lua_processor@*context_reorder*P
//   filters   链尾(moqi_rare_demote 之后)挂 lua_filter@*context_reorder*F
// 机制：P 在真实上屏时学 1/2-Gram(prev→word) 入独立 userdb
// context_reorder.userdb；F 在有上文时对同码候选组前 50 项按学习计数重排。
// 引擎级验收(42-交接)：F Δ_ctx +79.8 / M 混拼 +85.1，守卫零回归。
// 幂等：lua 内容一致且两处 marker 已挂载则跳过。
func installContextReorder(dataDir string) error {
	src := filepath.Join("input_methods", "rime", "patches", "context_reorder.lua")
	body, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	dst := filepath.Join(dataDir, "lua", "context_reorder.lua")
	if cur, err := os.ReadFile(dst); err != nil || string(cur) != string(body) {
		if err := os.WriteFile(dst, body, 0o644); err != nil {
			return err
		}
		fmt.Printf("[prebuild] context-reorder lua installed -> %s\n", dst)
	}
	const procMarker = "lua_processor@*context_reorder*P"
	const procAnchor = "- express_editor"
	const filtMarker = "lua_filter@*context_reorder*F"
	const filtAnchor = "- lua_filter@*moqi_rare_demote"
	matches, _ := filepath.Glob(filepath.Join(dataDir, "rime_frost*.schema.yaml"))
	procPatched, filtPatched := 0, 0
	for _, schema := range matches {
		b, err := os.ReadFile(schema)
		if err != nil {
			continue
		}
		text := string(b)
		if strings.Contains(text, procMarker) && strings.Contains(text, filtMarker) {
			continue
		}
		lines := strings.Split(text, "\n")
		dirty := false
		// 过滤器锚点兜底：rare_demote 行缺失（该补丁失败/被裁）时退挂 uniquifier 后
		useUniquifierAnchor := !strings.Contains(text, filtAnchor)
		for i, line := range lines {
			trimmed := strings.TrimSpace(line)
			if !strings.Contains(text, procMarker) && strings.HasPrefix(trimmed, procAnchor) {
				indent := line[:len(line)-len(strings.TrimLeft(line, " \t"))]
				lines[i] = line + "\n" + indent + "- " + procMarker + "  # 跨提交上下文学习（moqi 打包期；42-交接 PoC）"
				procPatched++
				dirty = true
			}
			filtHit := strings.HasPrefix(trimmed, filtAnchor) ||
				(useUniquifierAnchor && strings.HasPrefix(trimmed, "- uniquifier"))
			if !strings.Contains(text, filtMarker) && filtHit {
				indent := line[:len(line)-len(strings.TrimLeft(line, " \t"))]
				lines[i] = line + "\n" + indent + "- " + filtMarker + "  # 跨提交上下文调频（moqi 打包期；42-交接 PoC）"
				filtPatched++
				dirty = true
			}
		}
		if !dirty {
			continue
		}
		if err := os.WriteFile(schema, []byte(strings.Join(lines, "\n")), 0o644); err != nil {
			return err
		}
	}
	if procPatched > 0 || filtPatched > 0 {
		fmt.Printf("[prebuild] context-reorder hooked: processors=%d filters=%d schema(s)\n", procPatched, filtPatched)
	}
	return nil
}

// patchSyllablePrefixAbbrev 在 rime_frost.schema.yaml 的 speller/algebra 追加：
//  1. 「两字母起的音节前缀」abbrev 规则——未完成拼音（fe/tin/zhon…）给出
//     前缀音节的汉字候选（fe→费/分/风/飞，学手机输入法，2026-10-22 用户拍板）；
//  2. erase 掉生僻字表带来的 21 个非标音节（fe/tin/bun/wong…）——它们让
//     生僻字（𫸴/𬽞/𡎛/𥥈）的 canonical 拼写占住组字节点，前缀候选出不来
//     （机理同上游 erase/^m$/：取消独占、响应超级简拼）。这些音节无任何
//     常用字，erase 后对应生僻字不可直接输入（` 反查仍可达），换取 fe→费
//     的正常体验——2026-10-22 用户拍板优先正常体验。
// 用 abbrev 而非 derive：abbrev 拼写质量低于完整音节，不改变完整拼音排序；
// 前缀在多音节组字里只可能出现在输入末尾，完整拼音口径结构上不受影响。
// 前缀规则的 [a-z]+（而非 *）防止把被 erase 的两字母音节再生成出来。
// 幂等：标记行已存在则跳过。
func patchSyllablePrefixAbbrev(dataDir string) error {
	path := filepath.Join(dataDir, "rime_frost.schema.yaml")
	body, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	const marker = "moqi-prebuild: syllable-prefix abbrev + poison-syllable erase"
	if strings.Contains(string(body), marker) {
		return nil
	}
	const anchor = "- abbrev/^([zcs]h).+$/"
	idx := strings.Index(string(body), anchor)
	if idx < 0 {
		return fmt.Errorf("rime_frost.schema.yaml: abbrev anchor not found")
	}
	lineEnd := strings.IndexByte(string(body)[idx:], '\n')
	if lineEnd < 0 {
		return fmt.Errorf("rime_frost.schema.yaml: unexpected EOF")
	}
	indent := "    "
	insert := "\n" +
		indent + "### moqi-prebuild: syllable-prefix abbrev + poison-syllable erase\n" +
		indent + "- erase/^(bong|bun|eh|fe|fiao|fong|kiu|lvan|nia|nun|pia|piang|pv|sei|sua|ten|tin|wong|yai|zhei|ziang)$/  # 非标音节取消独占（生僻字表带进来的，无常用字）\n" +
		indent + "- abbrev/^([a-z]{2})[a-z]+$/$1/\n" +
		indent + "- abbrev/^([a-z]{3})[a-z]+$/$1/\n" +
		indent + "- abbrev/^([a-z]{4})[a-z]+$/$1/\n" +
		indent + "- abbrev/^([a-z]{5})[a-z]+$/$1/"
	out := string(body)[:idx+lineEnd] + insert + string(body)[idx+lineEnd:]
	fmt.Printf("[prebuild] syllable-prefix abbrev + poison-syllable erase added\n")
	return os.WriteFile(path, []byte(out), 0o644)
}

// mergeBigramDictPatch 把高频口语 bigram 补充词典合入打包数据：
// 拷 patches/bigram_dict.dict.yaml → <data>/cn_dicts/moqi_bigram.dict.yaml，
// 并在 rime_frost.dict.yaml 的 import_tables 挂上（幂等：已挂则跳过）。
// 与简拼补丁互补：本词典走主翻译器词典，全拼/混合输入即可整词命中
// （简拼补丁只作用于两字母超级简拼）。生成方法见补丁文件头部注释。
func mergeBigramDictPatch(dataDir string) error {
	src := filepath.Join("input_methods", "rime", "patches", "bigram_dict.dict.yaml")
	return installDictPatch(src, dataDir, "moqi_bigram", "- cn_dicts/base",
		"高频口语 bigram 补充（moqi 打包期合入）")
}

// mergeColloquialDictPatch 把高频口语词典补丁合入打包数据（同 bigram 管线，
// 幂等）。来源 patches/moqi_colloquial.dict.yaml（人工小集合，词条与权重
// 依据见其头部注释）：补主词典缺失的高频口语词，如 是吗/是嘛——白霜主表
// 无此词，仅有 cn_dicts_cell/luna 里权重 0 的残留条目，shime 输入时输给
// 单字组句（shima top1=事吗，2026-11-08 用户报障）。
func mergeColloquialDictPatch(dataDir string) error {
	src := filepath.Join("input_methods", "rime", "patches", "moqi_colloquial.dict.yaml")
	return installDictPatch(src, dataDir, "moqi_colloquial", "- cn_dicts/moqi_bigram",
		"高频口语词典补丁（moqi 打包期合入）")
}

// mergeProperNounsDictPatch 把专名词典补丁合入打包数据（同 bigram 管线，幂等）。
// 来源 patches/moqi_propernouns.dict.yaml（2026-11-17 生成，数据源与审计
// 流程见其头部注释）：补主词典缺的行政区划/铁路车站/机场/企业软件名。
// 起因：用户报"浩辰""中望"这类知名公司名打不出，连带审计出省市区县
// 缺 173 条、铁路车站缺 2107 条（含"XX站"形式共 4076 条）。
// 权重刻意压低（车站 40/机场 80/企业 150，远低于同码常用词的万级），
// 保证可打出但不抢正常候选位——与 patchDemoteJunk 的价值观一致。
func mergeProperNounsDictPatch(dataDir string) error {
	src := filepath.Join("input_methods", "rime", "patches", "moqi_propernouns.dict.yaml")
	return installDictPatch(src, dataDir, "moqi_propernouns", "- cn_dicts/moqi_colloquial",
		"专名词典补丁：地名/车站/机场/企业名（moqi 打包期合入）")
}

// mergeHonorificsDictPatch 把称呼词典补丁合入打包数据（同 bigram 管线，幂等）。
// 来源 patches/moqi_honorifics.dict.yaml（1092 条，生成与碰撞审计见其头部
// 注释 + eval-workspace/honor-scan/audit 脚本）：补"姓×称谓"（工/总/局/处/
// 哥/姐/叔/婶/姨/嫂）缺口。起因：全词库无任何"刘工/张工"条目（2026-11-26
// 用户报障），zhanggong 首选张弓、liugong 首选刘恭。同词条目按最大权重
// 合并，词库已达标的 X总/X哥/X姐 不重复生成。
func mergeHonorificsDictPatch(dataDir string) error {
	src := filepath.Join("input_methods", "rime", "patches", "moqi_honorifics.dict.yaml")
	return installDictPatch(src, dataDir, "moqi_honorifics", "- cn_dicts/moqi_propernouns",
		"称呼词典补丁：姓×工/总/局/处/哥/姐/叔/婶/姨/嫂（moqi 打包期合入）")
}

// mergeUserDictPatch 把用户积累词库补丁合入打包数据（同 bigram 管线，幂等）。
// 来源 patches/moqi_userdict.dict.yaml（142169 条，清洗流程见其头部注释）。
// 权重统一 3：只保证「能打出来」，永不与常用词争候选位——实测 11712 条
// 存在权重更高的同码竞争词，补丁一律排在后面，不影响正常输入体验。
func mergeUserDictPatch(dataDir string) error {
	src := filepath.Join("input_methods", "rime", "patches", "moqi_userdict.dict.yaml")
	return installDictPatch(src, dataDir, "moqi_userdict", "- cn_dicts/moqi_propernouns",
		"用户积累词库补丁（moqi 打包期合入）")
}

// mergePlaceWeightPatch 合入地名权重提升补丁（同 bigram 管线，幂等）。
// 来源 patches/moqi_place_weight.dict.yaml（3855 条，策略见其头部注释）。
// 问题：词库里已有省市地名但权重 1-3，与普通词同码时被压过——实测
// chengdu 首选"程度"、luohe 首选"络合"，地级市打不出来。本补丁只对
// 已有词条提权（省 80000 / 省会 50000 / 地级市 20000 / 区县 3000），
// 不新增词。用户定调：一样/程度这类 10 万级超高频词压过地级市可接受，
// 地级市不能输给化学术语这类低频词。
func mergePlaceWeightPatch(dataDir string) error {
	src := filepath.Join("input_methods", "rime", "patches", "moqi_place_weight.dict.yaml")
	return installDictPatch(src, dataDir, "moqi_place_weight", "- cn_dicts/moqi_userdict",
		"地名权重提升补丁（moqi 打包期合入）")
}

// installDictPatch 把一份词典补丁安装进打包数据并挂 import_tables。
// dst = <data>/cn_dicts/<name>.dict.yaml；挂载行插在锚行 anchor 之后
// （bigram 锚在 base，后到的补丁锚在自己的前驱补丁上，保持挂载顺序稳定）。
// 幂等：内容一致且已挂载则跳过。
func installDictPatch(src, dataDir, name, anchor, comment string) error {
	body, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	entries := 0
	for _, l := range strings.Split(string(body), "\n") {
		l = strings.TrimRight(l, "\r")
		if l != "" && !strings.HasPrefix(l, "#") && strings.Contains(l, "\t") {
			entries++
		}
	}
	if entries == 0 {
		return nil // 空补丁，无事可做
	}
	dst := filepath.Join(dataDir, "cn_dicts", name+".dict.yaml")
	if cur, err := os.ReadFile(dst); err != nil || string(cur) != string(body) {
		if err := os.WriteFile(dst, body, 0o644); err != nil {
			return err
		}
		fmt.Printf("[prebuild] %s installed (%d entries) -> %s\n", name, entries, dst)
	}

	dictPath := filepath.Join(dataDir, "rime_frost.dict.yaml")
	dictBody, err := os.ReadFile(dictPath)
	if err != nil {
		return err
	}
	if strings.Contains(string(dictBody), "cn_dicts/"+name) {
		return nil
	}
	lines := strings.Split(string(dictBody), "\n")
	inserted := false
	for i, line := range lines {
		if strings.HasPrefix(strings.TrimSpace(line), anchor) {
			indent := line[:len(line)-len(strings.TrimLeft(line, " \t"))]
			lines[i] = line + "\n" + indent + "- cn_dicts/" + name + "   # " + comment
			inserted = true
			break
		}
	}
	if !inserted {
		return fmt.Errorf("rime_frost.dict.yaml: anchor %q not found", anchor)
	}
	fmt.Printf("[prebuild] %s hooked into import_tables\n", name)
	return os.WriteFile(dictPath, []byte(strings.Join(lines, "\n")), 0o644)
}

// junkDemotions 速朽热词/粗口降权清单（2026-11-11 垃圾话全面自检定案，
// 用户拍板方案 A：可打出=兼容，不出首页=不推广；清单与逐码证据见
// eval-workspace/readings/junk_audit.py 与 69-交接 §九）。
// 分档（当晚复议定稿）：①同码压制规范词的错字变体/过气梗 ②逼格族/婊类纯梗
// ③屄形原字与谐音错写（煞笔/沙币/装比）。
// 豁免：主流化词（人民日报级：内卷/躺平/硬核/逆袭/饭圈）；**逼形避讳借字
// 在无规范词竞争的码上一律保留原权重**（装逼/牛逼/傻逼——"逼"是"屄"的
// 委婉借字，属正当书写传统，这些概念没有更好的写法，用户 2026-11-11 拍板）。
var junkDemotions = map[string]string{
	"撕逼":  "si bi",   // 压过 四壁（有真规范词受害，不豁免）
	"屌丝":  "diao si",  // 压过 吊死
	"逼格":  "bi ge",    // 逼格族（无原字对应的纯造词，非避讳）
	"高逼格": "gao bi ge",
	"有逼格": "you bi ge",
	"煞笔":  "sha bi",   // 傻逼的谐音错写，避讳借字之下再降一档
	"沙币":  "sha bi",   // 同上
	"傻屄":  "sha bi",   // 屄形原字
	"牛屄":  "niu bi",   // 同上
	"装比":  "zhuang bi", // 装逼的谐音错写
	"绿茶婊": "lv cha biao",
	"神马":  "shen ma",  // 压过 神码
	"舔狗":  "tian gou", // 压过 天狗
	"盆友":  "pen you",  // 压过 喷油
	"鸡娃":  "ji wa",    // 压过 脊瓦
	"酱紫":  "jiang zi",
	"夺笋":  "duo sun",  // 压过 多损
}

// patchDemoteJunk 把清单词条在打包词库里的权重压到 1（页尾仍可打出）。
// 只认 word+code 双匹配，只降不升（幂等：权重已为 1 则零改动）。
func patchDemoteJunk(dataDir string) error {
	demoted := 0
	for _, name := range []string{"base.dict.yaml", "ext.dict.yaml"} {
		p := filepath.Join(dataDir, "cn_dicts", name)
		body, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		lines := strings.Split(string(body), "\n")
		changed := false
		for i, raw := range lines {
			hasCR := strings.HasSuffix(raw, "\r")
			line := strings.TrimSuffix(raw, "\r")
			f := strings.Split(line, "\t")
			if len(f) < 3 {
				continue
			}
			code, ok := junkDemotions[f[0]]
			if !ok || f[1] != code || !isPositiveInt(f[2]) || f[2] == "1" {
				continue
			}
			f[2] = "1"
			lines[i] = strings.Join(f, "\t")
			if hasCR {
				lines[i] += "\r"
			}
			changed = true
			demoted++
		}
		if changed {
			fmt.Printf("[prebuild] junk demoted in %s\n", name)
			if err := os.WriteFile(p, []byte(strings.Join(lines, "\n")), 0o644); err != nil {
				return err
			}
		}
	}
	if demoted > 0 {
		fmt.Printf("[prebuild] junk demotion: %d entries\n", demoted)
	}
	return nil
}

func isPositiveInt(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

// mergeJianpinPatch 把简拼高频组合补丁合并进打包数据目录的
// custom_phrase.txt（幂等：已合并过则跳过）。
// 补丁来源 input_methods/rime/patches/jianpin_phrases.txt，生成方法见其头部注释。
func mergeJianpinPatch(dataDir string) error {
	patchPath := filepath.Join("input_methods", "rime", "patches", "jianpin_phrases.txt")
	patchLines, err := readNonCommentLines(patchPath)
	if err != nil {
		return err
	}
	if len(patchLines) == 0 {
		return nil
	}
	target := filepath.Join(dataDir, "custom_phrase.txt")
	existing, err := os.ReadFile(target)
	if err != nil {
		return err
	}
	// 幂等标记必须落在合并块里（老实现拿首条词当标记，一旦补丁首条变动
	// 就会重复合并，custom_phrase 里出现重复词条）。
	if strings.Contains(string(existing), jianpinMergeMarker) {
		return nil // 已合并
	}
	f, err := os.OpenFile(target, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	if _, err := f.WriteString(jianpinMergeMarker + "\n"); err != nil {
		return err
	}
	for _, l := range patchLines {
		if _, err := f.WriteString(l + "\n"); err != nil {
			return err
		}
	}
	fmt.Printf("[prebuild] jianpin patch merged %d entries -> %s\n", len(patchLines), target)
	return nil
}

// jianpinMergeMarker 标记 custom_phrase.txt 里已合入简拼补丁，
// 供 mergeJianpinPatch 做幂等判断（补丁首条词会变，不能拿它当标记）。
const jianpinMergeMarker = "# moqi-prebuild: jianpin-phrases merged"

func readNonCommentLines(path string) ([]string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, l := range strings.Split(string(data), "\n") {
		l = strings.TrimRight(l, "\r")
		if l == "" || strings.HasPrefix(l, "#") {
			continue
		}
		out = append(out, l)
	}
	return out, nil
}

// normalizeYamlMtimes 把 dataDir 下全部 yaml 源文件的 mtime 向下截到偶数秒。
// 跳过 build/ 目录（产物内容时间戳由部署写入），不动非 yaml 文件。
//
// 根因：librime ConfigNeedsUpdate 用 (int)last_write_time 做秒级 == 比对，
// 差 1 秒即判 source file changed，逐个 schema 重走部署；
// 而 Inno Setup 按 DOS 时间 2 秒粒度向下取整写入文件时间。
// 打包机上的奇数秒时间戳装机后必对不上，首切逐个重编 ~10s。
// 只截到整秒不够：必须偶数秒 +0.5s 中置，躲开 librime 时钟换算抖动。
// 幂等：同输入恒得同输出（内容无关，只动 mtime）。
func normalizeYamlMtimes(dataDir string) error {
	count := 0
	err := filepath.WalkDir(dataDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == "build" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(strings.ToLower(d.Name()), ".yaml") {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		// 先向下截到偶数秒（对齐 Inno 的 DOS 时间 2 秒粒度），再 +0.5s 落在
		// [偶数, 偶数+1) 窗口正中：librime 的 file_clock→system_clock 换算有毫秒级
		// 抖动，整秒（如 9204.0000）会被抖到 9203.99x 再被 (int) 截成 9203
		// 而误判 changed；+0.5s 后抖动两边都碰不到整数界。floor2(9204.5)=9204，
		// 装机取整后依然一致。int() 与 floor2() 在此窗口内恒得偶数值。
		t := info.ModTime().Truncate(2 * time.Second).Add(500 * time.Millisecond)
		if err := os.Chtimes(path, t, t); err != nil {
			return err
		}
		count++
		return nil
	})
	if err != nil {
		return err
	}
	fmt.Println("[prebuild] yaml mtimes normalized:", count, "file(s)")
	return nil
}

// installEnSpacer 安装英文词间自动空格（2026-11-30, A 档中英混输）：
//  1. 拷 patches/moqi_en_spacer.lua → <data>/lua/（开关 en_spacer 门控，默认
//     关，关闭时过滤器原样直通，中文链路零影响；仅英文词→英文词补前导空格，
//     中英边界不补——用户定调"中文一般不加空格，只有英文有这个诉求"）；
//  2. rime_frost*.schema.yaml switches 追加 en_spacer 开关（不设 reset：经
//     patchEnSpacerSaveOption 进 save_options 后拨动即持久）；
//  3. filters 链尾（context_reorder*F 之后）追加挂载。
// 幂等：lua 内容一致且 switch/filter 两 marker 已挂载则跳过。
func installEnSpacer(dataDir string) error {
	src := filepath.Join("input_methods", "rime", "patches", "moqi_en_spacer.lua")
	body, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	dst := filepath.Join(dataDir, "lua", "moqi_en_spacer.lua")
	if cur, err := os.ReadFile(dst); err != nil || string(cur) != string(body) {
		if err := os.WriteFile(dst, body, 0o644); err != nil {
			return err
		}
		fmt.Printf("[prebuild] en-spacer lua installed -> %s\n", dst)
	}
	const switchMarker = "- name: en_spacer"
	const switchAnchor = "- name: pin_cand"
	const filterMarker = "lua_filter@*moqi_en_spacer"
	const filterAnchor = "- lua_filter@*context_reorder*F"
	matches, _ := filepath.Glob(filepath.Join(dataDir, "rime_frost*.schema.yaml"))
	switchPatched, filterPatched := 0, 0
	for _, schema := range matches {
		b, err := os.ReadFile(schema)
		if err != nil {
			continue
		}
		text := string(b)
		if strings.Contains(text, switchMarker) && strings.Contains(text, filterMarker) {
			continue
		}
		lines := strings.Split(text, "\n")
		dirty := false
		for i, line := range lines {
			trimmed := strings.TrimSpace(line)
			// 开关：挂在 pin_cand 开关块（- name: pin_cand 后第一个 states 行）之后
			if !strings.Contains(text, switchMarker) && strings.HasPrefix(trimmed, switchAnchor) {
				// 找本开关块的 states 行（下一非空行）
				for j := i + 1; j < len(lines); j++ {
					trimmedJ := strings.TrimSpace(lines[j])
					if trimmedJ == "" {
						continue
					}
					if strings.HasPrefix(trimmedJ, "states:") {
						indent := lines[j][:len(lines[j])-len(strings.TrimLeft(lines[j], " \t"))]
						lines[j] = lines[j] + "\n" + indent[:max(0, len(indent)-2)] + "- name: en_spacer  # 英文连打自动补空格（moqi 打包期；默认关）\n" + indent + "states: [ 英文空格关, 英文空格开 ]"
						switchPatched++
						dirty = true
					}
					break
				}
			}
			// 过滤器：挂在 context_reorder*F 之后（该补丁失败时退挂 uniquifier 后）
			filtAnchorHit := strings.HasPrefix(trimmed, filterAnchor) ||
				(!strings.Contains(text, filterAnchor) && strings.HasPrefix(trimmed, "- uniquifier"))
			if !strings.Contains(text, filterMarker) && filtAnchorHit {
				indent := line[:len(line)-len(strings.TrimLeft(line, " \t"))]
				lines[i] = line + "\n" + indent + "- " + filterMarker + "  # 英文词间自动空格（开关 en_spacer，moqi 打包期）"
				filterPatched++
				dirty = true
			}
		}
		if !dirty {
			continue
		}
		if err := os.WriteFile(schema, []byte(strings.Join(lines, "\n")), 0o644); err != nil {
			return err
		}
	}
	if switchPatched > 0 || filterPatched > 0 {
		fmt.Printf("[prebuild] en-spacer hooked: switches=%d filters=%d schema(s)\n", switchPatched, filterPatched)
	}
	return nil
}

// patchEnSpacerSaveOption default.yaml 的 switcher/save_options 追加 en_spacer：
// switcher 菜单里拨动的开关只有进 save_options 才写 user.yaml
// （switcher.cc RestoreSavedOptions 启动时回读），否则重启即丢。
// 幂等：列表已有 en_spacer 跳过。
func patchEnSpacerSaveOption(dataDir string) error {
	path := filepath.Join(dataDir, "default.yaml")
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if strings.Contains(string(b), "- en_spacer") {
		return nil
	}
	lines := strings.Split(string(b), "\n")
	inSave := false
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "save_options:") {
			inSave = true
			continue
		}
		if inSave && trimmed != "" && !strings.HasPrefix(line, " ") {
			break // save_options 块结束
		}
		if inSave && strings.HasPrefix(trimmed, "- pin_cand") {
			indent := line[:len(line)-len(strings.TrimLeft(line, " \t"))]
			lines[i] = line + "\n" + indent + "- en_spacer  # 英文连打自动补空格（moqi 打包期）"
			break
		}
	}
	return os.WriteFile(path, []byte(strings.Join(lines, "\n")), 0o644)
}

// installEnKeepFilter 把 librime 的 C++ 过滤器 en_keep_filter 挂到**全拼方案**
// rime_frost.schema.yaml 的 filters 链尾（moqi_en_spacer 之后）。
// 只挂全拼（2026-12-01 审查定案）：双拼方案同样开着 melt_eng，而双拼的两键码/
// 四键词码大量撞英文单词（小鹤实测 so=所、go=国、if=陈、dome=多么），英文
// 候选优先会直接抢走单字首选；五笔/音形没有英文翻译器本就不受影响。
// 过滤器自身也带同一道 schema 守卫（运行时第二道锁）。其他 rime_frost* 方案上
// 若残留旧挂钩（历史上曾全系挂载），在此摘除。
// 语义（试用期口径，用户 2026-12-01 试用中）：输入像英文（纯字母 >=2、不像
// 拼音；两字母只认词典精确词）时英文候选领先，补全家族整组上浮，上一帧领先
// 的词在输入延长时保持领先（comfort→comfortable 平滑交接）。实现在
// librime/src/rime/gear/en_keep_filter.cc（分页前运行；daemon 重排层只收得到
// 第 1 页，窗口外的英文词够不着）。
// 不动 melt_eng 权重：托管补丁 0.01 是中文保护线（0.01→1.0/2.0 劫持短混拼码，
// 配对 A/B d3 −0.65 超守卫线）。
// 幂等：已挂载跳过；旧 lua 原型行就地替换并删掉 lua 文件。
func installEnKeepFilter(dataDir string) error {
	const marker = "- en_keep_filter"
	const legacy = "lua_filter@*moqi_en_promote"
	const anchor = "- lua_filter@*moqi_en_spacer"
	const hook = "  # 英文候选优先+补全家族（分页前，librime C++，仅全拼方案；moqi 打包期）"
	const fullPinyin = "rime_frost.schema.yaml"
	matches, _ := filepath.Glob(filepath.Join(dataDir, "rime_frost*.schema.yaml"))
	patched := 0
	for _, schema := range matches {
		if filepath.Base(schema) != fullPinyin {
			// 非全拼方案：只做摘除，不挂载。
			if err := stripLines(schema, func(trimmed string) bool {
				return strings.HasPrefix(trimmed, marker) ||
					strings.HasPrefix(trimmed, "- "+legacy)
			}); err != nil {
				return err
			}
			continue
		}
		b, err := os.ReadFile(schema)
		if err != nil {
			continue
		}
		text := string(b)
		lines := strings.Split(text, "\n")
		dirty := false
		// 第一遍：旧 lua 原型行就地换成 C++ 过滤器（同位置）。
		for i, line := range lines {
			if strings.HasPrefix(strings.TrimSpace(line), "- "+legacy) {
				indent := line[:len(line)-len(strings.TrimLeft(line, " \t"))]
				lines[i] = indent + marker + hook
				patched++
				dirty = true
			}
		}
		// 第二遍：仍无挂载才插入（锚点=en_spacer 之后，缺失时退挂 uniquifier 后）。
		text = strings.Join(lines, "\n")
		if !strings.Contains(text, marker) {
			for i, line := range lines {
				trimmed := strings.TrimSpace(line)
				hit := strings.HasPrefix(trimmed, anchor) ||
					(!strings.Contains(text, anchor) && strings.HasPrefix(trimmed, "- uniquifier"))
				if !hit {
					continue
				}
				indent := line[:len(line)-len(strings.TrimLeft(line, " \t"))]
				lines[i] = line + "\n" + indent + marker + hook
				patched++
				dirty = true
				break
			}
		}
		if !dirty {
			continue
		}
		if err := os.WriteFile(schema, []byte(strings.Join(lines, "\n")), 0o644); err != nil {
			return err
		}
	}
	// lua 原型退役。
	if legacyLua := filepath.Join(dataDir, "lua", "moqi_en_promote.lua"); fileExists(legacyLua) {
		_ = os.Remove(legacyLua)
	}
	if patched > 0 {
		fmt.Printf("[prebuild] en-keep filter hooked into %d schema(s)\n", patched)
	}
	return hookRawSpacer(dataDir, matches)
}

// stripLines 删除文件里谓词命中的行（按去首尾空白后的文本判断）；没有命中
// 就不写盘，保持 mtime 不变。
func stripLines(path string, hit func(trimmed string) bool) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	lines := strings.Split(string(b), "\n")
	kept := make([]string, 0, len(lines))
	removed := 0
	for _, line := range lines {
		if hit(strings.TrimSpace(line)) {
			removed++
			continue
		}
		kept = append(kept, line)
	}
	if removed == 0 {
		return nil
	}
	if err := os.WriteFile(path, []byte(strings.Join(kept, "\n")), 0o644); err != nil {
		return err
	}
	fmt.Printf("[prebuild] en-keep filter removed from %s (%d line(s))\n",
		filepath.Base(path), removed)
	return nil
}

// hookRawSpacer 把 librime 处理器 en_raw_spacer 挂到 rime_frost 全系 schema 的
// processors 链（ascii_composer 之后）：回车原码上屏时按 en_spacer 开关补前导
// 空格，让词典缺词与候选词体验一致。须排在 express_editor 之前才能先接到
// Return。全系都挂是安全的：它只在开关开、组字是纯字母、上一提交是英文词、
// 且按的是回车时才动作，不碰候选排序（双拼方案里也是如此）。
// 幂等：已挂载跳过。
func hookRawSpacer(dataDir string, matches []string) error {
	const marker = "- en_raw_spacer"
	const anchor = "- ascii_composer"
	patched := 0
	for _, schema := range matches {
		b, err := os.ReadFile(schema)
		if err != nil {
			continue
		}
		text := string(b)
		if strings.Contains(text, marker) {
			continue
		}
		lines := strings.Split(text, "\n")
		inProcessors := false
		inserted := false
		for i, line := range lines {
			trimmed := strings.TrimSpace(line)
			if strings.HasPrefix(trimmed, "processors:") {
				inProcessors = true
				continue
			}
			if inProcessors && trimmed != "" && !strings.HasPrefix(line, " ") && !strings.HasPrefix(line, "\t") {
				break // 离开 processors 块
			}
			if inProcessors && strings.HasPrefix(trimmed, anchor) {
				indent := line[:len(line)-len(strings.TrimLeft(line, " \t"))]
				lines[i] = line + "\n" + indent + "- en_raw_spacer  # 回车原码上屏补空格（开关 en_spacer，moqi 打包期）"
				inserted = true
				patched++
				break
			}
		}
		if !inserted {
			continue
		}
		if err := os.WriteFile(schema, []byte(strings.Join(lines, "\n")), 0o644); err != nil {
			return err
		}
	}
	if patched > 0 {
		fmt.Printf("[prebuild] en-raw-spacer processor hooked into %d schema(s)\n", patched)
	}
	return nil
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}
