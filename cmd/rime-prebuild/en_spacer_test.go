//go:build windows

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const enSpacerSchemaSample = `switches:
  - name: ascii_mode
    states: [ 中文, 英文 ]
  - name: pin_cand
    states: [ 固顶关, 固顶开 ]

engine:
  processors:
    - ascii_composer
    - express_editor
  filters:
    - uniquifier                                    # 去重
    - lua_filter@*moqi_rare_demote   # 生僻字降位
    - lua_filter@*context_reorder*F  # 跨提交上下文调频
    - lua_filter@*moqi_en_spacer  # 英文词间自动空格

melt_eng:
  dictionary: melt_eng     # 挂载词库 melt_eng.dict.yaml
  enable_sentence: false   # 禁止造句
  enable_user_dict: false  # 禁用用户词典
  initial_quality: 0.7     # 初始权重
`

const enSpacerDefaultSample = `switcher:
  save_options:
    - ascii_mode
    - pin_cand
`

func TestInstallEnSpacer(t *testing.T) {
	// 补丁源按仓库根相对路径读取（与其他打包补丁一致），测试进程切到仓库根
	oldWD, _ := os.Getwd()
	if err := os.Chdir(filepath.Join(oldWD, "..", "..")); err != nil {
		t.Skipf("cannot chdir to repo root: %v", err)
	}
	defer os.Chdir(oldWD)

	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "lua"), 0o755); err != nil {
		t.Fatal(err)
	}
	schema := filepath.Join(dir, "rime_frost.schema.yaml")
	if err := os.WriteFile(schema, []byte(enSpacerSchemaSample), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "default.yaml"), []byte(enSpacerDefaultSample), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := installEnSpacer(dir); err != nil {
		t.Fatalf("installEnSpacer: %v", err)
	}
	if err := installEnKeepFilter(dir); err != nil {
		t.Fatalf("installEnKeepFilter: %v", err)
	}
	if err := patchEnSpacerSaveOption(dir); err != nil {
		t.Fatalf("patchEnSpacerSaveOption: %v", err)
	}

	body, err := os.ReadFile(filepath.Join(dir, "lua", "moqi_en_spacer.lua"))
	if err != nil || len(body) == 0 {
		t.Fatalf("lua not installed: %v", err)
	}

	got, _ := os.ReadFile(schema)
	s := string(got)
	// 开关插在 pin_cand 块之后、保持两格缩进
	if !strings.Contains(s, "  - name: en_spacer") || !strings.Contains(s, "states: [ 英文空格关, 英文空格开 ]") {
		t.Fatalf("switch not inserted:\n%s", s)
	}
	// 过滤器插在 context_reorder*F 之后
	if !strings.Contains(s, "- lua_filter@*moqi_en_spacer") {
		t.Fatalf("filter not inserted:\n%s", s)
	}
	if i := strings.Index(s, "- lua_filter@*moqi_en_spacer"); !strings.Contains(s[:i], "- lua_filter@*context_reorder*F") {
		t.Fatalf("filter inserted before context_reorder anchor:\n%s", s)
	}
	// C++ 过滤器 en_keep_filter 挂在 en_spacer 之后（分页前，librime 内实现）
	if !strings.Contains(s, "- en_keep_filter") {
		t.Fatalf("en_keep_filter not hooked:\n%s", s)
	}
	if i := strings.Index(s, "- en_keep_filter"); !strings.Contains(s[:i], "- lua_filter@*moqi_en_spacer") {
		t.Fatalf("en_keep_filter inserted before en_spacer anchor:\n%s", s)
	}
	// melt_eng 权重不动（托管补丁 0.01 才是生效值；schema 侧调高会复活 d3 回归）
	if strings.Contains(s, "initial_quality: 2.0") {
		t.Fatalf("melt_eng quality must not be patched in schema:\n%s", s)
	}
	// 处理器 en_raw_spacer 挂在 ascii_composer 之后（须早于 express_editor）
	if !strings.Contains(s, "- en_raw_spacer") {
		t.Fatalf("en_raw_spacer processor not hooked:\n%s", s)
	}
	if i := strings.Index(s, "- en_raw_spacer"); !strings.Contains(s[:i], "- ascii_composer") {
		t.Fatalf("en_raw_spacer hooked before ascii_composer:\n%s", s)
	}
	// default.yaml save_options 记忆
	dgot, _ := os.ReadFile(filepath.Join(dir, "default.yaml"))
	if !strings.Contains(string(dgot), "- en_spacer") {
		t.Fatalf("save_options not patched:\n%s", string(dgot))
	}

	// 幂等：重跑各项计数不翻倍
	if err := installEnSpacer(dir); err != nil {
		t.Fatalf("reinstall: %v", err)
	}
	if err := installEnKeepFilter(dir); err != nil {
		t.Fatalf("re-hook en_keep_filter: %v", err)
	}
	if err := patchEnSpacerSaveOption(dir); err != nil {
		t.Fatalf("re-patch save option: %v", err)
	}
	got2, _ := os.ReadFile(schema)
	s2 := string(got2)
	if strings.Count(s2, "- name: en_spacer") != 1 {
		t.Fatalf("switch duplicated:\n%s", s2)
	}
	if strings.Count(s2, "lua_filter@*moqi_en_spacer") != 1 {
		t.Fatalf("filter duplicated:\n%s", s2)
	}
	if strings.Count(s2, "- en_keep_filter") != 1 {
		t.Fatalf("en_keep_filter hooked twice:\n%s", s2)
	}
	if strings.Count(s2, "- en_raw_spacer") != 1 {
		t.Fatalf("en_raw_spacer hooked twice:\n%s", s2)
	}
	dgot2, _ := os.ReadFile(filepath.Join(dir, "default.yaml"))
	if strings.Count(string(dgot2), "- en_spacer") != 1 {
		t.Fatalf("save option duplicated:\n%s", string(dgot2))
	}
}

