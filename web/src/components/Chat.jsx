import { useEffect, useRef, useState } from "react";
import { api, streamUrl } from "../api";
import { shortRepo } from "./Sidebar";

// detectMention 找到光标前最后一个未完成的 @ 提及；返回 { query, start } 或 null。
function detectMention(value, cursor) {
  const upto = value.slice(0, cursor);
  const at = upto.lastIndexOf("@");
  if (at === -1) return null;
  const query = upto.slice(at + 1);
  if (/[\s@]/.test(query)) return null;
  return { query, start: at };
}

export default function Chat({ conv, onClosed, onUpdated }) {
  const [messages, setMessages] = useState([]);
  const [roster, setRoster] = useState([]);
  const [draft, setDraft] = useState("");
  const [mention, setMention] = useState(null);
  const [mentionIdx, setMentionIdx] = useState(-1); // @ 菜单中 ↑↓ 高亮项下标
  const [error, setError] = useState("");
  const [gitModalOpen, setGitModalOpen] = useState(false);
  const [wsProvider, setWsProvider] = useState("");
  const [gitRepo, setGitRepo] = useState("");
  const [gitBranch, setGitBranch] = useState("");
  const [gitModalErr, setGitModalErr] = useState("");
  const [gitSaving, setGitSaving] = useState(false);
  const listRef = useRef(null);
  const inputRef = useRef(null);

  const openGitSettings = () => {
    const ws = conv.metadata?.workspace;
    setWsProvider(ws?.provider || "");
    setGitRepo(ws?.provider === "git" ? ws?.config?.repo || "" : "");
    setGitBranch(ws?.provider === "git" ? ws?.config?.branch || "" : "");
    setGitModalErr("");
    setGitModalOpen(true);
  };

  const saveGitSettings = async () => {
    setGitSaving(true);
    setGitModalErr("");
    // 工作区声明：provider 嵌套 + 不透明 config（框架不感知具体 provider 字段）
    let metadata = {};
    if (wsProvider === "git" && gitRepo.trim()) {
      const config = { repo: gitRepo.trim() };
      if (gitBranch.trim()) config.branch = gitBranch.trim();
      metadata = { workspace: { provider: "git", config } };
    }
    try {
      const updated = await api(`/api/user/conversations/${conv.id}/metadata`, {
        method: "PUT",
        body: { metadata },
      });
      if (onUpdated) onUpdated(updated);
      setGitModalOpen(false);
    } catch (err) {
      setGitModalErr(err.message);
    } finally {
      setGitSaving(false);
    }
  };

  // 切换会话：拉历史 + 名单
  useEffect(() => {
    setMessages([]);
    setDraft("");
    setMention(null);
    setMentionIdx(-1);
    setError("");
    api(`/api/user/conversations/${conv.id}/messages?after=0`)
      .then(setMessages)
      .catch(() => {});
    api(`/api/user/conversations/${conv.id}/roster`)
      .then(setRoster)
      .catch(() => {});
  }, [conv.id]);

  // SSE：新消息 + 名单变化
  useEffect(() => {
    const es = new EventSource(streamUrl("/api/users/stream"));
    es.addEventListener("message", (e) => {
      const data = JSON.parse(e.data);
      const msg = data.message;
      if (msg.conversation_id !== conv.id) return;
      setMessages((prev) =>
        prev.some((m) => m.id === msg.id) ? prev : [...prev, msg]
      );
    });
    es.addEventListener("roster_changed", () => {
      // roster 已是用户级（public ∪ 授权），事件负载不再权威，直接重拉
      api(`/api/user/conversations/${conv.id}/roster`)
        .then(setRoster)
        .catch(() => {});
    });
    es.addEventListener("conversation_closed", (e) => {
      const data = JSON.parse(e.data);
      if (data.conversation_id !== conv.id) return;
      if (onClosed) onClosed(conv.id);
    });
    return () => es.close();
  }, [conv.id, onClosed]);

  // 自动滚到底部
  useEffect(() => {
    const el = listRef.current;
    if (el) el.scrollTop = el.scrollHeight;
  }, [messages]);

  const onDraftChange = (e) => {
    const value = e.target.value;
    setDraft(value);
    setMention(detectMention(value, e.target.selectionStart));
    setMentionIdx(-1); // 查询词变化后重置高亮
  };

  const insertMention = (entry) => {
    const cursor = inputRef.current ? inputRef.current.selectionStart : draft.length;
    const next = draft.slice(0, mention.start) + entry.token + " " + draft.slice(cursor);
    setDraft(next);
    setMention(null);
    setMentionIdx(-1);
    if (inputRef.current) inputRef.current.focus();
  };

  const filtered = mention
    ? roster.filter(
        (r) =>
          r.token.toLowerCase().includes(mention.query.toLowerCase()) ||
          (r.display || "").toLowerCase().includes(mention.query.toLowerCase())
      )
    : [];

  const closed = conv.status === "closed";

  const send = async () => {
    const body = draft.trim();
    if (!body || closed) return;
    setDraft("");
    setMention(null);
    setError("");
    try {
      await api(`/api/user/conversations/${conv.id}/messages`, {
        method: "POST",
        body: { body },
      });
    } catch (err) {
      setError(err.message);
    }
  };

  const closeConv = async () => {
    if (!window.confirm("关闭后该会话不再接收任何新消息（终态，不可恢复），确定关闭？")) {
      return;
    }
    setError("");
    try {
      await api(`/api/user/conversations/${conv.id}/close`, { method: "POST" });
      if (onClosed) onClosed(conv.id);
    } catch (err) {
      setError(err.message);
    }
  };

  const onKeyDown = (e) => {
    // IME 组合输入中（如中文拼音）按键不触发发送/选择：
    // 此时的 Enter 是确认候选词，Esc 是取消组合（keyCode 229 兼容旧版浏览器）
    if (e.isComposing || e.keyCode === 229) return;
    const menuOpen = mention !== null && filtered.length > 0;
    if (menuOpen && (e.key === "ArrowDown" || e.key === "ArrowUp")) {
      e.preventDefault();
      const n = filtered.length;
      setMentionIdx((i) =>
        e.key === "ArrowDown" ? (i + 1) % n : (i - 1 + n) % n
      );
      return;
    }
    if (e.key === "Enter" && !e.shiftKey) {
      e.preventDefault();
      if (menuOpen && mentionIdx >= 0) {
        insertMention(filtered[mentionIdx]); // Enter 确认 ↑↓ 高亮项
      } else {
        send();
      }
      return;
    }
    if (menuOpen) {
      if (e.key === "Tab") {
        e.preventDefault();
        insertMention(filtered[mentionIdx >= 0 ? mentionIdx : 0]);
      } else if (e.key === "Escape") {
        setMention(null);
      }
    }
  };

  return (
    <section className="chat">
      <div className="chat-head">
        <strong>{conv.title}</strong>
        {conv.metadata?.workspace?.provider === "git" &&
          conv.metadata?.workspace?.config?.repo && (
            <span
              className="conv-git"
              title={
                conv.metadata.workspace.config.repo +
                (conv.metadata.workspace.config.branch
                  ? " @ " + conv.metadata.workspace.config.branch
                  : "")
              }
            >
              ⑂ {shortRepo(conv.metadata.workspace.config.repo)}
              {conv.metadata.workspace.config.branch
                ? "@" + conv.metadata.workspace.config.branch
                : ""}
            </span>
          )}
        {conv.description && <span className="muted"> {conv.description}</span>}
        {closed && <span className="chip offline">已关闭</span>}
        <span className="chat-roster">
          {roster.map((r) => (
            <span
              key={r.token}
              className={"chip " + (r.online ? "online" : "offline")}
              title={
                r.display + "（" + r.token + "）" +
                (r.capabilities && r.capabilities.length > 0
                  ? "\n擅长：" + r.capabilities.join("、")
                  : "")
              }
            >
              {r.display}
              {r.online ? "" : "（离线）"}
            </span>
          ))}
        </span>
        {!closed && (
          <>
            <button className="btn small" onClick={openGitSettings} title="配置 Git 协作（仓库/分支）">
              会话设置
            </button>
            <button className="btn danger small" onClick={closeConv} title="关闭后不再接收新消息（终态）">
              关闭会话
            </button>
          </>
        )}
      </div>

      <div className="msg-list" ref={listRef}>
        {messages.map((m) => (
          <MessageItem key={m.id} msg={m} />
        ))}
        {messages.length === 0 && (
          <div className="empty muted">暂无消息，发一条 @ 某个 Agent 试试</div>
        )}
      </div>

      <div className="composer">
        {mention && filtered.length > 0 && (
          <ul className="mention-menu">
            {filtered.map((r, i) => (
              <li
                key={r.token}
                className={i === mentionIdx ? "active" : ""}
                ref={(el) => {
                  if (el && i === mentionIdx) el.scrollIntoView({ block: "nearest" });
                }}
                onMouseDown={(e) => {
                  e.preventDefault();
                  insertMention(r);
                }}
              >
                <span>{r.display}</span>
                <code>{r.token}</code>
                {r.capabilities && r.capabilities.length > 0 && (
                  <span className="muted mention-caps">擅长：{r.capabilities.join("、")}</span>
                )}
                {!r.online && <em>离线</em>}
              </li>
            ))}
          </ul>
        )}
        {error && <div className="error">{error}</div>}
        {closed ? (
          <div className="muted closed-hint">会话已关闭，不再接收新消息。</div>
        ) : (
          <>
            <textarea
              ref={inputRef}
              value={draft}
              onChange={onDraftChange}
              onKeyDown={onKeyDown}
              placeholder="输入消息，@ 可提及 Agent（↑↓ 选择，Tab 补全，Enter 发送，Shift+Enter 换行）"
              rows={3}
            />
            <button className="btn primary" onClick={send}>
              发送
            </button>
          </>
        )}
      </div>

      {gitModalOpen && (
        <div className="modal-mask" onClick={() => setGitModalOpen(false)}>
          <div className="modal" onClick={(e) => e.stopPropagation()}>
            <h3>会话设置 · 工作区</h3>
            <label>工作区类型</label>
            <select
              value={wsProvider}
              onChange={(e) => setWsProvider(e.target.value)}
            >
              <option value="">无（client 本地目录）</option>
              <option value="git">Git 仓库</option>
            </select>
            <label>仓库地址</label>
            <input
              value={gitRepo}
              onChange={(e) => setGitRepo(e.target.value)}
              placeholder="https://github.com/owner/repo.git 或 git@host:owner/repo.git"
              disabled={wsProvider !== "git"}
              autoFocus
            />
            <label>协作分支</label>
            <input
              value={gitBranch}
              onChange={(e) => setGitBranch(e.target.value)}
              placeholder="可选；留空 = 远端默认分支（origin/HEAD）"
              disabled={wsProvider !== "git" || !gitRepo.trim()}
            />
            <p className="muted modal-hint">
              Agent 的改动由 client 自动提交并推送；分支留空时使用远端默认分支。
              同一仓库默认只能被一个进行中的会话占用——同仓库开多个会话请显式声明互不相同的分支；清空并保存即移除配置。
            </p>
            {gitModalErr && <div className="error">{gitModalErr}</div>}
            <div className="modal-actions">
              <button className="btn" onClick={() => setGitModalOpen(false)}>
                取消
              </button>
              <button
                className="btn primary"
                onClick={saveGitSettings}
                disabled={gitSaving}
              >
                {gitSaving ? "保存中…" : "保存"}
              </button>
            </div>
          </div>
        </div>
      )}
    </section>
  );
}

