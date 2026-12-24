// Command agentmesh-server 启动 agentmesh 服务端。
package main

import (
	"flag"
	"log"
	"net/http"
	"os"
	"time"

	"agentmesh/server"
)

func main() {
	addr := flag.String("addr", ":8080", "监听地址")
	dbPath := flag.String("db", "/data/agentmesh.db", "SQLite 数据库路径")
	webDir := flag.String("web", "web", "静态前端目录")
	flag.Parse()

	store, err := server.NewStore(*dbPath)
	if err != nil {
		log.Fatalf("打开数据库失败: %v", err)
	}
	defer store.Close()

	reg, err := server.NewRegistry(store.DB())
	if err != nil {
		log.Fatalf("初始化 registry 失败: %v", err)
	}

	// 用户体系：保证至少有一个 admin 账号（环境变量可改，默认 admin/admin）
	adminName := os.Getenv("AGENTMESH_ADMIN_USER")
	if adminName == "" {
		adminName = "admin"
	}
	adminPass := os.Getenv("AGENTMESH_ADMIN_PASSWORD")
	if adminPass == "" {
		adminPass = "admin123"
		log.Printf("警告：使用默认管理员账号 %s/admin123，请通过 AGENTMESH_ADMIN_USER / AGENTMESH_ADMIN_PASSWORD 设置", adminName)
	}
	users := server.NewUserManager(store.DB())
	adminUser, err := users.EnsureDefaultAdmin(adminName, adminPass)
	if err != nil {
		log.Fatalf("初始化管理员失败: %v", err)
	}

	hub := server.NewHub()
	svc := server.NewService(store, reg, hub)
	api := server.NewServer(store, reg, hub, svc, users, adminUser, os.Getenv("ADMIN_TOKEN"), *webDir)

	srv := &http.Server{
		Addr:              *addr,
		Handler:           api.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}
	log.Printf("agentmesh server 启动，监听 %s", *addr)
	if err := srv.ListenAndServe(); err != nil {
		log.Fatal(err)
	}
}
