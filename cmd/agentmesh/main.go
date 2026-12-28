// Command agentmesh 是 client 命令行：init / bind / unbind / agents / agent add / start。
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"syscall"
	"time"

	"agentmesh/client"
	"agentmesh/protocol"
)

func usage() {
	fmt.Fprintf(os.Stderr, `agentmesh client 用法:
  agentmesh init [-server <URL>] -token <device_token>
                 初始化本地配置并探测本地 agent；
                 device token 在 server 管理页面创建 client 后获得，
                 注册名由 server 从 token 推导，无需其他参数
  agentmesh bind <conversation_id> -cwd <dir>
                 绑定本地目录到会话（flag 写在会话 id 前后均可）
  agentmesh unbind <conversation_id>
  agentmesh agents
                 列出本地配置的 agent
  agentmesh agent add <name> <kind> [-display <文本>] [-caps "a,b"] [-model <模型>] [-arg=原始参数]
                 添加一个 agent（幂等，重复添加会更新；kind: claude-code/copilot/codex/echo）
                 -arg 追加原始命令行参数到 extra_args（可重复；如放行 MCP 工具：
                 -arg=--allowedTools -arg=mcp__tavily-remote-mcp）
  agentmesh agent update <name> [-display <文本>] [-caps "a,b"] [-model <模型>] [-arg=原始参数]
                 更新已有 agent 的字段（只改指定项，不动 kind 与启用状态）
  agentmesh start
                 启动监听并处理任务；
                 启动时及每 24h 清理 tmp/ 下超过 tmp_ttl_days（settings.json，
                 缺省 7 天）未活动的会话临时目录，负值禁用；
                 settings.json 的 log_exec=true 可打开每次 agent 调用的
                 命令行打印（调试 extra_args 是否传入用，缺省关闭）
`)
	os.Exit(2)
}

func main() {
	log.SetFlags(log.LstdFlags)
	if len(os.Args) < 2 {
		usage()
	}
	cmdName := os.Args[1]

	store, err := client.DefaultStore()
	if err != nil {
		log.Fatalf("初始化本地配置失败: %v", err)
	}

	switch cmdName {
	case "init":
		cmdInit(store, os.Args[2:])
	case "bind":
		cmdBind(store, os.Args[2:])
	case "unbind":
		cmdUnbind(store, os.Args[2:])
	case "agents":
		cmdAgents(store)
	case "agent":
		cmdAgent(store, os.Args[2:])
	case "start":
		cmdStart(store)
	default:
		usage()
	}
}

func cmdInit(store *client.Store, args []string) {
	fs := flag.NewFlagSet("init", flag.ExitOnError)
	serverURL := fs.String("server", "", "server 地址（写入 ~/.agentmesh/settings.json，缺省 "+client.DefaultServerURL+"）")
	token := fs.String("token", "", "device token（在 server 管理页面创建 client 后获得）")
	_ = fs.Parse(args)

	// server base URL：flag > settings.json > 默认值
	settings, err := store.LoadSettings()
	if err != nil {
		log.Fatalf("读取 settings.json 失败: %v", err)
	}
	if *serverURL != "" {
		settings.ServerURL = *serverURL
		if err := store.SaveSettings(settings); err != nil {
			log.Fatalf("保存 settings.json 失败: %v", err)
		}
	}

	cfg, err := store.LoadConfig()
	if err != nil {
		log.Fatalf("读取配置失败: %v", err)
	}
	if cfg == nil {
		cfg = &client.Config{}
	}

	switch {
	case *token != "":
		cfg.Token = *token
	case cfg.Token != "":
		// 幂等：已有设备 token 则沿用（重新签发请删除 config.json 或显式传 -token）
		fmt.Fprintln(os.Stderr, "已有设备 token，沿用本地配置")
	default:
		log.Fatal("请先在 server 管理页面创建本 client 并获取 device token，然后执行：\n  agentmesh init -server <url> -token <device_token>")
	}

	// 向 server 反查规范身份（name/display）：server 以 token 推导注册名，
	// 本地无需配置；display 以 server 端（admin 创建 client 时填写）为准。
	api := client.NewAPIClient(settings.ServerURL, cfg.Token)
	info, err := api.WhoAmI()
	switch {
	case err == nil:
		cfg.ClientName = info.Name
		if info.Display != "" {
			cfg.Display = info.Display
		}
	case strings.Contains(err.Error(), "server 401"):
		log.Fatalf("device token 无效（可能已被 server 删除）: %v", err)
	default:
		fmt.Fprintf(os.Stderr, "警告: 未能从 server 反查注册名（%v），首次成功连接后会自动补齐\n", err)
	}

	// 探测本地 agent：claude/codex/copilot 有二进制则默认启用
	cfg.Agents = probeAgents(cfg.Agents)
	if err := store.SaveConfig(cfg); err != nil {
		log.Fatalf("保存配置失败: %v", err)
	}
	nameShown := cfg.ClientName
	if nameShown == "" {
		nameShown = "（注册名将在首次连接 server 后自动补齐）"
	}
	fmt.Printf("client %s 已初始化 → %s\n", nameShown, settings.ServerURL)
	for _, a := range cfg.Agents {
		fmt.Printf("  agent %-12s kind=%-12s enabled=%v\n", a.Name, a.Kind, a.Enabled)
	}
}

