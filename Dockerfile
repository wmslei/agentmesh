# ---- 前端构建 ----
# 用本地已有的 node:20（Docker Hub 偶发不可达时 node:22-alpine 拉不下来；
# Vite 5 要求 node ^18 || >=20，功能无差别）
FROM node:20 AS webbuild
WORKDIR /web
COPY web/package.json web/package-lock.json ./
RUN --mount=type=cache,target=/root/.npm npm ci --no-audit --no-fund
COPY web/ ./
RUN npm run build

# ---- 构建阶段 ----
FROM golang:1.27-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY . .
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=linux go build -ldflags="-s -w" -o /out/agentmesh-server ./cmd/agentmesh-server

# ---- 运行阶段 ----
# 注意：用 root 变体（无 shell 无法预建 /data 并 chown）；
# 生产建议挂载卷前先 chown，或改用 rootful + 只读根文件系统。
FROM gcr.io/distroless/static-debian12
WORKDIR /app
COPY --from=build /out/agentmesh-server /app/agentmesh-server
COPY --from=webbuild /web/dist /app/web
EXPOSE 8080
VOLUME /data
ENV AGENTMESH_DB=/data/agentmesh.db
ENTRYPOINT ["/app/agentmesh-server", "-db", "/data/agentmesh.db", "-web", "/app/web"]
