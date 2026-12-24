import { defineConfig } from "vite";
import react from "@vitejs/plugin-react";

// 开发模式：vite dev server 把 /api 代理到本地 server（默认 :8080）。
// 生产构建产物在 web/dist，由 server 的 -web 目录或镜像内 /app/web 提供。
export default defineConfig({
  plugins: [react()],
  server: {
    port: 5173,
    proxy: {
      "/api": { target: "http://localhost:8080", changeOrigin: true },
    },
  },
});