// probeAgents 保证默认 agent 集合存在；已存在的条目保留用户改动。
func probeAgents(existing []client.AgentConfig) []client.AgentConfig {
	byName := map[string]client.AgentConfig{}
	for _, a := range existing {
		byName[a.Name] = a
	}
	defaults := []client.AgentConfig{
		{Name: "claude", Kind: "claude-code", Display: "Claude Code"},
		{Name: "copilot", Kind: "copilot", Display: "Copilot"},
		{Name: "codex", Kind: "codex", Display: "Codex"},
	}
	for _, d := range defaults {
		if _, ok := byName[d.Name]; !ok {
			// 有二进制则默认启用
			if binaryExists(d.Kind) {
				d.Enabled = true
			}
			byName[d.Name] = d
		}
	}
	out := make([]client.AgentConfig, 0, len(byName))
	for _, a := range byName {
		out = append(out, a)
	}
	return out
}

func binaryExists(kind string) bool {
	bin := kind
	switch kind {
	case "claude-code":
		bin = "claude"
	}
	_, err := exec.LookPath(bin)
	return err == nil
}

func cmdBind(store *client.Store, args []string) {
	fs := flag.NewFlagSet("bind", flag.ExitOnError)
	cwd := fs.String("cwd", "", "本地工作目录")
	_ = fs.Parse(reorderFlags(args))
	if fs.NArg() < 1 || *cwd == "" {
		usage()
	}
	convID := fs.Arg(0)
	abs, err := filepath.Abs(*cwd)
	if err != nil {
		log.Fatalf("解析目录失败: %v", err)
	}
	// 同一工作目录只允许绑定一个会话：同目录并发跑 agent 会互相干扰（设计文档 7.5）。
	owner, err := store.FindCwdOwner(abs, convID)
	if err != nil {
		log.Fatalf("校验工作目录失败: %v", err)
	}
	if owner != nil {
		log.Fatalf("工作目录 %s 已被会话 %s 绑定，请换一个目录（或先 agentmesh unbind %s）", abs, owner.ConversationID, owner.ConversationID)
	}
	if err := store.SaveProject(&client.Project{
		ConversationID: convID, Cwd: abs, Enabled: true,
	}); err != nil {
		log.Fatalf("保存绑定失败: %v", err)
	}
	fmt.Printf("会话 %s 已绑定到 %s\n", convID, abs)
}

func cmdUnbind(store *client.Store, args []string) {
	if len(args) < 1 {
		usage()
	}
	if err := store.DeleteProject(args[0]); err != nil {
		log.Fatalf("解绑失败: %v", err)
	}
	fmt.Printf("会话 %s 已解绑\n", args[0])
}

func cmdAgents(store *client.Store) {
	cfg, err := store.LoadConfig()
	if err != nil || cfg == nil {
		fmt.Println("（尚未 init）")
		return
	}
	for _, a := range cfg.Agents {
		fmt.Printf("%-12s kind=%-12s enabled=%v\n", a.Name, a.Kind, a.Enabled)
	}
}

// cmdAgent 分发 agent 子命令（当前仅 add）。
func cmdAgent(store *client.Store, args []string) {
	if len(args) < 1 {
		usage()
	}
	switch args[0] {
	case "add":
		cmdAgentAdd(store, args[1:])
	case "update":
		cmdAgentUpdate(store, args[1:])
	default:
		usage()
	}
}

