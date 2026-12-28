package protocol

import (
	"fmt"
	"strings"
)

// 本文件提供 git provider 的通用工具（NormalizeGitRepo / ValidateGitBranch），
// 供 server 侧 git 适配器与 client 侧 GitProvider 共用，保证两侧口径一致。
// metadata 的类型定义见 workspace.go。

// NormalizeGitRepo 把远端仓库地址归一化为可比较的规范形 host/path。
// 支持 https://host[:port]/path、ssh://user@host/path、scp 风格 git@host:path、
// 省略协议的 host/path。规则：去协议/userinfo/端口、host 小写、去尾部 /、
// 去 .git 后缀；path 保持大小写。本地路径（含 Windows 盘符/反斜杠）不是
// 合法远端地址，归一化结果为空串，调用方据此拒绝。
// server 写入前归一化存储，client 比较 origin 时用同一函数，保证两侧口径一致。
func NormalizeGitRepo(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" || strings.Contains(s, "\\") {
		return "" // 空串或 Windows 本地路径
	}
	hasScheme := false
	if i := strings.Index(s, "://"); i >= 0 {
		s, hasScheme = s[i+3:], true
	}
	s = strings.TrimRight(s, "/")
	// 去 userinfo：带协议时 @ 在第一个 / 之前即为 userinfo（可含 :port 或 user:pass）；
	// 无协议（scp 风格）时 @ 必须出现在第一个 / 或 : 之前才算 userinfo
	if i := strings.Index(s, "@"); i >= 0 {
		if hasScheme {
			if strings.IndexByte(s[:i], '/') == -1 {
				s = s[i+1:]
			}
		} else if strings.IndexAny(s[:i], "/:") == -1 {
			s = s[i+1:]
		}
	}
	// scp 风格 [user@]host:path → host/path（无协议时，: 在第一个 / 之前才是分隔符）
	if !hasScheme {
		if i := strings.Index(s, ":"); i >= 0 && strings.IndexAny(s[:i], "/") == -1 {
			s = s[:i] + "/" + s[i+1:]
		}
	}
	authority, path := s, ""
	if i := strings.Index(s, "/"); i >= 0 {
		authority, path = s[:i], s[i:]
	}
	if hasScheme {
		// 带协议时 authority 里的 : 是端口，去掉
		if i := strings.Index(authority, ":"); i >= 0 {
			authority = authority[:i]
		}
	}
	host := strings.ToLower(authority)
	if host == "" {
		return "" // 本地路径（以 / 开头）或残缺地址
	}
	if strings.Trim(path, "/") == "" {
		return "" // 只有 host 没有路径：不是合法仓库地址
	}
	path = strings.TrimSuffix(path, ".git")
	return host + path
}

// ValidateGitBranch 校验分支名（git check-ref-format 的实用子集）。
// client 执行前会再校验一次（防御手改 server 数据/旧数据）。
func ValidateGitBranch(name string) error {
	if name == "" {
		return fmt.Errorf("git_branch 不能为空")
	}
	if len(name) > 255 {
		return fmt.Errorf("分支名 %q 过长（上限 255）", name)
	}
	if strings.HasPrefix(name, "-") || strings.HasPrefix(name, "/") || strings.HasSuffix(name, "/") {
		return fmt.Errorf("分支名 %q 非法：不能以 - 或 / 开头/结尾", name)
	}
	if strings.ContainsAny(name, " \t\n~^:?*[\\") {
		return fmt.Errorf("分支名 %q 非法：包含空白或 ~^:?*[]\\ 等字符", name)
	}
	if strings.Contains(name, "..") || strings.Contains(name, "//") || strings.Contains(name, "@{") {
		return fmt.Errorf("分支名 %q 非法：不能包含 ..、// 或 @{", name)
	}
	if strings.HasSuffix(name, ".") || strings.HasSuffix(name, ".lock") || name == "@" {
		return fmt.Errorf("分支名 %q 非法", name)
	}
	return nil
}
