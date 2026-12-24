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
	"sort"
	"strings"
	"syscall"

	"agentmesh/client"
	"agentmesh/protocol"
)

func usage() {
	fmt.Fprintf(os.Stderr, `agentmesh client 用法:
  agentmesh init [-server <URL>] -token <device_token>
                 初始化本地配置并探测本地 agent；
                 device token 在 server 管理页面创建 client 后获得，
                 注册名由 server 从 token 推导，无需其他参数
  agentmesh bind -cwd <dir> <conversation_id>
                 绑定本地目录到会话
  agentmesh unbind <conversation_id>
  agentmesh agents
                 列出本地配置的 agent
  agentmesh agent add [-display <文本>] <name> <kind>
                 添加一个 agent（幂等，重复添加会更新；kind: claude-code/copilot/codex/echo）
  agentmesh start
                 启动监听并处理任务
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
	_ = fs.Parse(args)
	if fs.NArg() < 1 || *cwd == "" {
		usage()
	}
	convID := fs.Arg(0)
	abs, err := filepath.Abs(*cwd)
	if err != nil {
		log.Fatalf("解析目录失败: %v", err)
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
	default:
		usage()
	}
}

// cmdAgentAdd 添加一个 agent 到本地配置（默认启用）。幂等：重复添加会更新而非报错。
// kind 必须是 client 已支持的适配器类型。
func cmdAgentAdd(store *client.Store, args []string) {
	fs := flag.NewFlagSet("agent add", flag.ExitOnError)
	display := fs.String("display", "", "显示名（缺省用 agent name）")
	_ = fs.Parse(args)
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
	cfg.Agents = append(cfg.Agents, client.AgentConfig{
		Name: name, Kind: kind, Display: d, Enabled: true,
	})
	if err := store.SaveConfig(cfg); err != nil {
		log.Fatalf("保存配置失败: %v", err)
	}
	fmt.Printf("已添加 agent %s (kind=%s, enabled)\n", name, kind)
}

func cmdStart(store *client.Store) {
	cfg, err := store.LoadConfig()
	if err != nil || cfg == nil || cfg.Token == "" {
		log.Fatal("请先执行 agentmesh init")
	}
	settings, err := store.LoadSettings()
	if err != nil {
		log.Fatalf("读取 settings.json 失败: %v", err)
	}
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

	fmt.Printf("agentmesh client %q 已启动 → %s\n", cfg.ClientName, settings.ServerURL)
	if err := listener.Run(ctx); err != nil && err != context.Canceled {
		log.Fatal(err)
	}
	// 优雅退出：等待执行中与缓冲中的任务完成
	queue.Stop()
}