// cmdAgentAdd 添加一个 agent 到本地配置（默认启用）。幂等：重复添加会更新而非报错。
// kind 必须是 client 已支持的适配器类型。
func cmdAgentAdd(store *client.Store, args []string) {
	fs := flag.NewFlagSet("agent add", flag.ExitOnError)
	display := fs.String("display", "", "显示名（缺省用 agent name）")
	caps := fs.String("caps", "", "能力声明（逗号分隔，替换旧声明）")
	model := fs.String("model", "", "模型名（写入 extra_args 的 --model）")
	var rawArgs stringSliceFlag
	fs.Var(&rawArgs, "arg", "追加原始参数到 extra_args（可重复；值以 - 开头须用 -arg=值 形式）")
	_ = fs.Parse(reorderFlags(args))
	if fs.NArg() < 2 {
		usage()
	}
	name, kind := fs.Arg(0), fs.Arg(1)

	if err := protocol.ValidateName("agent_name", name); err != nil {
		log.Fatalf("%v", err)
	}
	adapters := client.NewAdapters()
	if _, ok := adapters[kind]; !ok {
		kinds := make([]string, 0, len(adapters))
		for k := range adapters {
			kinds = append(kinds, k)
		}
		sort.Strings(kinds)
		log.Fatalf("未知 agent kind %q，可选: %s", kind, strings.Join(kinds, ", "))
	}

	cfg, err := store.LoadConfig()
	if err != nil || cfg == nil {
		log.Fatal("尚未 init，请先执行 agentmesh init")
	}
	// 幂等：已存在则更新 kind/display（保留 capabilities/extra_args 等），并确保启用。
	for i, a := range cfg.Agents {
		if a.Name != name {
			continue
		}
		cfg.Agents[i].Kind = kind
		if *display != "" {
			cfg.Agents[i].Display = *display
		}
		if *caps != "" {
			cfg.Agents[i].Capabilities = splitCaps(*caps)
		}
		if *model != "" {
			cfg.Agents[i].ExtraArgs = setModelArg(cfg.Agents[i].ExtraArgs, *model)
		}
		if len(rawArgs) > 0 {
			cfg.Agents[i].ExtraArgs = appendArgs(cfg.Agents[i].ExtraArgs, rawArgs)
		}
		cfg.Agents[i].Enabled = true
		if err := store.SaveConfig(cfg); err != nil {
			log.Fatalf("保存配置失败: %v", err)
		}
		fmt.Printf("agent %s 已存在，已更新为 kind=%s (enabled)\n", name, kind)
		return
	}
	d := *display
	if d == "" {
		d = name
	}
	na := client.AgentConfig{Name: name, Kind: kind, Display: d, Enabled: true}
	if *caps != "" {
		na.Capabilities = splitCaps(*caps)
	}
	if *model != "" {
		na.ExtraArgs = setModelArg(nil, *model)
	}
	if len(rawArgs) > 0 {
		na.ExtraArgs = appendArgs(na.ExtraArgs, rawArgs)
	}
	cfg.Agents = append(cfg.Agents, na)
	if err := store.SaveConfig(cfg); err != nil {
		log.Fatalf("保存配置失败: %v", err)
	}
	fmt.Printf("已添加 agent %s (kind=%s, enabled)\n", name, kind)
}

// cmdAgentUpdate 更新已有 agent 的字段：只改显式给出的项，
// 不改 kind、不动启用状态；agent 不存在时报错（添加请用 agent add）。
func cmdAgentUpdate(store *client.Store, args []string) {
	fs := flag.NewFlagSet("agent update", flag.ExitOnError)
	display := fs.String("display", "", "显示名")
	caps := fs.String("caps", "", "能力声明（逗号分隔，替换旧声明）")
	model := fs.String("model", "", "模型名（写入/替换 extra_args 的 --model）")
	var rawArgs stringSliceFlag
	fs.Var(&rawArgs, "arg", "追加原始参数到 extra_args（可重复；值以 - 开头须用 -arg=值 形式）")
	_ = fs.Parse(reorderFlags(args))
	if fs.NArg() < 1 {
		usage()
	}
	name := fs.Arg(0)
	if *display == "" && *caps == "" && *model == "" && len(rawArgs) == 0 {
		log.Fatal("至少指定 -display / -caps / -model / -arg 之一")
	}
	cfg, err := store.LoadConfig()
	if err != nil || cfg == nil {
		log.Fatal("尚未 init，请先执行 agentmesh init")
	}
	for i := range cfg.Agents {
		if cfg.Agents[i].Name != name {
			continue
		}
		if *display != "" {
			cfg.Agents[i].Display = *display
		}
		if *caps != "" {
			cfg.Agents[i].Capabilities = splitCaps(*caps)
		}
		if *model != "" {
			cfg.Agents[i].ExtraArgs = setModelArg(cfg.Agents[i].ExtraArgs, *model)
		}
		if len(rawArgs) > 0 {
			cfg.Agents[i].ExtraArgs = appendArgs(cfg.Agents[i].ExtraArgs, rawArgs)
		}
		if err := store.SaveConfig(cfg); err != nil {
			log.Fatalf("保存配置失败: %v", err)
		}
		fmt.Printf("已更新 agent %s\n", name)
		return
	}
	log.Fatalf("agent %q 不存在，请先 agentmesh agent add %s <kind>", name, name)
}