func TestInstallEnKeepFilterMigratesLegacyLua(t *testing.T) {
	oldWD, _ := os.Getwd()
	if err := os.Chdir(filepath.Join(oldWD, "..", "..")); err != nil {
		t.Skipf("cannot chdir to repo root: %v", err)
	}
	defer os.Chdir(oldWD)

	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "lua"), 0o755); err != nil {
		t.Fatal(err)
	}
	schema := filepath.Join(dir, "rime_frost.schema.yaml")
	legacySchema := `engine:
  filters:
    - uniquifier
    - lua_filter@*moqi_en_spacer
    - lua_filter@*moqi_en_promote  # 英文词保位前五（分页前拉进首页，不抢中文首位，moqi 打包期）
`
	if err := os.WriteFile(schema, []byte(legacySchema), 0o644); err != nil {
		t.Fatal(err)
	}
	legacyLua := filepath.Join(dir, "lua", "moqi_en_promote.lua")
	if err := os.WriteFile(legacyLua, []byte("return {}"), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := installEnKeepFilter(dir); err != nil {
		t.Fatalf("installEnKeepFilter: %v", err)
	}
	got, _ := os.ReadFile(schema)
	s := string(got)
	if strings.Contains(s, "moqi_en_promote") {
		t.Fatalf("legacy lua hook still present:\n%s", s)
	}
	if strings.Count(s, "- en_keep_filter") != 1 {
		t.Fatalf("en_keep_filter not replacing legacy in place:\n%s", s)
	}
	if i := strings.Index(s, "- en_keep_filter"); !strings.Contains(s[:i], "- lua_filter@*moqi_en_spacer") {
		t.Fatalf("replacement moved away from original slot:\n%s", s)
	}
	if _, err := os.Stat(legacyLua); !os.IsNotExist(err) {
		t.Fatalf("legacy lua file not removed (err=%v)", err)
	}
}

