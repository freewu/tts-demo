import { defineConfig } from "vite";
import react from "@vitejs/plugin-react";

// 开发态：API 请求代理到 Go 服务（tts-server，默认 8848）
const target = process.env.TTS_API ?? "http://127.0.0.1:8848";

export default defineConfig({
  plugins: [react()],
  server: {
    port: 5273,
    // 固定绑 IPv4 回环：Windows 上 node 的 localhost 会绑到 [::1]，
    // 结果 http://127.0.0.1:5273 打不开（dev.py 打印的就是这个地址）
    host: "127.0.0.1",
    // 端口被占用时直接报错，而不是悄悄换到 5274（dev.py 打印的是固定地址）
    strictPort: true,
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
