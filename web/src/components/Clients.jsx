import { useEffect, useState } from "react";
import { api } from "../api";

export default function Clients() {
  const [clients, setClients] = useState([]);
  const [name, setName] = useState("");
  const [display, setDisplay] = useState("");
  const [error, setError] = useState("");
  const [newToken, setNewToken] = useState(null); // { name, token }，只显示一次

  const load = () =>
    api("/api/clients")
      .then(setClients)
      .catch((err) => setError(err.message));

  useEffect(() => {
    load();
  }, []);

  const create = async (e) => {
    e.preventDefault();
    setError("");
    try {
      const resp = await api("/api/clients", {
        method: "POST",
        body: { name, display },
      });
      setNewToken(resp);
      setName("");
      setDisplay("");
      load();
    } catch (err) {
      setError(err.message);
    }
  };

  const remove = async (c) => {
    if (!window.confirm(`删除 client ${c.name}？其 device token 将立即失效。`)) return;
    setError("");
    try {
      await api(`/api/clients/${c.id}`, { method: "DELETE" });
      load();
    } catch (err) {
      setError(err.message);
    }
  };

  const copy = (token) => {
    if (navigator.clipboard) navigator.clipboard.writeText(token);
  };

  return (
    <section className="clients">
      <h2>Clients（设备）</h2>
      <p className="muted">
        每个 client 是一台运行 agentmesh 的设备，可承载多个
        Agent（Claude Code / Copilot / Codex 等）。
        创建后 device token 只会显示一次，请立即复制；在设备上用
        <code> agentmesh init -server &lt;URL&gt; -name &lt;名字&gt; -token &lt;token&gt; </code>
        完成接入。普通用户只能管理自己名下的 client，admin 可管理全部。
      </p>

      <form className="client-form" onSubmit={create}>
        <input
          value={name}
          onChange={(e) => setName(e.target.value)}
          placeholder="client 名字（唯一，如 my-mac）"
          required
        />
        <input
          value={display}
          onChange={(e) => setDisplay(e.target.value)}
          placeholder="展示名（可选）"
        />
        <button className="btn primary">创建</button>
      </form>
      {error && <div className="error">{error}</div>}

      {newToken && (
        <div className="token-box">
          <div>
            <code>{newToken.name}</code> 的 device token（<strong>只显示一次</strong>）：
          </div>
          <code className="token-value">{newToken.token}</code>
          <div>
            <button className="btn small" onClick={() => copy(newToken.token)}>
              复制
            </button>{" "}
            <button className="btn small" onClick={() => setNewToken(null)}>
              关闭
            </button>
          </div>
        </div>
      )}

      <table className="client-table">
        <thead>
          <tr>
            <th>名字</th>
            <th>展示名</th>
            <th>归属</th>
            <th>状态</th>
            <th></th>
          </tr>
        </thead>
        <tbody>
          {clients.map((c) => (
            <tr key={c.id}>
              <td>
                <code>{c.name}</code>
              </td>
              <td>{c.display || "-"}</td>
              <td>{c.owner_name || "-"}</td>
              <td>
                {c.online ? (
                  <span className="chip online">在线</span>
                ) : (
                  <span className="chip offline">离线</span>
                )}
              </td>
              <td>
                <button className="btn small danger" onClick={() => remove(c)}>
                  删除
                </button>
              </td>
            </tr>
          ))}
          {clients.length === 0 && (
            <tr>
              <td colSpan={5} className="muted">
                暂无 client
              </td>
            </tr>
          )}
        </tbody>
      </table>
    </section>
  );
}