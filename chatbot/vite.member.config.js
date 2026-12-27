import { mergeConfig } from "vite";
import platform from "./vite.config.js";

// Append the member entry after the original platform build to keep its CSS
// order and asset hashes identical to a standalone upstream build.
export default mergeConfig(platform, {
  build: { emptyOutDir: false, rollupOptions: { input: "pm.html" } },
});
