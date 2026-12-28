package protocol

import "testing"

func TestNormalizeGitRepo(t *testing.T) {
	cases := []struct{ in, want string }{
		// https 常见形式
		{"https://github.com/owner/repo.git", "github.com/owner/repo"},
		{"https://github.com/owner/repo", "github.com/owner/repo"},
		{"http://github.com/owner/repo.git", "github.com/owner/repo"},
		// host 大小写归一，path 保持
		{"https://GitHub.COM/Owner/Repo.git", "github.com/Owner/Repo"},
		// 端口剥离（仅带协议时）
		{"https://github.com:443/owner/repo.git", "github.com/owner/repo"},
		{"ssh://git@gitlab.com:2222/group/sub/repo.git", "gitlab.com/group/sub/repo"},
		// userinfo 剥离（含 user:pass 形式）
		{"https://token:x@github.com/owner/repo.git", "github.com/owner/repo"},
		// scp 风格
		{"git@github.com:owner/repo.git", "github.com/owner/repo"},
		{"git@gitlab.com:group/repo.git", "gitlab.com/group/repo"},
		// 无协议
		{"github.com/owner/repo", "github.com/owner/repo"},
		// 尾部斜杠与 .git 后缀
		{"https://github.com/owner/repo.git/", "github.com/owner/repo"},
		{"https://github.com/owner/repo/", "github.com/owner/repo"},
		// 本地路径/非法形式 → 空串
		{"/home/user/repo", ""},
		{"C:\\Users\\repo", ""},
		{"", ""},
		{"   ", ""},
		{"https://github.com", ""}, // 只有 host 无 path
		{"git@github.com:", ""},    // scp 空 path
	}
	for _, c := range cases {
		if got := NormalizeGitRepo(c.in); got != c.want {
			t.Errorf("NormalizeGitRepo(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestNormalizeGitRepoIdempotent(t *testing.T) {
	// 归一化结果再归一化应不变（client 比较 origin 时两侧同口径）
	for _, s := range []string{
		"https://github.com/owner/repo.git",
		"git@github.com:owner/repo.git",
		"ssh://git@host:2222/a/b.git",
	} {
		once := NormalizeGitRepo(s)
		if twice := NormalizeGitRepo(once); twice != once {
			t.Errorf("NormalizeGitRepo not idempotent for %q: %q -> %q", s, once, twice)
		}
	}
}

func TestValidateGitBranch(t *testing.T) {
	ok := []string{"main", "feature/x", "release-1.0", "v2", "a.b.c", "9main"}
	for _, name := range ok {
		if err := ValidateGitBranch(name); err != nil {
			t.Errorf("ValidateGitBranch(%q) unexpected error: %v", name, err)
		}
	}
	bad := []string{
		"", "-x", "/x", "x/", "has space", "ta~b", "ca^p", "co:lon",
		"que?st", "ast*er", "[br]", "back\\slash", "a..b", "a//b",
		"ref@{u}", "trailing.", "x.lock", "@",
	}
	for _, name := range bad {
		if err := ValidateGitBranch(name); err == nil {
			t.Errorf("ValidateGitBranch(%q) expected error, got nil", name)
		}
	}
}