// 过滤器只挂全拼（2026-12-01 审查定案）：双拼码撞英文单词会抢单字首位。
// 其他 rime_frost* 方案：不挂 en_keep_filter、残留的旧挂钩要摘除；
// en_raw_spacer（回车补空格）全系照挂。
func TestInstallEnKeepFilterFullPinyinOnly(t *testing.T) {
	oldWD, _ := os.Getwd()
	if err := os.Chdir(filepath.Join(oldWD, "..", "..")); err != nil {
		t.Skipf("cannot chdir to repo root: %v", err)
	}
	defer os.Chdir(oldWD)

	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "lua"), 0o755); err != nil {
		t.Fatal(err)
	}
	full := filepath.Join(dir, "rime_frost.schema.yaml")
	flypy := filepath.Join(dir, "rime_frost_double_pinyin_flypy.schema.yaml")
	wubi := filepath.Join(dir, "rime_frost_wubi86.schema.yaml")
	// 双拼：模拟历史版本留下的挂钩 + 旧 lua 原型行。
	flypyStale := `engine:
  processors:
    - ascii_composer
    - express_editor
  filters:
    - uniquifier
    - lua_filter@*moqi_en_spacer  # 英文词间自动空格
    - en_keep_filter  # 旧版本全系挂载的残留
    - lua_filter@*moqi_en_promote  # 更早的 lua 原型
`
	wubiClean := `engine:
  processors:
    - ascii_composer
    - express_editor
  filters:
    - uniquifier
`
	for path, body := range map[string]string{full: enSpacerSchemaSample, flypy: flypyStale, wubi: wubiClean} {
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "default.yaml"), []byte(enSpacerDefaultSample), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := installEnSpacer(dir); err != nil {
		t.Fatalf("installEnSpacer: %v", err)
	}
	if err := installEnKeepFilter(dir); err != nil {
		t.Fatalf("installEnKeepFilter: %v", err)
	}
	if err := patchEnSpacerSaveOption(dir); err != nil {
		t.Fatalf("patchEnSpacerSaveOption: %v", err)
	}

	fullBody, _ := os.ReadFile(full)
	if n := strings.Count(string(fullBody), "- en_keep_filter"); n != 1 {
		t.Fatalf("full pinyin must hook en_keep_filter exactly once, got %d:\n%s", n, fullBody)
	}
	flypyBody, _ := os.ReadFile(flypy)
	flypyText := string(flypyBody)
	if strings.Contains(flypyText, "en_keep_filter") || strings.Contains(flypyText, "moqi_en_promote") {
		t.Fatalf("double pinyin must not carry en_keep_filter / legacy lua:\n%s", flypyText)
	}
	for path, body := range map[string]string{flypy: flypyText, wubi: string(mustRead(t, wubi))} {
		if strings.Contains(body, "- en_keep_filter") {
			t.Fatalf("%s must not hook en_keep_filter:\n%s", path, body)
		}
		if strings.Count(body, "- en_raw_spacer") != 1 {
			t.Fatalf("%s must hook en_raw_spacer exactly once:\n%s", path, body)
		}
		if !strings.Contains(body, "- lua_filter@*moqi_en_spacer") {
			t.Fatalf("%s must keep the en_spacer lua filter:\n%s", path, body)
		}
	}
	// 摘除不得误伤相邻行：uniquifier / en_spacer 仍在。
	if !strings.Contains(flypyText, "- uniquifier") {
		t.Fatalf("strip removed unrelated lines:\n%s", flypyText)
	}

	// 幂等：重跑不翻倍、也不再改动已干净的非全拼文件（mtime 不变）。
	before, err := os.Stat(wubi)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(1100 * time.Millisecond) // 文件系统 mtime 精度兜底
	for _, fn := range []func(string) error{installEnSpacer, installEnKeepFilter, patchEnSpacerSaveOption} {
		if err := fn(dir); err != nil {
			t.Fatalf("rerun: %v", err)
		}
	}
	after, err := os.Stat(wubi)
	if err != nil {
		t.Fatal(err)
	}
	if !after.ModTime().Equal(before.ModTime()) {
		t.Fatalf("clean non-full-pinyin schema was rewritten (mtime %v -> %v)", before.ModTime(), after.ModTime())
	}
	fullBody2, _ := os.ReadFile(full)
	if strings.Count(string(fullBody2), "- en_keep_filter") != 1 {
		t.Fatalf("en_keep_filter hooked twice:\n%s", fullBody2)
	}
}

func mustRead(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
