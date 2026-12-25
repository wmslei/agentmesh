package server

import (
	"agentmesh/protocol"
)

// agent 权限模型（设计文档 §权限）：
//   - public agent：所有用户可 @，无需单独配置（默认 private）；
//   - private agent：仅被管理员授权（agent_grants）的用户可 @；admin 不受限。
//
// 权限键是 (client_id, agent_name) 而非 agent id：client 每次启动重新注册
// agent（id 会变），name 才是稳定标识——与 mention token 的构成一致。
// 校验只发生在 server（Post 入库前 / metadata roster 组装），client 无权限逻辑。

// SetAgentPublic 设置某个 agent 的 public 标志（upsert / delete）。
func (r *Registry) SetAgentPublic(clientID, agentName string, pub bool) error {
	if pub {
		_, err := r.db.Exec(
			`INSERT OR IGNORE INTO agent_public (client_id, agent_name) VALUES (?,?)`,
			clientID, agentName)
		return err
	}
	_, err := r.db.Exec(
		`DELETE FROM agent_public WHERE client_id = ? AND agent_name = ?`,
		clientID, agentName)
	return err
}

// IsAgentPublic 报告 agent 是否 public。
func (r *Registry) IsAgentPublic(clientID, agentName string) bool {
	var n int
	_ = r.db.QueryRow(
		`SELECT COUNT(*) FROM agent_public WHERE client_id = ? AND agent_name = ?`,
		clientID, agentName).Scan(&n)
	return n > 0
}

// ReplaceUserGrants 全量替换用户的 agent 授权列表。
func (r *Registry) ReplaceUserGrants(userID string, refs []protocol.AgentRef) error {
	tx, err := r.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`DELETE FROM agent_grants WHERE user_id = ?`, userID); err != nil {
		return err
	}
	for _, ref := range refs {
		if _, err := tx.Exec(
			`INSERT OR IGNORE INTO agent_grants (user_id, client_id, agent_name) VALUES (?,?,?)`,
			userID, ref.ClientID, ref.AgentName); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// UserGrants 返回用户被授权的 agent 列表。
func (r *Registry) UserGrants(userID string) ([]protocol.AgentRef, error) {
	rows, err := r.db.Query(
		`SELECT client_id, agent_name FROM agent_grants WHERE user_id = ? ORDER BY client_id, agent_name`,
		userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []protocol.AgentRef
	for rows.Next() {
		var ref protocol.AgentRef
		if err := rows.Scan(&ref.ClientID, &ref.AgentName); err != nil {
			return nil, err
		}
		out = append(out, ref)
	}
	return out, rows.Err()
}

// CanMention 报告用户是否有权 @ 指定 agent：admin 不受限；
// public 人人可 @；private 需单独授权。userID 为空（无法确定发起者）一律拒绝。
func (r *Registry) CanMention(userID, role, clientID, agentName string) bool {
	if userID == "" {
		return false
	}
	if role == "admin" {
		return true
	}
	if r.IsAgentPublic(clientID, agentName) {
		return true
	}
	var n int
	_ = r.db.QueryRow(
		`SELECT COUNT(*) FROM agent_grants WHERE user_id = ? AND client_id = ? AND agent_name = ?`,
		userID, clientID, agentName).Scan(&n)
	return n > 0
}

// PermittedRoster 返回用户可 @ 的全部 agent（public ∪ 授权；admin 全量），
// 含在线状态。conversation 不再绑定 client/agent，前端 @ 列表与 agent 可见的
// 参与者名单都来自这里。
func (r *Registry) PermittedRoster(userID, role string) ([]protocol.RosterEntry, error) {
	agents, err := r.AllAgents()
	if err != nil {
		return nil, err
	}
	out := make([]protocol.RosterEntry, 0, len(agents))
	for _, a := range agents {
		if !r.CanMention(userID, role, a.ClientID, a.AgentName) {
			continue
		}
		out = append(out, protocol.RosterEntry{
			Token:        a.Token,
			ClientID:     a.ClientID,
			ClientName:   a.ClientName,
			AgentID:      a.AgentID,
			AgentName:    a.AgentName,
			Kind:         a.Kind,
			Display:      a.Display,
			Capabilities: a.Capabilities,
			Online:       a.Online,
		})
	}
	return out, nil
}

// filterMentionsByPerm 按用户权限过滤 mention 列表（入库前的硬校验）。
func (r *Registry) filterMentionsByPerm(userID, role string, mentions []protocol.Mention) []protocol.Mention {
	out := make([]protocol.Mention, 0, len(mentions))
	for _, m := range mentions {
		if r.CanMention(userID, role, m.ClientID, m.AgentName) {
			out = append(out, m)
		}
	}
	return out
}
