import { useCallback, useEffect, useState } from "react";
import { api, clearToken, getToken, setToken, streamUrl } from "./api";
import Login from "./components/Login";
import Sidebar from "./components/Sidebar";
import Chat from "./components/Chat";
import Clients from "./components/Clients";
import Perms from "./components/Perms";

export default function App() {
  const [user, setUser] = useState(null);
  const [booting, setBooting] = useState(true);
  const [view, setView] = useState("chat"); // chat | clients | perms
  const [conversations, setConversations] = useState([]);
  const [activeConv, setActiveConv] = useState(null);

  // 启动时用已有 token 恢复登录态
  useEffect(() => {
    if (!getToken()) {
      setBooting(false);
      return;
    }
    api("/api/auth/me")
      .then(setUser)
      .catch(() => clearToken())
      .finally(() => setBooting(false));
  }, []);

  useEffect(() => {
    const onLogout = () => {
      setUser(null);
      setActiveConv(null);
    };
    window.addEventListener("agentmesh:logout", onLogout);
    return () => window.removeEventListener("agentmesh:logout", onLogout);
  }, []);

  const loadConversations = useCallback(() => {
    if (!user) return;
    api("/api/user/conversations").then(setConversations).catch(() => {});
  }, [user]);

  useEffect(loadConversations, [loadConversations]);

  // 会话关闭（本人操作或他人/admin 操作经 SSE 送达）：列表与当前会话同步置为 closed
  const handleConversationClosed = useCallback((convId) => {
    setConversations((prev) =>
      prev.map((c) => (c.id === convId ? { ...c, status: "closed" } : c))
    );
    setActiveConv((prev) =>
      prev && prev.id === convId ? { ...prev, status: "closed" } : prev
    );
  }, []);

  // 会话 metadata 更新（本人 PUT 响应或他人/admin 操作经 SSE 送达）：
  // metadata 可能为 null（清空配置），而 omitempty 会省略该键，需显式覆盖。
  const handleConvUpdated = useCallback((updated) => {
    if (!updated || !updated.id) return;
    const merge = (c) =>
      c.id === updated.id
        ? { ...c, ...updated, metadata: updated.metadata || null }
        : c;
    setConversations((prev) => prev.map(merge));
    setActiveConv((prev) => (prev ? merge(prev) : prev));
  }, []);

  // 顶层 SSE：监听会话更新（metadata 变更广播），登录期间保持连接
  useEffect(() => {
    if (!user) return;
    const es = new EventSource(streamUrl("/api/users/stream"));
    es.addEventListener("conversation_updated", (e) => {
      const data = JSON.parse(e.data);
      if (data.conv) handleConvUpdated(data.conv);
    });
    return () => es.close();
  }, [user, handleConvUpdated]);

  const handleAuthed = (resp) => {
    setToken(resp.token);
    setUser(resp.user);
  };

  const logout = async () => {
    try {
      await api("/api/auth/logout", { method: "POST" });
    } catch {
      /* 忽略：本地 token 无论如何都要清 */
    }
    clearToken();
    setUser(null);
    setActiveConv(null);
  };

  if (booting) return <div className="booting">加载中…</div>;
  if (!user) return <Login onAuthed={handleAuthed} />;

  return (
    <div className="app">
      <header className="topbar">
        <span className="logo">agentmesh</span>
        <nav>
          <button
            className={view === "chat" ? "tab active" : "tab"}
            onClick={() => setView("chat")}
          >
            会话
          </button>
          {user.role === "admin" && (
            <button
              className={view === "clients" ? "tab active" : "tab"}
              onClick={() => setView("clients")}
            >
              Clients
            </button>
          )}
          {user.role === "admin" && (
            <button
              className={view === "perms" ? "tab active" : "tab"}
              onClick={() => setView("perms")}
            >
              权限
            </button>
          )}
        </nav>
        <span className="who">
          {user.username}
          {user.role === "admin" ? "（admin）" : ""}
        </span>
        <button className="btn" onClick={logout}>
          退出
        </button>
      </header>

      {view === "clients" ? (
        <Clients />
      ) : view === "perms" ? (
        <Perms />
      ) : (
        <div className="main">
          <Sidebar
            conversations={conversations}
            activeId={activeConv && activeConv.id}
            onSelect={setActiveConv}
            onCreated={(conv) => {
              loadConversations();
              setActiveConv(conv);
            }}
          />
          {activeConv ? (
            <Chat
              conv={activeConv}
              onClosed={handleConversationClosed}
              onUpdated={handleConvUpdated}
            />
          ) : (
            <div className="empty">在左侧选择或创建一个会话</div>
          )}
        </div>
      )}
    </div>
  );
}