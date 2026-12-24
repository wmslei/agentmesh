# ---- 构建阶段 ----
FROM golang:1.27-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build -ldflags="-s -w" -o /out/agentmesh-server ./cmd/agentmesh-server

# ---- 运行阶段 ----
# 注意：用 root 变体（无 shell 无法预建 /data 并 chown）；
# 生产建议挂载卷前先 chown，或改用 rootful + 只读根文件系统。
FROM gcr.io/distroless/static-debian12
WORKDIR /app
COPY --from=build /out/agentmesh-server /app/agentmesh-server
COPY web /app/web
EXPOSE 8080
VOLUME /data
ENV AGENTMESH_DB=/data/agentmesh.db
ENTRYPOINT ["/app/agentmesh-server", "-db", "/data/agentmesh.db", "-web", "/app/web"]