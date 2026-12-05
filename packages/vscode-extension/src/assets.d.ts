// The fork's components import stylesheets and logos directly; Vite resolves
// them at build time, and TypeScript only needs to know they exist.

declare module "*.css";

declare module "*.svg" {
  const source: string;
  export default source;
}

declare module "*.png" {
  const source: string;
  export default source;
}
