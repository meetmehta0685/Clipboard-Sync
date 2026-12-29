import react from "@vitejs/plugin-react";
import { defineConfig } from "vite";

export default defineConfig({
  base: "./", // the relay may live under a path
  plugins: [react()],
  server: { proxy: { "/ws": { target: "http://localhost:8787", ws: true } } },
});
