import tailwindcss from "@tailwindcss/vite";
import react from "@vitejs/plugin-react";
import { defineConfig } from "vite";

// The Go server accepts only its own Host and Origin. In development the
// browser talks to this dev server, so the proxy presents itself as the Go
// server's own origin. The Go side is not changed for this.
const target = `http://127.0.0.1:${process.env.AI_JOURNAL_PORT ?? "47421"}`;

export default defineConfig({
  plugins: [react(), tailwindcss()],
  build: {
    // The Go binary embeds web/dist/app.
    outDir: "dist/app",
    emptyOutDir: true,
    target: "es2022",
  },
  server: {
    host: "127.0.0.1",
    port: 5173,
    strictPort: true,
    proxy: {
      "/api": {
        target,
        changeOrigin: true, // rewrites Host
        configure: (proxy) => {
          proxy.on("proxyReq", (proxyReq) => {
            if (proxyReq.getHeader("origin")) proxyReq.setHeader("origin", target);
          });
        },
      },
    },
  },
});
