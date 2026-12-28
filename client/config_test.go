package client

import "testing"

func TestFindCwdOwner(t *testing.T) {
	store := &Store{Root: t.TempDir()}
	mustSave := func(p *Project) {
		t.Helper()
		if err := store.SaveProject(p); err != nil {
			t.Fatalf("SaveProject: %v", err)
		}
	}

	// 空仓库：无冲突。
	if owner, err := store.FindCwdOwner("/tmp/a", "convX"); err != nil || owner != nil {
		t.Fatalf("空仓库应无冲突: owner=%v err=%v", owner, err)
	}

	mustSave(&Project{ConversationID: "convA", Cwd: "/tmp/shared", Enabled: true})

	// 其他会话绑定同一目录 → 找到占用者。
	owner, err := store.FindCwdOwner("/tmp/shared", "convB")
	if err != nil {
		t.Fatalf("FindCwdOwner: %v", err)
	}
	if owner == nil || owner.ConversationID != "convA" {
		t.Fatalf("应找到占用者 convA, got %v", owner)
	}

	// exceptConvID 排除自身 → 无冲突。
	if owner, err := store.FindCwdOwner("/tmp/shared", "convA"); err != nil || owner != nil {
		t.Fatalf("排除自身后应无冲突: owner=%v err=%v", owner, err)
	}

	// 路径归一化：尾斜杠视为同一目录。
	if owner, err := store.FindCwdOwner("/tmp/shared/", "convB"); err != nil || owner == nil {
		t.Fatalf("尾斜杠应视为同一目录: owner=%v err=%v", owner, err)
	}

	// 不同目录 → 无冲突。
	if owner, err := store.FindCwdOwner("/tmp/other", "convB"); err != nil || owner != nil {
		t.Fatalf("不同目录应无冲突: owner=%v err=%v", owner, err)
	}

	// 禁用的项目不构成运行时冲突（不会执行 agent）。
	mustSave(&Project{ConversationID: "convC", Cwd: "/tmp/disabled", Enabled: false})
	if owner, err := store.FindCwdOwner("/tmp/disabled", "convX"); err != nil || owner != nil {
		t.Fatalf("禁用项目应被忽略: owner=%v err=%v", owner, err)
	}
}