function MessageItem({ msg }) {
  // 长消息默认折叠，点击展开（阈值：约 15 行或 900 字符）
  const long = msg.body.length > 900 || msg.body.split("\n").length > 15;
  const [expanded, setExpanded] = useState(false);
  if (!msg.sender) {
    return <div className="msg system">{msg.body}</div>;
  }
  const s = msg.sender;
  return (
    <div className={"msg " + s.kind}>
      <div className="msg-head">
        <span className="msg-author">{s.display}</span>
        {s.kind === "agent" && s.token && <code className="msg-token">{s.token}</code>}
        <span className="msg-time muted">{(msg.created_at || "").slice(11, 19)} UTC</span>
      </div>
      <div className={"msg-body" + (long && !expanded ? " collapsed" : "")}>
        {renderMsgBody(s, msg)}
      </div>
      {long && (
        <button className="msg-toggle" onClick={() => setExpanded(!expanded)}>
          {expanded ? "收起 ▴" : "展开全文 ▾"}
        </button>
      )}
    </div>
  );
}

// renderMsgBody 淡化 agent 回复开头复述自己 token 的回声（模型常把任务里的
// @token 原样抄进回复），并高亮正文中对其他 agent 的 mention（合法转交）。
function renderMsgBody(s, msg) {
  let body = msg.body;
  let echo = null;
  if (s.kind === "agent" && s.token) {
    const trimmed = body.replace(/^\s+/, "");
    if (trimmed.startsWith(s.token)) {
      echo = <span className="echo-token">{s.token}</span>;
      body = trimmed.slice(s.token.length);
    }
  }
  return (
    <>
      {echo}
      {highlightMentions(body, msg.mentions)}
    </>
  );
}

// highlightMentions 高亮正文中 server 解析落库的 @token（结构化 mentions）。
// 不用正则自行猜测：未命中字典的 @xxx 保持纯文本，与 server 路由口径一致。
function highlightMentions(body, mentions) {
  if (!mentions || mentions.length === 0) return body;
  const tokens = [...new Set(mentions.map((m) => m.token))].sort(
    (a, b) => b.length - a.length // 长 token 优先，避免短 token 截断长的
  );
  const re = new RegExp("(" + tokens.map(escapeRegExp).join("|") + ")", "g");
  const set = new Set(tokens);
  return body.split(re).map((part, i) =>
    set.has(part) ? (
      <span key={i} className="mention">
        {part}
      </span>
    ) : (
      part
    )
  );
}

function escapeRegExp(s) {
  return s.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
}