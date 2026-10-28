var _a;
import { defineConfig } from "vite";
import react from "@vitejs/plugin-react";
// 开发态：API 请求代理到 Rust 服务（默认 8848）
var target = (_a = process.env.TTS_API) !== null && _a !== void 0 ? _a : "http://127.0.0.1:8848";
export default defineConfig({
    plugins: [react()],
    server: {
        port: 5273,
        proxy: {
            "/api": { target: target, changeOrigin: true },
            "/audio": { target: target, changeOrigin: true },
        },
    },
    build: {
        outDir: "dist",
        emptyOutDir: true,
    },
});
