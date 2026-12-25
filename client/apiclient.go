package client

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"agentmesh/protocol"
)

// APIClient 封装与 server 的全部 HTTP 交互；Token 为 device token。
type APIClient struct {
	BaseURL string
	Token   string
	httpc   *http.Client
}

func NewAPIClient(baseURL, token string) *APIClient {
	return &APIClient{
		BaseURL: strings.TrimRight(baseURL, "/"),
		Token:   token,
		httpc:   &http.Client{},
	}
}

func (c *APIClient) do(ctx context.Context, method, path, token string, in, out any) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	var body []byte
	if in != nil {
		body, _ = json.Marshal(in)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.BaseURL+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.httpc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode >= 400 {
		var e struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(respBody, &e) == nil && e.Error != "" {
			return fmt.Errorf("server %d: %s", resp.StatusCode, e.Error)
		}
		return fmt.Errorf("server %d: %s", resp.StatusCode, strings.TrimSpace(string(respBody)))
	}
	if out != nil {
		return json.Unmarshal(respBody, out)
	}
	return nil
}

func (c *APIClient) Register(req protocol.RegisterRequest) (*protocol.RegisterResponse, error) {
	var out protocol.RegisterResponse
	err := c.do(context.Background(), http.MethodPost, "/api/clients/register", c.Token, req, &out)
	return &out, err
}

// WhoAmI 用 device token 反查 server 端的规范身份（name/display），init 时据此填充注册名；
// token 无效时返回 401 错误。
func (c *APIClient) WhoAmI() (*protocol.ClientInfoResponse, error) {
	var out protocol.ClientInfoResponse
	err := c.do(context.Background(), http.MethodGet, "/api/clients/me", c.Token, nil, &out)
	return &out, err
}

func (c *APIClient) ListConversations() ([]protocol.ConvInfo, error) {
	var out []protocol.ConvInfo
	err := c.do(context.Background(), http.MethodGet, "/api/conversations", c.Token, nil, &out)
	return out, err
}

// Metadata 拉取对话元数据。forMessageID 为触发本任务的消息 id（可空），
// server 沿触发链回溯发起用户，按权限软过滤 roster。
func (c *APIClient) Metadata(convID, agentName, forMessageID string) (*protocol.MetadataResponse, error) {
	var out protocol.MetadataResponse
	path := "/api/conversations/" + convID + "/metadata?agent=" + agentName
	if forMessageID != "" {
		path += "&for=" + forMessageID
	}
	err := c.do(context.Background(), http.MethodGet, path, c.Token, nil, &out)
	return &out, err
}

func (c *APIClient) Messages(convID string, after int64) ([]protocol.Message, error) {
	var out []protocol.Message
	err := c.do(context.Background(), http.MethodGet, fmt.Sprintf(
		"/api/conversations/%s/messages?after=%d", convID, after), c.Token, nil, &out)
	return out, err
}

// Pending 拉取游标之后发给本 client 的 mention 事件（server 端完成路由判定）。
func (c *APIClient) Pending(convID string, after int64) (*protocol.PendingResponse, error) {
	var out protocol.PendingResponse
	err := c.do(context.Background(), http.MethodGet, fmt.Sprintf(
		"/api/conversations/%s/pending?after=%d", convID, after), c.Token, nil, &out)
	return &out, err
}

// PostMessage 以 agent 身份发消息。triggerID 为触发本任务的消息 id（可空），
// server 用它回溯发起用户做 mention 权限校验。
func (c *APIClient) PostMessage(convID, agentName, body, triggerID string) (*protocol.Message, error) {
	var out protocol.Message
	err := c.do(context.Background(), http.MethodPost,
		"/api/conversations/"+convID+"/messages", c.Token,
		protocol.PostMessageRequest{Body: body, AgentName: agentName, TriggerMessageID: triggerID}, &out)
	return &out, err
}

func (c *APIClient) Notice(convID, body string) error {
	return c.do(context.Background(), http.MethodPost, "/api/clients/notice", c.Token,
		protocol.NoticeRequest{ConversationID: convID, Body: body}, nil)
}

// Stream 保持 SSE 长连接；每条事件回调 (type, data)。连接断开时返回 error，由调用方重连。
func (c *APIClient) Stream(ctx context.Context, onEvent func(evType string, data json.RawMessage)) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.BaseURL+"/api/clients/stream", nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.Token)
	req.Header.Set("Accept", "text/event-stream")

	resp, err := c.httpc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("SSE 连接失败 %d: %s", resp.StatusCode, strings.TrimSpace(string(b)))
	}

	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	evType := ""
	for sc.Scan() {
		line := sc.Text()
		switch {
		case strings.HasPrefix(line, "event:"):
			evType = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
		case strings.HasPrefix(line, "data:"):
			data := json.RawMessage(strings.TrimSpace(strings.TrimPrefix(line, "data:")))
			if len(data) > 0 && onEvent != nil {
				onEvent(evType, data)
			}
		}
		// 空行与 ": ping" 注释行忽略
	}
	if err := sc.Err(); err != nil && ctx.Err() == nil {
		return err
	}
	return ctx.Err()
}

// QueryInt64 供测试与工具使用的小 helper。
func QueryInt64(s string) int64 {
	n, _ := strconv.ParseInt(s, 10, 64)
	return n
}
