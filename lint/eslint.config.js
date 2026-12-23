import js from "@eslint/js";
import globals from "globals";

// Paths start at the root of the repository, see package.json.
export default [
  { ignores: ["lint/node_modules/**", "lint/results/**"] },
  js.configs.recommended,
  { files: ["go/**/*.js"], languageOptions: { sourceType: "script", globals: globals.browser } },
  { files: ["lint/**/*.{js,cjs}"], languageOptions: { globals: { ...globals.node, ...globals.browser } } },
];
