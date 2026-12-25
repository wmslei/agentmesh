import { useCallback, useEffect, useState } from "react";
import { api } from "../api";

// Perms 管理员权限页：
//  - agent public 开关（public = 所有用户可 @，默认 private）
//  - 用户级授权（private agent 需逐个授权；admin 不受限）
// 权限键是 (client_id, agent_name)，与 @token 一致。
export default function Perms() {
  const [users, setUsers] = useState([]);
  const [agents, setAgents] = useState([]);
  const [grants, setGrants] = useState({}); // userId → Set("clientID/agentName")
  const [error, setError] = useState("");

  const key = (clientId, agentName) => `${clientId}/${agentName}`;

  const load = useCallback(async () => {
    setError("");
    try {
      const [u, a] = await Promise.all([
        api("/api/admin/users"),
        api("/api/agents"),
      ]);
      setUsers(u);
      setAgents(a);
      const g = {};
      await Promise.all(
        u
          .filter((x) => x.role !== "admin")
          .map(async (x) => {
            const list = await api(`/api/admin/users/${x.id}/grants`);
            g[x.id] = new Set(list.map((r) => key(r.client_id, r.agent_name)));
          })
      );
      setGrants(g);
    } catch (err) {
      setError(err.message);
    }
  }, []);

  useEffect(() => {
    load();
  }, [load]);

  const togglePublic = async (agent) => {
    setError("");
    try {
      await api("/api/admin/agents/public", {
        method: "PUT",
        body: {
          client_id: agent.client_id,
          agent_name: agent.agent_name,
          is_public: !agent.is_public,
        },
      });
      load();
    } catch (err) {
      setError(err.message);
    }
  };

  const toggleGrant = async (userId, agent) => {
    setError("");
    const cur = grants[userId] || new Set();
    const k = key(agent.client_id, agent.agent_name);
    const next = new Set(cur);
    if (next.has(k)) next.delete(k);
    else next.add(k);
    // 乐观更新，失败回滚（重新 load）
    setGrants({ ...grants, [userId]: next });
    try {
      await api(`/api/admin/users/${userId}/grants`, {
        method: "PUT",
        body: {
          agents: [...next].map((x) => {
            const i = x.indexOf("/");
            return { client_id: x.slice(0, i), agent_name: x.slice(i + 1) };
          }),
        },
      });
    } catch (err) {
      setError(err.message);
      load();
    }
  };

  if (error && users.length === 0) return <div className="perms-error">{error}</div>;

  return (
    <div className="perms">
      <h2>Agent 权限</h2>
      <p className="perms-hint">
        public agent 所有用户可 @；private agent 需在下方向用户单独授权。admin 不受限。
      </p>
      {error && <div className="perms-error">{error}</div>}

      <section>
        <h3>Agent 列表</h3>
        <table className="perms-table">
          <thead>
            <tr>
              <th>Agent</th>
              <th>Client</th>
              <th>状态</th>
              <th>public</th>
            </tr>
          </thead>
          <tbody>
            {agents.map((a) => (
              <tr key={key(a.client_id, a.agent_name)}>
                <td>{a.display || a.token}</td>
                <td>{a.client_name}</td>
                <td>{a.online ? "在线" : "离线"}</td>
                <td>
                  <input
                    type="checkbox"
                    checked={!!a.is_public}
                    onChange={() => togglePublic(a)}
                  />
                </td>
              </tr>
            ))}
            {agents.length === 0 && (
              <tr>
                <td colSpan={4} className="perms-empty">
                  暂无已注册 agent
                </td>
              </tr>
            )}
          </tbody>
        </table>
      </section>

      <section>
        <h3>用户授权</h3>
        {users
          .filter((u) => u.role !== "admin")
          .map((u) => (
            <div className="perms-user" key={u.id}>
              <div className="perms-user-name">{u.username}</div>
              <div className="perms-agents">
                {agents.map((a) => {
                  const k = key(a.client_id, a.agent_name);
                  const granted = (grants[u.id] || new Set()).has(k);
                  const isPublic = !!a.is_public;
                  return (
                    <label
                      className={
                        "perms-agent" + (isPublic ? " perms-agent-public" : "")
                      }
                      key={k}
                      title={isPublic ? "public：所有用户可用，无需授权" : "需授权"}
                    >
                      <input
                        type="checkbox"
                        checked={isPublic || granted}
                        disabled={isPublic}
                        onChange={() => toggleGrant(u.id, a)}
                      />
                      {a.display || a.token}
                    </label>
                  );
                })}
                {agents.length === 0 && (
                  <span className="perms-empty">暂无 agent 可授权</span>
                )}
              </div>
            </div>
          ))}
        {users.filter((u) => u.role !== "admin").length === 0 && (
          <div className="perms-empty">暂无普通用户</div>
        )}
      </section>
    </div>
  );
}