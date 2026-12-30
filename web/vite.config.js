import path from "node:path";
import react from "@vitejs/plugin-react";
import tailwind from "@tailwindcss/vite";
import { viteSingleFile } from "vite-plugin-singlefile";
export default { plugins: [react(), tailwind(), viteSingleFile()], resolve: { alias: { "@": path.resolve("src") } } };
