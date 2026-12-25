package client

import (
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"strings"
)

// NewAdapters 按 agent kind 构造适配器。Command 非空时覆盖默认二进制名。
func NewAdapters() map[string]Adapter {
	return map[string]Adapter{
		"claude-code": &cliAdapter{bin: "claude", resolve: resolveOr, nativeSystem: true},
		"codex":       &cliAdapter{bin: "codex", resolve: resolveOr},
		"copilot":     &cliAdapter{bin: "copilot", resolve: resolveOr},
		"echo":        &echoAdapter{},
	}
}

func resolveOr(cfg *AgentConfig, fallback string) string {
	if cfg.Command != "" {
		return cfg.Command
	}
	return fallback
}

// ---------- echo：测试用 agent，永远可用 ----------

type echoAdapter struct{}

func (echoAdapter) Probe(context.Context) error { return nil }

func (echoAdapter) Run(_ context.Context, _ *AgentConfig, spec RunSpec) (string, error) {
	// 摘要中去掉 @，避免测试 agent 的回复文本再次触发 mention 路由
	summary := strings.ReplaceAll(strings.TrimSpace(spec.CurrentMessage), "@", "")
	return fmt.Sprintf("echo: 收到任务。当前消息摘要：%.120s", summary), nil
}

// ---------- cliAdapter：通用"起进程收 stdout"适配器 ----------

type cliAdapter struct {
	bin     string // 默认二进制名
	resolve func(*AgentConfig, string) string
	// promptInArgs：该 CLI 要求 prompt 作为命令行参数（copilot -p PROMPT）；
	// 缺省 prompt 经 stdin 传入（claude -p / codex exec -）。
	promptInArgs bool
	// nativeSystem：该 CLI 支持用原生 flag 传 system prompt
	// （claude --append-system-prompt）。为 false 时 system prompt
	// 前置拼入 prompt 正文（codex exec / copilot -p 无此 flag）。
	nativeSystem bool
}

// Probe 检查二进制是否存在于 PATH。
// 登录态类检查（如 claude 的鉴权）留给首次执行时报错。
func (a *cliAdapter) Probe(ctx context.Context) error {
	_ = ctx
	if _, err := exec.LookPath(a.bin); err != nil {
		return fmt.Errorf("本地未找到 %q 命令（可安装或在配置中指定 command）", a.bin)
	}
	return nil
}

// args 返回 kind 对应的非交互参数（按默认二进制名判断，与 Command 覆盖无关）。
func (a *cliAdapter) args(sysPrompt string) []string {
	switch a.bin {
	case "claude":
		// 非交互模式，JSON 输出便于解析 result 字段；prompt 走 stdin；
		// system prompt 用原生 flag 追加（保留 claude 自身系统提示词）
		args := []string{"-p", "--output-format", "json"}
		if sysPrompt != "" {
			args = append(args, "--append-system-prompt", sysPrompt)
		}
		return args
	case "codex":
		// 非交互 exec，- 表示从 stdin 读 prompt。
		// --skip-git-repo-check：工作目录由用户 bind -cwd 显式绑定，视为已信任，
		// 否则非 git 仓库目录会被 codex 拒绝执行。
		return []string{"exec", "--skip-git-repo-check", "-"}
	case "copilot":
		// 无 -p 时 copilot 从 stdin 读 prompt（-p PROMPT 走 argv，
		// 长会话转写会超出系统单参数长度限制：Linux 单参数上限 128KB）；
		// -s 只输出正文（无会话元数据）；--no-ask-user 避免无人值守时卡在提问上
		return []string{"-s", "--no-ask-user"}
	}
	return nil
}

func (a *cliAdapter) Run(ctx context.Context, cfg *AgentConfig, spec RunSpec) (string, error) {
	bin := a.resolve(cfg, a.bin)
	// 原生支持 system prompt flag 的 CLI 不在正文里重复注入
	bodySys := spec.SystemPrompt
	if a.nativeSystem {
		bodySys = ""
	}
	prompt := buildPrompt(spec, bodySys)
	args := append(a.args(spec.SystemPrompt), cfg.ExtraArgs...)
	stdin := prompt
	if a.promptInArgs {
		stdin = ""
	}
	out, err := runCommand(ctx, bin, args, stdin, spec.Cwd)
	if err != nil {
		return "", err
	}
	if a.bin == "claude" {
		return parseClaudeJSON(out), nil
	}
	return strings.TrimSpace(out), nil
}

// parseClaudeJSON 从 claude --output-format json 输出中提取 result 字段。
// 输出可能混有警告等非 JSON 行（如自定义模型时的 unrecognized_model 提示），
// 因此逐行解析，取第一条含非空 result 的 JSON 行；都解析不出则退回原文。
func parseClaudeJSON(out string) string {
	fallback := strings.TrimSpace(out)
	for _, line := range strings.Split(fallback, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "{") {
			continue
		}
		var v struct {
			Result string `json:"result"`
		}
		if err := json.Unmarshal([]byte(line), &v); err == nil && v.Result != "" {
			return v.Result
		}
	}
	return fallback
}
