import path from "node:path";
import react from "@vitejs/plugin-react";
import tailwind from "@tailwindcss/vite";
import { viteSingleFile } from "vite-plugin-singlefile";

// DEMO=1 builds the static demo (npm run build:demo): relative base, output
// web/dist-demo (ignored by git), and src/api.js is swapped for the
// in-browser mock in src/demo-api.js. The real build embeds into
// ../internal/webapi/dist and is not committed.
const demo = process.env.DEMO === "1";

export default {
  base: demo ? "./" : "/app/",
  plugins: [react(), tailwind(), viteSingleFile()],
  resolve: {
    alias: [
      { find: "@", replacement: path.resolve(import.meta.dirname, "src") },
      ...(demo ? [{ find: /^\.\/api$/, replacement: path.resolve(import.meta.dirname, "src/demo-api.js") }] : []),
    ],
  },
  define: { __DEMO__: JSON.stringify(demo) },
  build: {
    outDir: demo ? path.resolve(import.meta.dirname, "dist-demo") : path.resolve(import.meta.dirname, "../internal/webapi/dist"),
    emptyOutDir: true,
  },
};
