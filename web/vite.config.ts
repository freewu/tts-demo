import { defineConfig } from "vite";
import react from "@vitejs/plugin-react";

// 开发态：API 请求代理到 Rust 服务（默认 8848）
const target = process.env.TTS_API ?? "http://127.0.0.1:8848";

export default defineConfig({
  plugins: [react()],
  server: {
    port: 5273,
    proxy: {
      "/api": { target, changeOrigin: true },
      "/audio": { target, changeOrigin: true },
    },
  },
  build: {
    outDir: "dist",
    emptyOutDir: true,
  },
});
