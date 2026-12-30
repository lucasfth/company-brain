import path from "node:path";
import react from "@vitejs/plugin-react";
import tailwind from "@tailwindcss/vite";
import { viteSingleFile } from "vite-plugin-singlefile";

// The SPA is served by the Go binary at /app/ and embedded from
// ../internal/webapi/dist. Build output is not committed.
export default {
  base: "/app/",
  plugins: [react(), tailwind(), viteSingleFile()],
  resolve: { alias: { "@": path.resolve(import.meta.dirname, "src") } },
  build: { outDir: path.resolve(import.meta.dirname, "../internal/webapi/dist"), emptyOutDir: true },
};
