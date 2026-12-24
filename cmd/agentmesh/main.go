// Command agentmesh 是 client 命令行：init / bind / unbind / agents / start。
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
	"strings"
	"syscall"

	"agentmesh/client"
)

func usage() {
	fmt.Fprintf(os.Stderr, `agentmesh client 用法:
  agentmesh init [-server <URL>] [-name <client_name>] [-token <token>] [-admin-token <t>]
                 初始化本地配置并探测本地 agent；
                 -token 流程可省略 -name（注册名由 server 从 device token 推导）
  agentmesh bind -cwd <dir> <conversation_id>
                 绑定本地目录到会话
  agentmesh unbind <conversation_id>
  agentmesh agents
                 列出本地配置的 agent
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
	case "start":
		cmdStart(store)
	default:
		usage()
	}
}

func cmdInit(store *client.Store, args []string) {
	fs := flag.NewFlagSet("init", flag.ExitOnError)
	serverURL := fs.String("server", "", "server 地址（写入 ~/.agentmesh/settings.json，缺省 "+client.DefaultServerURL+"）")
	name := fs.String("name", "", "client 名称（全局唯一；-token 流程可省略，由 server 从 device token 推导）")
	token := fs.String("token", "", "已有设备 token（提供则跳过 server 初始化）")
	adminToken := fs.String("admin-token", os.Getenv("AGENTMESH_ADMIN_TOKEN"), "server 管理 token")
	display := fs.String("display", "", "展示名（可缺省）")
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
	if *display != "" {
		cfg.Display = *display
	}

	switch {
	case *token != "":
		cfg.Token = *token
	case cfg.Token != "":
		// 幂等：已有设备 token 则跳过 server 初始化（重新签发请删除 config.json 或显式传 -token）
		fmt.Fprintln(os.Stderr, "已有设备 token，跳过 server 初始化")
	default:
		if *name == "" {
			log.Fatal("初始化流程需要 -name（或改用 -token 携带设备 token，此时 -name 可省略）")
		}
		api := client.NewAPIClient(settings.ServerURL, *adminToken)
		resp, err := api.InitClient(*adminToken, *name, *display)
		if err != nil {
			log.Fatalf("向 server 初始化 client 失败: %v", err)
		}
		cfg.Token = resp.Token
		cfg.ClientName = *name
	}

	// 有设备 token 时向 server 反查规范身份（name/display）：
	// server 以 token 推导注册名，本地无需重复配置 -name。
	if cfg.Token != "" {
		api := client.NewAPIClient(settings.ServerURL, cfg.Token)
		info, err := api.WhoAmI()
		switch {
		case err == nil:
			if *name != "" && *name != info.Name {
				log.Fatalf("-name %q 与 server 注册名 %q 不一致；可省略 -name 由 server 从 token 推导", *name, info.Name)
			}
			cfg.ClientName = info.Name
			if cfg.Display == "" {
				cfg.Display = info.Display
			}
		case strings.Contains(err.Error(), "server 401"):
			log.Fatalf("device token 无效（可能已被 server 删除）: %v", err)
		default:
			if *name != "" {
				cfg.ClientName = *name
			}
			fmt.Fprintf(os.Stderr, "警告: 未能从 server 反查注册名（%v），首次成功连接后会自动补齐\n", err)
		}
	}

	// 探测本地 agent：默认 claude/codex/copilot + 永远可用的 echo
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
		{Name: "echo", Kind: "echo", Display: "Echo（测试）", Enabled: true},
	}
	for _, d := range defaults {
		if _, ok := byName[d.Name]; !ok {
			// claude/codex 有二进制则默认启用
			if d.Kind == "echo" || binaryExists(d.Kind) {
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
