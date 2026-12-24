const TOKEN_KEY = "agentmesh_token";

export function getToken() {
  return localStorage.getItem(TOKEN_KEY) || "";
}

export function setToken(t) {
  localStorage.setItem(TOKEN_KEY, t);
}

export function clearToken() {
  localStorage.removeItem(TOKEN_KEY);
}

// api 是带登录 token 的 fetch 封装；401 时清 token 并广播登出事件。
export async function api(path, options = {}) {
  const { method = "GET", body } = options;
  const headers = {};
  const token = getToken();
  if (token) headers.Authorization = "Bearer " + token;
  if (body !== undefined) headers["Content-Type"] = "application/json";

  const res = await fetch(path, {
    method,
    headers,
    body: body !== undefined ? JSON.stringify(body) : undefined,
  });

  let data = null;
  try {
    data = await res.json();
  } catch {
    /* 空响应体 */
  }

  if (res.status === 401) {
    clearToken();
    window.dispatchEvent(new Event("agentmesh:logout"));
    throw new Error((data && data.error) || "未登录");
  }
  if (!res.ok) {
    throw new Error((data && data.error) || `请求失败（${res.status}）`);
  }
  return data;
}

// streamUrl 给 EventSource 用：无法设置 header，token 走 ?token= 回退。
export function streamUrl(path) {
  const sep = path.includes("?") ? "&" : "?";
  return `${path}${sep}token=${encodeURIComponent(getToken())}`;
}