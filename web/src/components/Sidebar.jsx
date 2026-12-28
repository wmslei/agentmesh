import { useState } from "react";
import { api } from "../api";

export default function Sidebar({ conversations, activeId, onSelect, onCreated }) {
  const [creating, setCreating] = useState(false);
  const [title, setTitle] = useState("");
  const [description, setDescription] = useState("");
  const [error, setError] = useState("");

  const create = async (e) => {
    e.preventDefault();
    setError("");
    try {
      const conv = await api("/api/user/conversations", {
        method: "POST",
        body: { title, description },
      });
      setTitle("");
      setDescription("");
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