// splitCaps 按逗号切分能力声明，去空白、丢空项。
func splitCaps(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// reorderFlags 把 flag（及其值）挪到参数列表前面，使 flag 写在位置参数
// 前后均可解析（Go flag 包默认遇第一个位置参数即停止解析）。
// 形如 `-display x` / `-caps=x` 的 token 视为 flag；其后非 flag token 视为其值。
func reorderFlags(args []string) []string {
	var flags, pos []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if strings.HasPrefix(a, "-") && a != "-" {
			flags = append(flags, a)
			if !strings.Contains(a, "=") && i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
				flags = append(flags, args[i+1])
				i++
			}
			continue
		}
		pos = append(pos, a)
	}
	return append(flags, pos...)
}

// stringSliceFlag 可重复的字符串 flag（如 -arg=a -arg=b）。
type stringSliceFlag []string

func (s *stringSliceFlag) String() string { return strings.Join(*s, ",") }
func (s *stringSliceFlag) Set(v string) error {
	*s = append(*s, v)
	return nil
}

// appendArgs 追加不重复的参数，保持幂等（重复执行 agent add 不会累积重复项）。
func appendArgs(extra, add []string) []string {
	out := slices.Clone(extra)
	for _, a := range add {
		if !slices.Contains(out, a) {
			out = append(out, a)
		}
	}
	return out
}

// setModelArg 在 extraArgs 中设置/替换 --model <model>：已有则改值，没有则追加；
// 多余的重复 --model 会被去掉。
func setModelArg(extra []string, model string) []string {
	out := make([]string, 0, len(extra)+2)
	replaced := false
	for i := 0; i < len(extra); i++ {
		if extra[i] == "--model" {
			if !replaced {
				out = append(out, "--model", model)
				replaced = true
			}
			if i+1 < len(extra) && extra[i+1] != "--model" {
				i++ // 跳过旧值
			}
			continue
		}
		out = append(out, extra[i])
	}
	if !replaced {
		out = append(out, "--model", model)
	}
	return out
}

func cmdStart(store *client.Store) {
	// 单实例锁：同一配置根下只允许一个 client。拿不到锁立即退出，避免同机多开。
	release, err := client.EnsureSingleton(store.Root)
	if err != nil {
		log.Fatalf("%v", err)
	}
	defer release()

	cfg, err := store.LoadConfig()
	if err != nil || cfg == nil || cfg.Token == "" {
		log.Fatal("请先执行 agentmesh init")
	}
	settings, err := store.LoadSettings()
	if err != nil {
		log.Fatalf("读取 settings.json 失败: %v", err)
	}
	client.LogExec = settings.LogExec
	api := client.NewAPIClient(settings.ServerURL, cfg.Token)
	statePath := filepath.Join(store.Root, "state.json")
	state := client.NewStateStore(statePath)

	runner := &client.Runner{Cfg: cfg, Store: store, API: api, Adapters: client.NewAdapters(), State: state}
	queue := client.NewQueue(runner, func(convID, body string) {
		_ = api.Notice(convID, body)
	}, state, 5)
	listener := &client.Listener{Cfg: cfg, Store: store, API: api, Queue: queue, State: state}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		sig := make(chan os.Signal, 1)
		signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
		<-sig
		fmt.Println("\n正在退出…")
		cancel()
	}()

	// 临时目录 TTL 清理：启动时清一次，之后每 24h 清一次（ttl<=0 表示禁用）。
	if ttl := settings.TmpTTL(); ttl > 0 {
		go func() {
			cleanupTmp(store, ttl)
			t := time.NewTicker(24 * time.Hour)
			defer t.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-t.C:
					cleanupTmp(store, ttl)
				}
			}
		}()
	}

	fmt.Printf("agentmesh client %q 已启动 → %s\n", cfg.ClientName, settings.ServerURL)
	if err := listener.Run(ctx); err != nil && err != context.Canceled {
		log.Fatal(err)
	}
	// 优雅退出：等待执行中与缓冲中的任务完成
	queue.Stop()
}

// cleanupTmp 清理超期未活动的会话临时目录并记录日志（出错只告警，不影响主流程）。
func cleanupTmp(store *client.Store, ttl time.Duration) {
	removed, err := store.CleanupTmp(ttl)
	if err != nil {
		log.Printf("清理临时目录出错: %v", err)
	}
	if len(removed) > 0 {
		log.Printf("已清理 %d 个超过 %v 未活动的临时目录: %v", len(removed), ttl, removed)
	}
}
