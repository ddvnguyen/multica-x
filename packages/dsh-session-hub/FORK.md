# Fork-owned module: dsh-session-hub

This package is maintained in this repository, not upstream. It is the server
half of M-966 (S6): the central DSH 0.3.0 session hub.

- **Upstream seam used:** DSH 0.3.0 `ctx.sessionData` / `ctx.sessions` /
  `ctx.webServer`. No upstream file is modified.
- **Companion client:** `@multica-ai/dsh-runtime` in
  `dsh-multica-runtime` spools worker events to the ingest route.
- **Consumer:** multica-be `server/pkg/dshhub` reads the GET route.
- **Deploy:** `deploy/dsh-z/build-plugin-bundle.sh` packages this alongside
  `@multica/dsh-plugin`; `deploy/dsh-z/deploy.sh` installs it into the lane web
  profile and injects the token from the unit environment.
