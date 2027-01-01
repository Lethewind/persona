// React and its JSX runtime as ES modules, in the build only. They are CommonJS, so each call would read its function
// off the exports, (0, react.useState)(...): 5,600 times in app-first. These wrap the one CommonJS copy; a require() keeps
// reading that copy, or the build would keep every export for it.
import React from "react";
import type { Plugin } from "vite";

const NAMES: Record<string, string[]> = { react: Object.keys(React), "react/jsx-runtime": ["Fragment", "jsx", "jsxs"] };

export const reactModules: Plugin = {
  name: "react-modules",
  apply: "build",
  enforce: "pre",
  resolveId: (id, importer, { kind }) => (id in NAMES && kind !== "require-call" && importer !== `\0esm:${id}` ? `\0esm:${id}` : null),
  load(id) {
    if (!id.startsWith("\0esm:")) return null;
    const name = id.slice("\0esm:".length);
    return [`import cjs from "${name}";`, "export default cjs;", ...NAMES[name].map((key) => `export const ${key} = cjs.${key};`)].join("\n");
  },
};
