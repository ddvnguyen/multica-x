import baseConfig from "@multica/eslint-config/base";

export default [
  ...baseConfig,
  {
    ignores: ["lib/", "node_modules/"],
  },
];
