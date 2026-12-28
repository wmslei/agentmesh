import { useState } from "react";
import { api } from "../api";

// shortRepo 取仓库地址最后两段作短显示（github.com/owner/repo → owner/repo）。
export function shortRepo(repo) {
  const parts = String(repo).split("/").filter(Boolean);
  return parts.slice(-2).join("/");
}

export default function Sidebar({ conversations, activeId, onSelect, onCreated }) {
  const [creating, setCreating] = useState(false);
  const [title, setTitle] = useState("");
  const [description, setDescription] = useState("");
  const [gitRepo, setGitRepo] = useState("");
  const [gitBranch, setGitBranch] = useState("");
  const [error, setError] = useState("");

  const create = async (e) => {
    e.preventDefault();
    setError("");
    const body = { title, description };
    const metadata = {};
    if (gitRepo.trim()) metadata.git_repo = gitRepo.trim();
    if (gitBranch.trim()) metadata.git_branch = gitBranch.trim();
    if (Object.keys(metadata).length > 0) body.metadata = metadata;
    try {
      const conv = await api("/api/user/conversations", {
        method: "POST",
        body,
      });
      setTitle("");
      setDescription("");
      setGitRepo("");
      setGitBranch("");
      setCreating(false);
      onCreated(conv);
    } catch (err) {
      setError(err.message);
    }
  };

  return (
    <aside className="sidebar">
      <div className="sidebar-head">
        <span>会话</span>
        <button className="btn small" onClick={() => setCreating((v) => !v)}>
          + 新建
        </button>
      </div>
      {creating && (
        <form className="conv-form" onSubmit={create}>
          <input
            value={title}
            onChange={(e) => setTitle(e.target.value)}
            placeholder="会话名称（必填）"
            autoFocus
          />
          <input
            value={description}
            onChange={(e) => setDescription(e.target.value)}
            placeholder="描述（可选）"
          />
          <input
            value={gitRepo}
            onChange={(e) => setGitRepo(e.target.value)}
            placeholder="Git 仓库地址（可选，https/ssh）"
          />
          <input
            value={gitBranch}
            onChange={(e) => setGitBranch(e.target.value)}
            placeholder="协作分支（可选，留空=远端默认分支）"
            disabled={!gitRepo.trim()}
          />
          {error && <div className="error">{error}</div>}
          <button className="btn primary small">创建</button>
        </form>
      )}
      <ul className="conv-list">
        {conversations.map((c) => (
          <li
            key={c.id}
            className={c.id === activeId ? "active" : ""}
            onClick={() => onSelect(c)}
          >
            <div className="conv-title">
              {c.title}
              {c.status === "closed" && <span className="conv-closed">已关闭</span>}
              {c.metadata && c.metadata.git_repo && (
                <span
                  className="conv-git"
                  title={
                    c.metadata.git_repo +
                    (c.metadata.git_branch ? " @ " + c.metadata.git_branch : "")
                  }
                >
                  ⑂ {shortRepo(c.metadata.git_repo)}
                  {c.metadata.git_branch ? "@" + c.metadata.git_branch : ""}
                </span>
              )}
            </div>
            <div className="conv-meta">
              {c.id}
              {c.owner_name ? ` · ${c.owner_name}` : ""}
            </div>
          </li>
        ))}
        {conversations.length === 0 && (
          <li className="conv-empty muted">还没有会话</li>
        )}
      </ul>
    </aside>
  );
}